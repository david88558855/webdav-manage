package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// 不可重放的请求体（管道/标准输入）在断线后绝对不能重试：
// 第一次尝试已经把内容消费掉了，重试只会把「剩余的部分」再发一遍，
// 服务端收到一个截断的文件并回 201，看起来还成功——这是最危险的一类 bug。
func TestNoRetryWhenBodyNotReplayable(t *testing.T) {
	var mu sync.Mutex
	var bodies []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" {
			w.WriteHeader(207)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		first := len(bodies) == 1
		mu.Unlock()

		if first {
			// 模拟「传到一半连接断了」
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					conn.Close()
					return
				}
			}
		}
		w.WriteHeader(201)
	}))
	defer srv.Close()

	c, err := newClient(&Profile{URL: srv.URL + "/dav/", Auth: "basic", User: "u", Token: "p"}, false)
	if err != nil {
		t.Fatal(err)
	}

	// pr 是不可重放的：没有 GetBody，读到哪算哪
	pr, pw := io.Pipe()
	go func() {
		io.Copy(pw, strings.NewReader(strings.Repeat("x", 1000)))
		pw.Close()
	}()
	err = c.putStream("/f.bin", pr, -1, nil)

	mu.Lock()
	defer mu.Unlock()
	if err == nil {
		t.Fatal("连接中断后 putStream 应返回错误，而不是报成功")
	}
	if len(bodies) > 1 {
		t.Fatalf("不可重放的请求体被重试了 %d 次，第二次只发了 %d 字节（应为 0 次重试）: %#v",
			len(bodies), len(bodies[1]), len(bodies[1]))
	}
}

// 可重放的请求体（文件）必须能重试，且重试时发完整内容，不能是剩余片段。
func TestRetryReplaysFullBody(t *testing.T) {
	var mu sync.Mutex
	var bodies []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" {
			w.WriteHeader(207)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		first := len(bodies) == 1
		mu.Unlock()
		if first {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					conn.Close()
					return
				}
			}
		}
		w.WriteHeader(201)
	}))
	defer srv.Close()

	c, err := newClient(&Profile{URL: srv.URL + "/dav/", Auth: "basic", User: "u", Token: "p"}, false)
	if err != nil {
		t.Fatal(err)
	}

	payload := strings.Repeat("y", 500)
	var opened int
	reopen := func() (io.ReadCloser, error) {
		mu.Lock()
		opened++
		mu.Unlock()
		return io.NopCloser(strings.NewReader(payload)), nil
	}
	err = c.putStream("/f.bin", strings.NewReader(payload), int64(len(payload)), reopen)
	if err != nil {
		t.Fatalf("可重放的请求应成功，得到: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) < 2 {
		t.Fatalf("应发生一次重试，实际请求次数 %d", len(bodies))
	}
	for i, b := range bodies[1:] {
		if b != payload {
			t.Fatalf("第 %d 次重试的内容长度 %d，期望完整 %d（被截断说明重放逻辑有误）",
				i+2, len(b), len(payload))
		}
	}
}
