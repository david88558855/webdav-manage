package main

import "testing"

// 路径层是「工作根隔离」这条安全承诺的地基，必须单独测。
// 黑盒测试覆盖不到大量边界组合，这里逐条钉住语义。

func TestNormalizeRemote(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		escaped bool
		why     string
	}{
		{"", "/", false, "空路径即根"},
		{"/", "/", false, "根"},
		{"a/b", "/a/b", false, "相对补前导斜杠"},
		{"a//b", "/a/b", false, "连续斜杠折叠"},
		{"./a/./b", "/a/b", false, "点段丢弃"},
		{"/a/b/../c", "/a/c", false, "正常的 .. 回退"},
		{"../a", "/a", true, "越顶需标记 escaped"},
		{"/a/../../x", "/x", true, "多次越顶仍标记"},
		{`a\b\c`, "/a/b/c", false, "反斜杠统一为斜杠"},
		{"  空格/名  ", "/空格/名", false, "去首尾空白"},
		{"/中文/目录/文件.md", "/中文/目录/文件.md", false, "中文原样保留"},
		{"a/..", "/", false, "退到根但未越顶"},
	}
	for _, c := range cases {
		got, esc := normalizeRemote(c.in)
		if got != c.want {
			t.Errorf("normalizeRemote(%q) = %q, 期望 %q（%s）", c.in, got, c.want, c.why)
		}
		if esc != c.escaped {
			t.Errorf("normalizeRemote(%q) escaped = %v, 期望 %v（%s）", c.in, esc, c.escaped, c.why)
		}
	}
}

func TestWithinBase(t *testing.T) {
	cases := []struct {
		base, p string
		want    bool
		why     string
	}{
		{"/", "/anything/here", true, "根包含一切"},
		{"/docs", "/docs", true, "自身在范围内"},
		{"/docs", "/docs/a.md", true, "子路径"},
		{"/docs", "/docs2/a.md", false, "段边界：不能让 /docs 吞掉 /docs2"},
		{"/docs", "/other", false, "兄弟目录"},
		{"/docs", "/", false, "根不在 /docs 内"},
		{"/a/b", "/a/b/c", true, "多级子路径"},
		{"/a/b", "/a", false, "父目录不算在内"},
	}
	for _, c := range cases {
		if got := withinBase(c.base, c.p); got != c.want {
			t.Errorf("withinBase(%q, %q) = %v, 期望 %v（%s）", c.base, c.p, got, c.want, c.why)
		}
	}
}

func TestJoinRemote(t *testing.T) {
	cases := []struct {
		base, rel, want string
		why             string
	}{
		{"/", "a", "/a", "根下相对路径"},
		{"/docs", "a", "/docs/a", "工作根下相对路径"},
		{"/docs", "/a", "/docs/a", "以 / 开头仍按相对工作根处理"},
		{"/docs", "..", "/", ".. 可退出工作根（由调用方判界）"},
		{"/docs", "../other", "/other", "退出后的路径不自动钳回"},
		{"/docs", "", "/docs", "空输入即工作根本身"},
		{"/docs", ".", "/docs", "点即本身"},
		{"/a/b", "c/d", "/a/b/c/d", "多级"},
	}
	for _, c := range cases {
		if got := joinRemote(c.base, c.rel); got != c.want {
			t.Errorf("joinRemote(%q, %q) = %q, 期望 %q（%s）", c.base, c.rel, got, c.want, c.why)
		}
	}
}

func TestEscapeRemote(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/a/b.md", "/a/b.md"},
		{"/中文.md", "/%E4%B8%AD%E6%96%87.md"},
		{"/a b.txt", "/a%20b.txt"},
		{"/50%.md", "/50%25.md"},
		{"/a+b.md", "/a+b.md"},
		{"/", "/"},
	}
	for _, c := range cases {
		if got := escapeRemote(c.in); got != c.want {
			t.Errorf("escapeRemote(%q) = %q, 期望 %q", c.in, got, c.want)
		}
	}
}

// displayPath 决定 AI 看到的路径形式，错了会让 AI 拼出错路径。
func TestDisplayPath(t *testing.T) {
	cases := []struct{ base, p, want string }{
		{"/", "/a/b", "a/b"},
		{"/docs", "/docs", "."},
		{"/docs", "/docs/a", "a"},
		{"/docs", "/docs/a/b", "a/b"},
	}
	for _, c := range cases {
		if got := displayPath(c.base, c.p); got != c.want {
			t.Errorf("displayPath(%q, %q) = %q, 期望 %q", c.base, c.p, got, c.want)
		}
	}
}

func TestBaseName(t *testing.T) {
	cases := []struct {
		p     string
		isDir bool
		want  string
	}{
		{"/a/b.md", false, "b.md"},
		{"/a/dir", true, "dir"},
		{"/", false, "/"},
		{"/single", false, "single"},
	}
	for _, c := range cases {
		if got := baseName(c.p, c.isDir); got != c.want {
			t.Errorf("baseName(%q, %v) = %q, 期望 %q", c.p, c.isDir, got, c.want)
		}
	}
}
