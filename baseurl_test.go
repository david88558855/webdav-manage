package main

import (
	"testing"
)

// splitURLIntoBaseRoot 决定「地址里的路径」哪部分是服务器、哪部分是工作根。
// 拆错的后果是请求打到别的目录，比不拆更严重，所以边界要逐条钉住。
func TestSplitURLIntoBaseRoot(t *testing.T) {
	cases := []struct {
		path     string
		wantBase string
		wantRoot string
	}{
		// 常见端点：整条路径就是服务器根
		{"/dav/", "/dav/", "/"},
		{"/dav", "/dav/", "/"},
		{"/", "/", "/"},
		{"", "/", "/"},
		{"/webdav/", "/webdav/", "/"},
		{"/remote.php/dav/files/alice", "/remote.php/dav/files/alice/", "/"},
		{"/remote.php/webdav", "/remote.php/webdav/", "/"},

		// 端点 + 子目录：子目录才是工作根
		{"/dav/team", "/dav/", "/team"},
		{"/dav/team/docs", "/dav/team/", "/docs"},
		{"/dav/a/b/c/", "/dav/a/b/", "/c"},

		// 单段路径不拆（/share 可能本身就是端点）
		{"/share", "/share/", "/"},
	}
	for _, c := range cases {
		base, root := splitURLIntoBaseRoot(c.path)
		if base != c.wantBase || root != c.wantRoot {
			t.Errorf("splitURLIntoBaseRoot(%q) = (%q, %q)，期望 (%q, %q)",
				c.path, base, root, c.wantBase, c.wantRoot)
		}
	}
}

// 拆分后拼回的 URL 不能出现重复斜杠。
func TestSplitURLNoDoubleSlash(t *testing.T) {
	for _, p := range []string{"/dav/", "/dav/team", "/dav/team/docs", "/"} {
		base, _ := splitURLIntoBaseRoot(p)
		if len(base) > 1 && base[len(base)-2:] == "//" {
			t.Errorf("splitURLIntoBaseRoot(%q) 的 base 出现重复斜杠: %q", p, base)
		}
	}
}

// 旧配置兼容：URL 里带工作根时要拆开；已明确工作根时不得覆盖。
func TestEnsureURLHasBase(t *testing.T) {
	// 明确工作根 → 原样不动（这是曾经踩过的坑）
	p := &Profile{URL: "https://h/dav/nested/", Root: "/nested"}
	if err := ensureURLHasBase(p); err != nil {
		t.Fatal(err)
	}
	if p.URL != "https://h/dav/nested/" || p.Root != "/nested" {
		t.Errorf("不应改动已有工作根的配置，得到 URL=%q Root=%q", p.URL, p.Root)
	}

	// 没有工作根、URL 带子目录 → 拆开
	p2 := &Profile{URL: "https://h/dav/team/docs/", Root: "/"}
	if err := ensureURLHasBase(p2); err != nil {
		t.Fatal(err)
	}
	if p2.URL != "https://h/dav/team/" || p2.Root != "/docs" {
		t.Errorf("应拆成 https://h/dav/team/ + /docs，得到 URL=%q Root=%q", p2.URL, p2.Root)
	}

	// 端点本身 → 不拆
	p3 := &Profile{URL: "https://h/dav/", Root: "/"}
	if err := ensureURLHasBase(p3); err != nil {
		t.Fatal(err)
	}
	if p3.URL != "https://h/dav/" || p3.Root != "/" {
		t.Errorf("端点不应被拆，得到 URL=%q Root=%q", p3.URL, p3.Root)
	}
}
