package main

import (
	"net/url"
	"strings"
	"testing"
)

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatalf("解析地址失败 %s: %v", s, err)
	}
	return u
}

func TestDeriveName(t *testing.T) {
	cases := []struct {
		url  string
		root string
		want string
	}{
		{"https://nas.example.com/dav/", "/", "nas.example.com"},
		{"https://nas.example.com/dav/", "/team/docs", "nas.example.com-docs"},
		{"http://127.0.0.1:18080/dav/", "/", "127.0.0.1_18080"},
		{"https://nas.example.com:443/dav/", "/", "nas.example.com"}, // 默认端口不写进名字
		{"http://nas.example.com:80/dav/", "/", "nas.example.com"},
		{"https://nas.example.com:5000/dav/", "/", "nas.example.com_5000"},
		{"https://nas.example.com/dav/", "/a b", "nas.example.com-a_b"}, // 空格等非法字符要被替换
	}
	for _, c := range cases {
		got := deriveName(mustURL(t, c.url), c.root)
		if got != c.want {
			t.Errorf("deriveName(%s, %s) = %q, 期望 %q", c.url, c.root, got, c.want)
		}
		if strings.ContainsAny(got, ": /\\") {
			t.Errorf("deriveName(%s, %s) 产生了非法字符: %q", c.url, c.root, got)
		}
	}
}

func TestProfileIdentity(t *testing.T) {
	base := profileIdentity("https://nas/dav/", "/", "alice")
	same := []string{
		profileIdentity("https://nas/dav", "/", "alice"),      // 结尾斜杠无所谓
		profileIdentity("HTTPS://NAS/dav/", "/", "alice"),     // 大小写无所谓
		profileIdentity("  https://nas/dav/  ", "/", "alice"), // 前后空格无所谓
	}
	for i, s := range same {
		if s != base {
			t.Errorf("第 %d 条应判定为同一账号: %q != %q", i+1, s, base)
		}
	}

	diff := []string{
		profileIdentity("https://nas/dav/", "/", "bob"),        // 同一地址不同用户
		profileIdentity("https://nas/dav/", "/team", "alice"),  // 同一用户不同工作根
		profileIdentity("https://nas2/dav/", "/", "alice"),     // 不同主机
		profileIdentity("https://nas:5000/dav/", "/", "alice"), // 同主机不同端口
	}
	for i, s := range diff {
		if s == base {
			t.Errorf("第 %d 条不应判定为同一账号: %q", i+1, s)
		}
	}
}

func newCfg() *Config {
	return &Config{Profiles: map[string]*Profile{}}
}

func mkProf(rawURL, root, user string) *Profile {
	return &Profile{URL: rawURL, Root: root, User: user, Auth: "basic"}
}

// 同一地址不同用户：第二个账号必须另起名字，不能把第一个顶掉。
func TestPickProfileNameSameURLDiffUser(t *testing.T) {
	cfg := newCfg()
	u := mustURL(t, "https://nas.example.com/dav/")

	p1 := mkProf("https://nas.example.com/dav/", "/", "alice")
	n1, r1, err := pickProfileName(cfg, "", u, p1)
	if err != nil || r1 != nil || n1 != "nas.example.com-alice" {
		t.Fatalf("首个账号应为 nas.example.com-alice，得到 %q replaced=%v err=%v", n1, r1, err)
	}
	cfg.Profiles[n1] = p1

	p2 := mkProf("https://nas.example.com/dav/", "/", "bob")
	n2, r2, err := pickProfileName(cfg, "", u, p2)
	if err != nil {
		t.Fatal(err)
	}
	if n2 == n1 {
		t.Fatalf("不同用户不能落到同一个账号名 %q", n2)
	}
	if n2 != "nas.example.com-bob" {
		t.Errorf("期望 nas.example.com-bob，得到 %q", n2)
	}
	if r2 != nil {
		t.Errorf("不应报告覆盖，replaced=%v", r2)
	}
}

// 同一账号重登：复用原名，属于刷新凭证。
func TestPickProfileNameSameAccountReuse(t *testing.T) {
	cfg := newCfg()
	u := mustURL(t, "https://nas.example.com/dav/")
	p := mkProf("https://nas.example.com/dav/", "/", "alice")
	n, _, _ := pickProfileName(cfg, "", u, p)
	cfg.Profiles[n] = p
	cfg.Current = n

	again := mkProf("https://nas.example.com/dav/", "/", "alice")
	n2, r2, err := pickProfileName(cfg, "", u, again)
	if err != nil {
		t.Fatal(err)
	}
	if n2 != n {
		t.Errorf("重登应复用 %q，得到 %q", n, n2)
	}
	if r2 == nil {
		t.Error("应返回被刷新的旧配置")
	}
}

