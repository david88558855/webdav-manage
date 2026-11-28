package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// 把配置目录指到临时目录，让 configPath() 落在里面。
// 用 DAV_CONFIG_DIR 显式覆盖：配置默认跟随二进制所在的技能目录，不再读系统
// 配置目录，因此不能靠改 HOME/XDG 来隔离（Windows 上尤其无效）。t.Setenv
// 会自动恢复，测试结束不污染后续用例，也不碰用户真实配置。
func withTempConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DAV_CONFIG_DIR", dir)
	return dir
}

// 配置文件里出现 "名字": null 时不能 panic（曾经会 SIGSEGV）。
func TestLoadConfigToleratesNullProfile(t *testing.T) {
	withTempConfig(t)
	p, err := configPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := `{"current":"a","profiles":{"a":null,"b":{"url":"http://h/dav/","root":"/","auth":"basic"}}}`
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if _, ok := cfg.Profiles["a"]; ok {
		t.Error("null 的账号应被剔除")
	}
	if got := cfg.Profiles["b"]; got == nil || got.Name != "b" {
		t.Errorf("正常账号应保留且 Name 已回填，得到 %#v", got)
	}
}

// 配置文件完全损坏时应返回 AppError，而不是 panic 或裸错误。
func TestLoadConfigBrokenJSON(t *testing.T) {
	withTempConfig(t)
	p, _ := configPath()
	os.MkdirAll(filepath.Dir(p), 0o700)
	os.WriteFile(p, []byte("{ this is not json"), 0o600)

	_, err := loadConfig()
	if err == nil {
		t.Fatal("损坏的配置应报错")
	}
	ae := toApp(err)
	if ae.Code != CodeInternal {
		t.Errorf("应为 internal_error，得到 %q", ae.Code)
	}
}

// 并发 login 不能互相覆盖（曾经 8 个并发会丢 1 个账号）。
func TestUpdateConfigNoLostUpdate(t *testing.T) {
	withTempConfig(t)

	const n = 12
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("p%d", i)
			_, err := updateConfig(func(c *Config) error {
				c.Profiles[name] = &Profile{URL: "http://h/dav/", Root: "/", Auth: "basic"}
				c.Current = name
				return nil
			})
			errs[i] = err
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 个并发写入失败: %v", i, err)
		}
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Profiles) != n {
		t.Fatalf("应有 %d 个账号，实际 %d 个（丢了更新）", n, len(cfg.Profiles))
	}
	// current 必须是最后写入者之一，且真实存在
	if _, ok := cfg.Profiles[cfg.Current]; !ok {
		t.Errorf("current=%q 指向不存在的账号", cfg.Current)
	}
}

