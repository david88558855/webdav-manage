package main

import (
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// captureStdout 捕获 emit 写到 stdout 的 JSON。
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("创建管道失败: %v", err)
	}
	os.Stdout = w
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	fn()
	_ = w.Close()
	os.Stdout = old
	return <-done
}

// seedProfile 在临时 HOME 里写一条账号配置。
func seedProfile(t *testing.T, url, root string) {
	t.Helper()
	p, err := configPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Current: "p", Profiles: map[string]*Profile{
		"p": {URL: url, Root: root, Auth: "basic", User: "u", Token: "p", Timeout: 5},
	}}
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// davPropfindXML 造一份只含一条 response 的 PROPFIND 响应。
func davPropfindXML(href string, size int64) string {
	return `<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:"><D:response><D:href>` + href + `</D:href><D:propstat><D:prop>` +
		`<D:getcontentlength>` + strconv.FormatInt(size, 10) + `</D:getcontentlength>` +
		`<D:resourcetype/></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`
}

// 上传后要核对服务端记录的大小。网关/网盘客户端静默截断时，
// 只回「上传完成」等于把数据丢失报成成功。
func TestCmdUpReportsSizeMismatch(t *testing.T) {
	var putBytes int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PUT":
			n, _ := io.Copy(io.Discard, r.Body)
			putBytes = int(n)
			w.WriteHeader(204)
		case "PROPFIND":
			body := davPropfindXML("/dav/ten.txt", 3) // 服务端只认了 3 字节
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(207)
			_, _ = io.WriteString(w, body)
		default:
			w.WriteHeader(405)
		}
	}))
	defer srv.Close()

	withTempConfig(t)
	seedProfile(t, srv.URL+"/dav/", "/")

	local := filepath.Join(t.TempDir(), "ten.txt")
	if err := os.WriteFile(local, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}

	var cmdErr error
	out := captureStdout(t, func() {
		cmdErr = cmdUp([]string{local, "ten.txt", "--force"})
	})
	if cmdErr != nil {
		t.Fatalf("up 失败: %v", cmdErr)
	}
	if putBytes != 10 {
		t.Fatalf("请求体应完整发出 10 字节，实际 %d", putBytes)
	}

	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Size         int64  `json:"size"`
			SizeExpected int64  `json:"size_expected"`
			SizeMismatch bool   `json:"size_mismatch"`
			Note         string `json:"note"`
			Message      string `json:"message"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("输出不是合法 JSON: %v\n%s", err, out)
	}
	if !env.Data.SizeMismatch {
		t.Errorf("应标记 size_mismatch，输出: %s", out)
	}
	if env.Data.SizeExpected != 10 || env.Data.Size != 3 {
		t.Errorf("size_expected=%d size=%d，期望 10 / 3", env.Data.SizeExpected, env.Data.Size)
	}
	if env.Data.Note == "" {
		t.Error("大小不一致时必须给 note，说明可能被截断")
	}
	if env.Data.Message == "上传完成" {
		t.Error("大小不一致时不应再报「上传完成」")
	}
}

// 大小一致时不能出现这些多余字段（避免 AI 误判）。
func TestCmdUpSizeMatchNoNoise(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PUT":
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(201)
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(207)
			_, _ = io.WriteString(w, davPropfindXML("/dav/a.md", 5))
		default:
			w.WriteHeader(405)
		}
	}))
	defer srv.Close()

	withTempConfig(t)
	seedProfile(t, srv.URL+"/dav/", "/")
	local := filepath.Join(t.TempDir(), "a.md")
	if err := os.WriteFile(local, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	var cmdErr error
	out := captureStdout(t, func() { cmdErr = cmdUp([]string{local, "--force"}) })
	if cmdErr != nil {
		t.Fatalf("up 失败: %v", cmdErr)
	}
	if got := countSubstring(out, "size_mismatch"); got != 0 {
		t.Errorf("大小一致时不该有 size_mismatch: %s", out)
	}
	if got := countSubstring(out, "上传完成"); got != 1 {
		t.Errorf("应报「上传完成」，输出: %s", out)
	}
}

// 服务端不返回 getcontentlength 时（Size 恒为 0），不能误报「被截断」。
func TestCmdUpNoSizePropertyNoFalseAlarm(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PUT":
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(201)
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(207)
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:"><D:response><D:href>/dav/b.txt</D:href><D:propstat><D:prop>
<D:resourcetype/></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`)
		default:
			w.WriteHeader(405)
		}
	}))
	defer srv.Close()

	withTempConfig(t)
	seedProfile(t, srv.URL+"/dav/", "/")
	local := filepath.Join(t.TempDir(), "b.txt")
	if err := os.WriteFile(local, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	var cmdErr error
	out := captureStdout(t, func() { cmdErr = cmdUp([]string{local, "--force"}) })
	if cmdErr != nil {
		t.Fatalf("up 失败: %v", cmdErr)
	}
	if countSubstring(out, "size_mismatch") != 0 {
		t.Errorf("服务端未给大小时不该报 size_mismatch: %s", out)
	}
}