// 当初用 --name 起的名字，之后不带 --name 重登也要认出来，不能造出重复账号。
func TestPickProfileNameReuseExplicitlyNamed(t *testing.T) {
	cfg := newCfg()
	u := mustURL(t, "https://nas.example.com/dav/")
	p := mkProf("https://nas.example.com/dav/", "/", "alice")
	n, _, _ := pickProfileName(cfg, "work", u, p)
	if n != "work" {
		t.Fatalf("显式名字应被采用，得到 %q", n)
	}
	cfg.Profiles[n] = p
	cfg.Current = n

	n2, _, err := pickProfileName(cfg, "", u, mkProf("https://nas.example.com/dav/", "/", "alice"))
	if err != nil {
		t.Fatal(err)
	}
	if n2 != "work" {
		t.Errorf("应复用已有的 work，得到 %q", n2)
	}
	if len(cfg.Profiles) != 1 {
		t.Errorf("不该新增账号，现有 %d 个", len(cfg.Profiles))
	}
}

// 显式 --name 覆盖了另一个账号时，要把被覆盖的是谁报出来。
func TestPickProfileNameExplicitOverwriteReports(t *testing.T) {
	cfg := newCfg()
	u := mustURL(t, "https://nas.example.com/dav/")
	old := mkProf("https://nas.example.com/dav/", "/", "alice")
	cfg.Profiles["prod"] = old

	p := mkProf("https://nas.example.com/dav/", "/", "bob")
	n, replaced, err := pickProfileName(cfg, "prod", u, p)
	if err != nil {
		t.Fatal(err)
	}
	if n != "prod" || replaced == nil || replaced.User != "alice" {
		t.Fatalf("应覆盖 prod 并报告 alice，得到 name=%q replaced=%v", n, replaced)
	}
}

// 序号兜底：nas.example.com-bob 被别的账号占了，就要继续往后找。
func TestPickProfileNameNumericFallback(t *testing.T) {
	cfg := newCfg()
	u := mustURL(t, "https://nas.example.com/dav/")
	cfg.Profiles["nas.example.com-bob"] = mkProf("https://other/dav/", "/", "bob")

	n, _, err := pickProfileName(cfg, "", u, mkProf("https://nas.example.com/dav/", "/", "bob"))
	if err != nil {
		t.Fatal(err)
	}
	if n != "nas.example.com-bob-2" {
		t.Errorf("期望 nas.example.com-bob-2，得到 %q", n)
	}
}

// 无用户名的 bearer 账号：同样不能互相覆盖。
func TestPickProfileNameBearerNoUser(t *testing.T) {
	cfg := newCfg()
	u := mustURL(t, "https://nas.example.com/dav/")
	p := &Profile{URL: "https://nas.example.com/dav/", Root: "/", Auth: "bearer"}
	n1, _, _ := pickProfileName(cfg, "", u, p)
	cfg.Profiles[n1] = p

	n2, _, err := pickProfileName(cfg, "", u, &Profile{URL: "https://nas.example.com/dav/", Root: "/t", Auth: "bearer"})
	if err != nil {
		t.Fatal(err)
	}
	if n2 == n1 {
		t.Errorf("不同工作根的 bearer 账号不能同名: %q", n2)
	}
}

// 名字里的用户名要被清洗，不能出现路径分隔符之类。
func TestSanitizeNamePart(t *testing.T) {
	cases := map[string]string{
		"alice":          "alice",
		"a b":            "a_b",
		"domain\\alice":  "domain_alice",
		"corp/alice":     "corp_alice",
		"alice@corp.com": "alice@corp.com",
	}
	for in, want := range cases {
		if got := sanitizeNamePart(in); got != want {
			t.Errorf("sanitizeNamePart(%q) = %q, 期望 %q", in, got, want)
		}
	}
}

func TestProfileLabel(t *testing.T) {
	p := &Profile{URL: "https://nas.example.com:5000/dav/", User: "alice"}
	if got := profileLabel(p); got != "alice@nas.example.com:5000" {
		t.Errorf("得到 %q", got)
	}
	if got := profileLabel(&Profile{URL: "https://nas.example.com/dav/"}); got != "nas.example.com" {
		t.Errorf("无用户名时应只显主机，得到 %q", got)
	}
}
