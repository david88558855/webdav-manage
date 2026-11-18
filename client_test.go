package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// 用 httptest 起一个假服务端，验证客户端在真实 HTTP 交互层面的行为。
// 这些点黑盒 e2e 只能间接观察，这里直接断言。

func mkClient(t *testing.T, base string, mode, user, secret string) *Client {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("解析测试地址失败: %v", err)
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return &Client{
		base:     u,
		root:     "/",
		user:     user,
		pass:     secret,
		token:    secret,
		authMode: mode,
		hc:       &http.Client{},
		retries:  0, // 单测不重试，保持断言确定
	}
}

func TestAuthHeader(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		w.WriteHeader(207)
	}))
	defer srv.Close()

	c := mkClient(t, srv.URL+"/dav/", "basic", "alice", "pw")
	req, _ := http.NewRequest("PROPFIND", c.urlFor("/"), nil)
	if _, err := c.do(req, false); err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	if !strings.HasPrefix(got, "Basic ") {
		t.Errorf("Basic 认证头缺失或格式错误: %q", got)
	}

	c = mkClient(t, srv.URL+"/dav/", "bearer", "", "tok-123")
	req, _ = http.NewRequest("PROPFIND", c.urlFor("/"), nil)
	if _, err := c.do(req, false); err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	if got != "Bearer tok-123" {
		t.Errorf("Bearer 认证头错误: %q", got)
	}
}

func TestStatusErrMapping(t *testing.T) {
	c := &Client{root: "/"}
	cases := []struct {
		status int
		want   string
	}{
		{401, CodeAuthFailed},
		{403, CodeForbidden},
		{404, CodeNotFound},
		{405, CodeNotSupported},
		{409, CodeParentMiss},
		{412, CodeConflict},
		{423, CodeLocked},
		{507, CodeQuota},
		{500, CodeServerError},
		{503, CodeServerError},
	}
	for _, tc := range cases {
		resp := &http.Response{StatusCode: tc.status}
		ae := c.statusErr("PROPFIND", "/x", resp)
		if ae.Code != tc.want {
			t.Errorf("status %d → %q, 期望 %q", tc.status, ae.Code, tc.want)
		}
		if ae.Hint == "" {
			t.Errorf("status %d 缺少 hint，AI 无法自助处理", tc.status)
		}
	}
}

// 301 重定向后，Go 会保留方法名，但会用空 body 且不带 GetBody —— 这正是
// 「PUT/DELETE 被静默变成无内容请求」的隐患。这里验证生产客户端确实拦下了它。
func TestNoRedirectDowngrade(t *testing.T) {
	var followCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dav/x" {
			http.Redirect(w, r, "/dav/x/", http.StatusMovedPermanently)
			return
		}
		followCount++
		w.WriteHeader(204)
	}))
	defer srv.Close()

	p := &Profile{URL: srv.URL + "/dav/", Root: "/", Auth: "basic", User: "u", Token: "p"}
	c, err := newClient(p, false)
	if err != nil {
		t.Fatalf("创建客户端失败: %v", err)
	}
	req, _ := http.NewRequest("DELETE", c.urlFor("/x"), nil)
	resp, err := c.do(req, false)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 301 {
		t.Errorf("DELETE 遇到 301 应把 301 原样返回给调用方，实际 %d", resp.StatusCode)
	}
	if followCount != 0 {
		t.Errorf("DELETE 被自动跟随重定向了 %d 次，请求语义已改变", followCount)
	}
}

// 307/308 会保留方法并重放请求体，语义安全，允许跟随；
// 这里确认它确实能正常完成，不会因为 CheckRedirect 被误拦。
func TestRedirect307KeepsMethod(t *testing.T) {
	var seenMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dav/f.txt" {
			http.Redirect(w, r, "/dav/moved/f.txt", http.StatusTemporaryRedirect)
			return
		}
		seenMethod = r.Method
		w.WriteHeader(201)
	}))
	defer srv.Close()

	p := &Profile{URL: srv.URL + "/dav/", Root: "/", Auth: "basic", User: "u", Token: "p"}
	c, err := newClient(p, false)
	if err != nil {
		t.Fatalf("创建客户端失败: %v", err)
	}
	if err := c.putStream("/f.txt", strings.NewReader("data"), 4,
		func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("data")), nil }); err != nil {
		t.Fatalf("307 重定向后 PUT 应成功，实际失败: %v", err)
	}
	if seenMethod != "PUT" {
		t.Errorf("307 之后方法被改成 %q，应为 PUT", seenMethod)
	}
}

// 重试必须能重放请求体，否则断线重传会发出空内容。
func TestRetryReplaysBody(t *testing.T) {
	attempts := 0
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		buf := make([]byte, 64)
		n, _ := r.Body.Read(buf)
		bodies = append(bodies, string(buf[:n]))
		if attempts == 1 {
			w.WriteHeader(500) // 触发重试
			return
		}
		w.WriteHeader(201)
	}))
	defer srv.Close()

	c := mkClient(t, srv.URL+"/dav/", "basic", "u", "p")
	c.retries = 1
	const payload = "hello-body"
	req, _ := http.NewRequest("PUT", c.urlFor("/f.txt"), strings.NewReader(payload))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(payload)), nil }

	resp, err := c.do(req, true)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	if attempts != 2 {
		t.Errorf("期望重试 1 次（共 2 次请求），实际 %d", attempts)
	}
	for i, b := range bodies {
		if b != payload {
			t.Errorf("第 %d 次请求体 = %q，期望 %q（请求体未被重放）", i+1, b, payload)
		}
	}
}