func countSubstring(s, sub string) int {
	n := 0
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			n++
		}
	}
	return n
}

// ls / get / base 多给位置参数时必须报 usage_error：
// 静默忽略会让 AI 把 `dav ls 2026 11` 当成「11 不存在」。
func TestSinglePathCommandsRejectExtraArgs(t *testing.T) {
	withTempConfig(t)
	cases := map[string]func([]string) error{
		"ls":   cmdLs,
		"get":  cmdGet,
		"base": cmdBase,
	}
	for name, fn := range cases {
		var err error
		_ = captureStdout(t, func() { err = fn([]string{"a", "b"}) })
		if err == nil {
			t.Errorf("%s 应拒绝多余参数", name)
			continue
		}
		if toApp(err).Code != CodeUsage {
			t.Errorf("%s 的错误码 = %s，期望 %s", name, toApp(err).Code, CodeUsage)
		}
	}
}

// `--` 之后的参数必须原样作为位置参数，不能被当成全局选项或子命令 flag。
// 否则名字恰好是 --timeout / --profile 的文件或远端路径无法操作。
func TestDoubleDashProtectsPositionalArgs(t *testing.T) {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Bool("dry-run", false, "")

	// --timeout 在 -- 之后：应作为位置参数，不触发 --timeout 需要秒数的校验
	_, _, _, _, pos, err := splitCommon(fs, []string{"--", "--timeout"})
	if err != nil {
		t.Fatalf("-- 之后的参数不应被当选项解析: %v", err)
	}
	if len(pos) != 1 || pos[0] != "--timeout" {
		t.Errorf("位置参数应为 [--timeout]，得到 %v", pos)
	}

	// -- 之前的全局选项仍正常生效
	profile, _, timeout, _, pos2, err := splitCommon(fs, []string{"--profile", "work", "--timeout", "30", "--", "--profile", "x.md"})
	if err != nil {
		t.Fatal(err)
	}
	if profile != "work" || timeout != 30 {
		t.Errorf("-- 之前的全局选项解析错误: profile=%q timeout=%d", profile, timeout)
	}
	if len(pos2) != 2 || pos2[0] != "--profile" || pos2[1] != "x.md" {
		t.Errorf("-- 之后应原样保留两个位置参数，得到 %v", pos2)
	}
}

// -h / --help 是「查用法」，不该当成参数错误（退出码 2）。
func TestSubcommandHelpIsNotAnError(t *testing.T) {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Int("depth", 1, "")
	_, err := parseFlagSet(fs, []string{"-h"})
	if err == nil {
		t.Fatal("-h 应返回 helpRequest")
	}
	hr, ok := err.(*helpRequest)
	if !ok {
		t.Fatalf("应返回 *helpRequest，实际 %T: %v", err, err)
	}
	if hr.cmd != "ls" {
		t.Errorf("cmd = %q，期望 ls", hr.cmd)
	}
	if cmdHelp(hr.cmd) == "" {
		t.Error("帮助内容为空")
	}
}
