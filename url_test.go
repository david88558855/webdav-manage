package main

import (
	"net/url"
	"strings"
	"testing"
)

// buildURL 是「中文名 / 空格 / 百分号 / 特殊字符」这条线上最容易出错的地方：
// 双重编码会让服务器存成乱码，漏编码会让请求 400。
func TestBuildURL(t *testing.T) {
	mk := func(raw string) *Client {
		u, _ := url.Parse(raw)
		if !strings.HasSuffix(u.Path, "/") {
			u.Path += "/"
		}
		return &Client{base: u, root: "/"}
	}

	cases := []struct {
		base, remote string
		isDir        bool
		want         string
		why          string
	}{
		{"https://h/dav/", "/a/b.md", false, "https://h/dav/a/b.md", "普通路径"},
		{"https://h/dav/", "/中文.md", false,
			"https://h/dav/%E4%B8%AD%E6%96%87.md", "中文只编码一次"},
		{"https://h/dav/", "/a b.txt", false, "https://h/dav/a%20b.txt", "空格编码"},
		{"https://h/dav/", "/50%.md", false, "https://h/dav/50%25.md", "百分号必须编码成 %25"},
		{"https://h/dav/", "/a+b.md", false, "https://h/dav/a+b.md", "加号保持原样"},
		{"https://h/dav/", "/", false, "https://h/dav/", "根不退化成双斜杠"},
		{"https://h/dav/", "/dir", true, "https://h/dav/dir/", "目录补结尾斜杠"},
		{"https://h/base/dav/", "/x", false, "https://h/base/dav/x", "带前缀的服务器根"},
	}
	for _, c := range cases {
		got := mk(c.base).buildURL(c.remote, c.isDir)
		if got != c.want {
			t.Errorf("buildURL(%q, %q, %v) = %q, 期望 %q（%s）", c.base, c.remote, c.isDir, got, c.want, c.why)
		}
	}
}

// hrefToRemote 把服务端返回的 href 还原成内部路径；判错会让所有子项
// 都挂到错误的父路径下。
func TestHrefToRemote(t *testing.T) {
	mk := func(raw string) *Client {
		u, _ := url.Parse(raw)
		return &Client{base: u}
	}
	cases := []struct{ base, href, want string }{
		{"/dav/", "/dav/a.md", "/a.md"},
		{"/dav/", "/dav/sub/a.md", "/sub/a.md"},
		{"/dav/", "/dav/", "/"},
		{"/dav/", "http://h/dav/a.md", "/a.md"},
		{"/dav/", "/dav/%E4%B8%AD.md", "/中.md"},
		{"/dav/", "/dav2/a.md", "/dav2/a.md"}, // 段边界：/dav2 不属于 /dav
		{"/", "/a/b.md", "/a/b.md"},
	}
	for _, c := range cases {
		if got := mk(c.base).hrefToRemote(c.href); got != c.want {
			t.Errorf("hrefToRemote(base=%q, href=%q) = %q, 期望 %q", c.base, c.href, got, c.want)
		}
	}
}

// unescapeHref 要能同时吃「绝对 URL」「绝对路径」「已解码字符串」。
func TestUnescapeHref(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/dav/a%20b.md", "/dav/a b.md"},
		{"http://h/dav/%E4%B8%AD.md", "/dav/中.md"},
		{"/plain.md", "/plain.md"},
		{"/50%25.md", "/50%.md"},
	}
	for _, c := range cases {
		if got := unescapeHref(c.in); got != c.want {
			t.Errorf("unescapeHref(%q) = %q, 期望 %q", c.in, got, c.want)
		}
	}
}

// splitMixed 决定「位置参数与 flag 混写」能否被正确理解。
// 拆错会把文件路径当成 flag 值吞掉，属于静默丢参数。
func TestSplitMixed(t *testing.T) {
	spec := map[string]bool{"-o": true, "--limit": true}

	p := splitMixed([]string{"a.md", "-o", "out.md"}, spec)
	if len(p.pos) != 1 || p.pos[0] != "a.md" {
		t.Errorf("位置参数解析错误: %#v", p.pos)
	}
	if len(p.flags) != 2 || p.flags[0] != "-o" || p.flags[1] != "out.md" {
		t.Errorf("flag 解析错误: %#v", p.flags)
	}

	p = splitMixed([]string{"--limit=10", "a.md"}, spec)
	if len(p.pos) != 1 || p.pos[0] != "a.md" {
		t.Errorf("= 形式的 flag 被误当位置参数: %#v", p.pos)
	}

	// 布尔 flag 不应吞掉后面的位置参数
	bspec := map[string]bool{}
	p = splitMixed([]string{"--recursive", "dir"}, bspec)
	if len(p.pos) != 1 || p.pos[0] != "dir" {
		t.Errorf("布尔 flag 吞掉了位置参数: %#v", p.pos)
	}

	// -- 之后一律当位置参数，即使长得像 flag
	p = splitMixed([]string{"--", "-weird.md"}, spec)
	if len(p.pos) != 1 || p.pos[0] != "-weird.md" {
		t.Errorf("-- 之后的参数未按位置参数处理: %#v", p.pos)
	}
}

// splitLeadingGlobals 让 `dav -v ls` 等价于 `dav ls -v`。
func TestSplitLeadingGlobals(t *testing.T) {
	cases := []struct {
		args []string
		cmd  string
		rest []string
	}{
		{[]string{"ls"}, "ls", []string{}},
		{[]string{"-v", "ls"}, "ls", []string{"-v"}},
		{[]string{"--profile", "w", "ls"}, "ls", []string{"--profile", "w"}},
		{[]string{"--profile=w", "ls", "x"}, "ls", []string{"--profile=w", "x"}},
		{[]string{"--timeout", "30", "ls"}, "ls", []string{"--timeout", "30"}},
	}
	for _, c := range cases {
		cmd, rest := splitLeadingGlobals(c.args)
		if cmd != c.cmd {
			t.Errorf("splitLeadingGlobals(%v) cmd = %q, 期望 %q", c.args, cmd, c.cmd)
		}
		if strings.Join(rest, " ") != strings.Join(c.rest, " ") {
			t.Errorf("splitLeadingGlobals(%v) rest = %v, 期望 %v", c.args, rest, c.rest)
		}
	}
}

// deriveName 的用例集中在 profile_test.go（账号命名规则整体在那儿验证）。