// 陈旧锁必须能被接管，否则一次崩溃会永久锁死工具。
func TestConfigLockStaleTakeover(t *testing.T) {
	withTempConfig(t)
	p, _ := configPath()
	dir := filepath.Dir(p)
	os.MkdirAll(dir, 0o700)
	lockPath := filepath.Join(dir, ".lock")
	if err := os.WriteFile(lockPath, []byte("999999 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * lockStaleAfter)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}

	lock, err := acquireConfigLock()
	if err != nil {
		t.Fatalf("陈旧锁应被接管，却失败了: %v", err)
	}
	lock.release()
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Error("释放后锁文件应被删除")
	}
}

// 陈旧锁的持有者若仍活着（pid 有效），不能被接管——否则两个进程会同时
// 进入临界区，丢掉并发登录的账号。用当前进程 pid 模拟「持有者还活着」。
func TestConfigLockNotStolenFromLiveProcess(t *testing.T) {
	withTempConfig(t)
	p, _ := configPath()
	dir := filepath.Dir(p)
	os.MkdirAll(dir, 0o700)
	lockPath := filepath.Join(dir, ".lock")
	// 写入当前进程 pid（一定存活），时间戳设成很旧
	if err := os.WriteFile(lockPath, []byte(fmt.Sprintf("%d 0\n", os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * lockStaleAfter)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	// 锁被活进程持有且已过期外观：acquire 应在 5 秒后放弃，而不是接管删锁。
	// 为避免测试真等 5 秒，这里只验证接管路径没有把活进程的锁删掉：
	// 调用一次后立即检查锁文件仍存在且内容未变。
	done := make(chan struct{})
	go func() {
		_, _ = acquireConfigLock()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(8 * time.Second): // 持锁不放时最多等 5s + 余量
		t.Fatal("acquireConfigLock 超时未返回")
	}
	content, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("活进程的锁不应被删除: %v", err)
	}
	if !strings.HasPrefix(string(content), fmt.Sprintf("%d ", os.Getpid())) {
		t.Errorf("锁内容被改写，疑似被接管: %q", content)
	}
}

// configFilesIn 必须按指定目录定位，不能用当前二进制目录——
// 多 agent 场景下从 A 卸载 B 时，purge 要删 B 的配置而非 A 的。
func TestConfigFilesInUsesGivenDir(t *testing.T) {
	wantDir := filepath.Join("some", "agent", "skills", "webdav")
	files := configFilesIn(wantDir)
	if len(files) != 2 {
		t.Fatalf("应返回 config.json 与 .lock 两个路径，得到 %v", files)
	}
	if filepath.Base(files[0]) != "config.json" || filepath.Base(files[1]) != ".lock" {
		t.Errorf("文件名不对: %v", files)
	}
	for _, f := range files {
		if filepath.Dir(f) != wantDir {
			t.Errorf("未按指定目录定位: %v", f)
		}
	}
}

// 服务端返回越界 href 时，条目必须被丢弃（否则递归列举会跑出工作根）。
func TestParseMultistatusDropsOutsideHref(t *testing.T) {
	body := []byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response>
    <D:href>/dav/docs/</D:href>
    <D:propstat><D:status>HTTP/1.1 200 OK</D:status>
      <D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop>
    </D:propstat>
  </D:response>
  <D:response>
    <D:href>/dav/docs/a.md</D:href>
    <D:propstat><D:status>HTTP/1.1 200 OK</D:status>
      <D:prop><D:getcontentlength>3</D:getcontentlength></D:prop>
    </D:propstat>
  </D:response>
  <D:response>
    <D:href>/etc/passwd</D:href>
    <D:propstat><D:status>HTTP/1.1 200 OK</D:status>
      <D:prop><D:getcontentlength>9</D:getcontentlength></D:prop>
    </D:propstat>
  </D:response>
</D:multistatus>`)

	c := &Client{base: mustURL(t, "http://h/dav/"), root: "/"}
	entries, err := parseMultistatus(body, c, "/docs", "1")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !withinBase("/docs", e.Path) {
			t.Errorf("越界条目未被丢弃: %q", e.Path)
		}
	}
	if len(entries) != 1 {
		t.Fatalf("应只剩 1 条（自身被剔除、越界条目被丢弃），实际 %d: %#v", len(entries), entries)
	}
	if entries[0].Name != "a.md" {
		t.Errorf("留下的应是 a.md，得到 %q", entries[0].Name)
	}
}

// 文件名里字面含 %20 时，href 只应解码一次，否则名字被改写成空格。
func TestHrefDecodedOnce(t *testing.T) {
	c := &Client{base: mustURL(t, "http://h/dav/"), root: "/"}

	// 服务端对「名字真是 a%20b.txt」的文件，href 里会把 % 编码成 %25
	got := c.hrefToRemote("/dav/a%2520b.txt")
	if got != "/a%20b.txt" {
		t.Errorf("单次解码应得到 /a%%20b.txt，实际 %q", got)
	}

	// 普通中文文件名仍要正确解码
	if got := c.hrefToRemote("/dav/%E4%B8%AD.md"); got != "/中.md" {
		t.Errorf("中文文件名解码错误: %q", got)
	}
}

// 空目录必须返回 0 条，不能把目录自己当成子项。
func TestParseMultistatusEmptyDir(t *testing.T) {
	body := []byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response>
    <D:href>/dav/empty/</D:href>
    <D:propstat><D:status>HTTP/1.1 200 OK</D:status>
      <D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop>
    </D:propstat>
  </D:response>
</D:multistatus>`)
	c := &Client{base: mustURL(t, "http://h/dav/"), root: "/"}
	entries, err := parseMultistatus(body, c, "/empty", "1")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("空目录应返回 0 条，实际 %d: %#v", len(entries), entries)
	}
}

// 配置里的账号名不能被 JSON 里的键名漏掉（Name 必须回填）。
func TestProfileNameBackfilled(t *testing.T) {
	withTempConfig(t)
	p, _ := configPath()
	os.MkdirAll(filepath.Dir(p), 0o700)
	cfg := &Config{Current: "work", Profiles: map[string]*Profile{
		"work": {URL: "http://h/dav/", Root: "/x", Auth: "basic"},
	}}
	b, _ := json.Marshal(cfg)
	os.WriteFile(p, b, 0o600)

	got, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(got.Profiles["work"].Name, "work") {
		t.Errorf("Name 未回填: %q", got.Profiles["work"].Name)
	}
}
