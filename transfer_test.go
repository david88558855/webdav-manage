package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 错误信封里的 path 必须与 ls 的 path 用同一套坐标（相对工作根）。
// 之前直接拿请求 URL 去 displayPath，得到的是 "dav/team/x.md"，
// AI 回填这个路径就会打到 /team/dav/team/x.md。
func TestStatusErrPathIsRemoteRelative(t *testing.T) {
	p := &Profile{URL: "http://h/dav/team/", Root: "/docs", Auth: "basic", User: "u", Token: "p"}
	c, err := newClient(p, false)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ in, want string }{
		{"http://h/dav/team/docs/a.md", "a.md"},         // 完整 URL
		{"http://h/dav/team/docs/sub/a.md", "sub/a.md"}, // 子目录
		{"/dav/team/docs/a.md", "a.md"},                 // 只有路径
		{"http://h/dav/team/docs/", "."},                // 工作根本身
		{"http://h/dav/team/other/a.md", "other/a.md"},  // 工作根之外（--allow-outside）
		{"http://h/elsewhere/a.md", "elsewhere/a.md"},   // 连基础路径都不匹配
	}
	for _, tc := range cases {
		resp := &http.Response{StatusCode: 403}
		ae := c.statusErr("PROPFIND", tc.in, resp)
		if ae.Path != tc.want {
			t.Errorf("statusErr(%q).Path = %q，期望 %q", tc.in, ae.Path, tc.want)
		}
	}
}

// 没有 base 的 Client（单元测试里常见）不能因为拿不到 base.Path 就 panic。
func TestStatusErrPathWithoutBase(t *testing.T) {
	c := &Client{root: "/"}
	ae := c.statusErr("GET", "/x", &http.Response{StatusCode: 500})
	if ae.Path != "x" {
		t.Errorf("Path = %q，期望 x", ae.Path)
	}
}

// 下载时本地写失败（磁盘满/无权限）必须报本地错误，而不是 network_error。
// 报成网络错误会让调用方做无意义的重试。
func TestGetWriteErrorIsLocal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "5")
		w.WriteHeader(200)
		_, _ = w.Write([]byte("hello"))
	}))
	defer srv.Close()

	p := &Profile{URL: srv.URL + "/dav/", Root: "/", Auth: "basic", User: "u", Token: "p"}
	c, _ := newClient(p, false)
	_, err := c.get("/a.txt", failingWriter{})
	if err == nil {
		t.Fatal("期望报错")
	}
	ae := toApp(err)
	if ae.Code != CodeInternal {
		t.Errorf("写入端失败应报 %s，实际 %s（%s）", CodeInternal, ae.Code, ae.Message)
	}
	if !strings.Contains(ae.Message, "写入本地失败") {
		t.Errorf("消息没有点明是本地写入失败: %q", ae.Message)
	}
}

type failingWriter struct{}

func (failingWriter) Write(p []byte) (int, error) {
	return 0, errors.New("no space left on device")
}

// 服务端明确说「这是目录」时，要在写任何字节之前拦住，
// 不能把一段 HTML 目录列表存成用户要的文件。
func TestGetRefusesDirectoryContentType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "inode/directory")
		w.WriteHeader(200)
		_, _ = w.Write([]byte("<html>listing</html>"))
	}))
	defer srv.Close()

	p := &Profile{URL: srv.URL + "/dav/", Root: "/", Auth: "basic", User: "u", Token: "p"}
	c, _ := newClient(p, false)
	var buf strings.Builder
	_, err := c.get("/somedir", &buf)
	if err == nil {
		t.Fatal("期望拒绝下载目录")
	}
	if toApp(err).Code != CodeNotSupported {
		t.Errorf("code = %s，期望 %s", toApp(err).Code, CodeNotSupported)
	}
	if buf.Len() != 0 {
		t.Errorf("不该写入任何内容，实际写了 %d 字节", buf.Len())
	}
}

// 下载中断（服务端提前关连接）仍按网络错误报，且不吞掉已收到的字节数。
func TestGetTruncatedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(200)
		_, _ = w.Write([]byte("only-ten!!"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// 直接断开，模拟传输中断
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Skip("不支持 hijack")
		}
		conn, _, herr := hj.Hijack()
		if herr == nil {
			_ = conn.Close()
		}
	}))
	defer srv.Close()

	p := &Profile{URL: srv.URL + "/dav/", Root: "/", Auth: "basic", User: "u", Token: "p"}
	c, _ := newClient(p, false)
	_, err := c.get("/a.txt", io.Discard)
	if err == nil {
		t.Fatal("期望报错")
	}
	if toApp(err).Code != CodeNetwork {
		t.Errorf("code = %s，期望 %s", toApp(err).Code, CodeNetwork)
	}
}

// 目录名里字面存在 %20 时，只能解一次编码。解两次会把 a%20b 变成 a b，
// 登录随即 404，且报错完全看不出原因。
func TestSplitURLDoesNotDoubleDecode(t *testing.T) {
	cases := []struct{ path, wantBase, wantRoot string }{
		// url.URL.Path 已经是解码后的形式，这里的 %20 是目录名的一部分
		{"/dav/a%20b", "/dav/", "/a%20b"},
		{"/dav/%E4%B8%AD", "/dav/", "/%E4%B8%AD"},
		{"/dav/team/a%20b", "/dav/team/", "/a%20b"},
	}
	for _, tc := range cases {
		base, root := splitURLIntoBaseRoot(tc.path)
		if base != tc.wantBase || root != tc.wantRoot {
			t.Errorf("splitURLIntoBaseRoot(%q) = (%q,%q)，期望 (%q,%q)",
				tc.path, base, root, tc.wantBase, tc.wantRoot)
		}
	}
}

// 展示用路径不能把工作根前缀剪错：base=/docs 时 /docs2/x 不能变成 "2/x"。
func TestDisplayPathNoLeak(t *testing.T) {
	cases := []struct{ base, p, want string }{
		{"/docs", "/docs/a/b.md", "a/b.md"},
		{"/docs", "/docs", "."},
		{"/", "/a/b", "a/b"},
		{"/docs", "/docs2/x", "docs2/x"}, // 越界（--allow-outside）时给完整路径
	}
	for _, tc := range cases {
		if got := displayPath(tc.base, tc.p); got != tc.want {
			t.Errorf("displayPath(%q,%q) = %q，期望 %q", tc.base, tc.p, got, tc.want)
		}
	}
}
