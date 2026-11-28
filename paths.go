package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 远端路径一律用「解码后的 UTF-8、以 / 开头、不带协议与主机」的形式在内部传递。
// 进：用户输入 -> normalizeRemote；出：normalizeRemote -> url.PathEscape 逐段编码。

// normalizeRemote 清理路径并返回 (规范化路径, 是否发生了越界)。
// 越界指 .. 把路径顶出了根，例如 "/a/../../x" -> "/x" 且 outside 表示曾试图越界。
func normalizeRemote(p string) (string, bool) {
	// 统一分隔符，Windows 用户/AI 可能写成反斜杠
	p = strings.ReplaceAll(p, "\\", "/")
	// 全角空格等不影响，但去首尾空白是必要的
	p = strings.TrimSpace(p)

	escaped := false
	segs := strings.Split(p, "/")
	out := make([]string, 0, len(segs))
	for _, s := range segs {
		switch s {
		case "", ".":
			continue
		case "..":
			if len(out) == 0 {
				escaped = true
				continue
			}
			out = out[:len(out)-1]
		default:
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return "/", escaped
	}
	return "/" + strings.Join(out, "/"), escaped
}

// joinRemote 把 base 与用户给的相对/绝对路径拼成最终远端路径。
// 绝对路径（以 / 开头）视为相对 base —— 这是关键：AI 写 /2026/a.md 时
// 期望的是「base 下的 2026/a.md」，而不是服务器根。
//
// 越界处理：先拼（不先清理），再整体规范化，这样 "../x" 能真正退到 base 之外，
// 交给调用方用 withinBase 判断；若先清理输入，".." 会在 base 内部被消化掉，
// 导致 base 边界形同虚设。
func joinRemote(base, p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	b, _ := normalizeRemote(base)
	if b == "/" {
		n, _ := normalizeRemote(p)
		return n
	}
	if p == "" || p == "." {
		return b
	}
	// 绝对路径与相对路径都按「相对 base」处理，拼完再整体规范化
	n, _ := normalizeRemote(b + "/" + p)
	return n
}

func joinClean(base, rel string) string {
	b, _ := normalizeRemote(base)
	q, _ := normalizeRemote(rel)
	if q == "/" {
		return b
	}
	if b == "/" {
		return q
	}
	return b + q
}

// withinBase 判断规范化的远端路径是否在 base 之内（含 base 本身）。
// 只做纯字符串前缀比较，但在段边界上比较，避免 /docs2 被 /docs 误判为子目录。
func withinBase(base, p string) bool {
	b, _ := normalizeRemote(base)
	if b == "/" {
		return true
	}
	if p == b {
		return true
	}
	return strings.HasPrefix(p, b+"/")
}

// escapeRemote 把规范化远端路径逐段 URL 编码，用于拼接请求 URL。
// 逐段编码而不是整串编码，是为了保留 / 分隔符。
func escapeRemote(p string) string {
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return "/" + strings.Join(segs, "/")
}

// displayPath 把绝对远端路径转成相对 base 的展示形式，AI 看起来更自然。
// 只在段边界上裁剪：base=/docs 时 /docs2/x 不能被剪成 "2/x"，
// 那种路径只会在 --allow-outside 时出现，展示成 "docs2/x" 才说得通。
func displayPath(base, p string) string {
	b, _ := normalizeRemote(base)
	if p == b {
		return "."
	}
	if b == "/" {
		return strings.TrimPrefix(p, "/")
	}
	if strings.HasPrefix(p, b+"/") {
		return strings.TrimPrefix(p, b+"/")
	}
	// 不在工作根内：给服务器绝对路径（去掉前导 /），不要硬剪前缀
	return strings.TrimPrefix(p, "/")
}

// unescapeHref 解掉服务器返回 href 中的百分号编码。
// href 可能是绝对 URL（http://host/path）也可能是绝对路径，这里统一取路径部分。
func unescapeHref(href string) string {
	h := strings.TrimSpace(href)
	if u, err := url.Parse(h); err == nil && u.Path != "" {
		// url.Parse 会自动解码 u.Path（EscapedPath 是编码后的）
		return u.Path
	}
	if d, err := url.PathUnescape(h); err == nil {
		return d
	}
	return h
}

// ---------- 本机配置与凭证 ----------

type Profile struct {
	Name     string `json:"-"`
	URL      string `json:"url"`  // 完整 WebDAV 根地址，如 https://nas/dav/team
	Root     string `json:"root"` // 用户指定的工作根（相对服务器，如 /team/docs 或 /）
	User     string `json:"user,omitempty"`
	Auth     string `json:"auth"` // basic | bearer
	Token    string `json:"token,omitempty"`
	Insecure bool   `json:"insecure,omitempty"`
	Timeout  int    `json:"timeout,omitempty"` // 秒
}

type Config struct {
	Current  string              `json:"current"`
	Profiles map[string]*Profile `json:"profiles"`
}

// configPath 返回账号配置文件路径。
//
// 配置与技能（二进制 + SKILL.md）同目录，让技能自包含：拷走整个目录，
// 账号也跟着走；卸载不 purge 时配置原样留在技能目录，重装即可接着用。
// 这样也彻底不碰系统配置目录（APPDATA / XDG_CONFIG_HOME）。
//
// 定位依据是「当前运行的二进制所在目录」，并解析符号链接——通过 PATH 里的
// 命令入口（软链）调用时，要落到真实二进制所在的技能目录，而不是软链目录。
//
// DAV_CONFIG_DIR 是显式覆盖：供测试把配置隔离到临时目录，也方便高级用法
// 指定位置。它一旦设置，优先于二进制目录。
func configPath() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("DAV_CONFIG_DIR")); dir != "" {
		return filepath.Join(dir, "config.json"), nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", newErr(CodeInternal, "无法确定技能目录: "+err.Error(),
			"可用 DAV_CONFIG_DIR 显式指定配置目录")
	}
	if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = resolved
	}
	return filepath.Join(filepath.Dir(exe), "config.json"), nil
}

// configFilesIn 返回指定目录下 dav 拥有的两个配置文件（账号配置 + 并发锁）。
// 卸载 --purge 必须用「目标技能目录」而不是「当前运行二进制所在目录」来定位，
// 否则从 A 的二进制卸载 B 时会删掉 A 的账号、还留下 B 的凭证。
func configFilesIn(dir string) []string {
	if dir == "" {
		return nil
	}
	return []string{filepath.Join(dir, "config.json"), filepath.Join(dir, ".lock")}
}

func loadConfig() (*Config, error) {
	p, err := configPath()
	if err != nil {
		return nil, newErr(CodeInternal, "无法确定配置目录: "+err.Error(), "可用 DAV_CONFIG_DIR 显式指定配置目录")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return &Config{Profiles: map[string]*Profile{}}, nil
		}
		return nil, newErr(CodeInternal, "读取配置失败: "+err.Error(), "")
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, newErr(CodeInternal, "配置文件损坏: "+err.Error(), "可以删除 "+p+" 后重新 login")
	}
	if c.Profiles == nil {
		c.Profiles = map[string]*Profile{}
	}
	// 手工编辑过的配置可能出现 "名字": null。这里必须剔除，
	// 否则下面一取 Name 就是空指针崩溃——CLI 不该因为配置脏而 panic。
	for name, prof := range c.Profiles {
		if prof == nil {
			delete(c.Profiles, name)
			continue
		}
		prof.Name = name
	}
	return &c, nil
}

func saveConfig(c *Config) error {
	p, err := configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return newErr(CodeInternal, "创建配置目录失败: "+err.Error(), "")
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	// 先写临时文件再改名，避免写一半断电留下坏配置。
	// 用 CreateTemp 生成唯一文件名，避免两个 dav 进程同时写入时互相踩到 .tmp。
	f, err := os.CreateTemp(filepath.Dir(p), "config-*.tmp")
	if err != nil {
		return newErr(CodeInternal, "写入配置失败: "+err.Error(), "")
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return newErr(CodeInternal, "写入配置失败: "+err.Error(), "")
	}
	// 落盘再改名：rename 只保证「不会写坏」，不保证断电后内容还在。
	// Sync 把数据真正刷到磁盘，避免突然断电丢了刚添加的账号。
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return newErr(CodeInternal, "写入配置失败: "+err.Error(), "")
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return newErr(CodeInternal, "写入配置失败: "+err.Error(), "")
	}
	if err := os.Chmod(tmp, 0o600); err != nil && runtime.GOOS != "windows" {
		os.Remove(tmp)
		return newErr(CodeInternal, "设置配置权限失败: "+err.Error(), "")
	}
	if err := replaceFile(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// ---------- 配置的并发保护 ----------

// lockStaleAfter 之后认为锁文件是「进程崩溃留下的」，可以接管。
const lockStaleAfter = 20 * time.Second

// configLock 保护「读 → 改 → 写」这段临界区。
//
// 为什么必须有：多个 agent 会话并发执行 dav 时，A 读到配置、B 也读到同一份，
// 各自加了自己的账号再写回，后写的会把前者的账号整个抹掉（实测 8 个并发
// login 会稳定丢 1 个）。saveConfig 的原子 rename 只保证「文件不会写坏」，
// 不保证「不丢更新」，所以需要额外的互斥。
//
// 用 O_EXCL 建锁文件实现，不依赖 flock（Windows 上没有对应标准库）。
// 锁文件里写入 pid 与时间，便于诊断；超过 lockStaleAfter 未被释放则视为
// 崩溃残留，直接接管，避免一次异常退出把工具永久锁死。
type configLock struct {
	path string
	held bool
}

// parseLockContent 解析锁文件内容 " pid unix秒\n"。返回 (pid, 时间, 是否合法)。
func parseLockContent(s string) (pid int, sec int64, ok bool) {
	fields := strings.Fields(s)
	if len(fields) != 2 {
		return 0, 0, false
	}
	p, err1 := strconv.Atoi(fields[0])
	t, err2 := strconv.ParseInt(fields[1], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return p, t, true
}

func acquireConfigLock() (*configLock, error) {
	p, err := configPath()
	if err != nil {
		return nil, newErr(CodeInternal, "无法确定配置目录: "+err.Error(), "可用 DAV_CONFIG_DIR 显式指定配置目录")
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, newErr(CodeInternal, "创建配置目录失败: "+err.Error(), "")
	}
	lockPath := filepath.Join(dir, ".lock")

	deadline := time.Now().Add(5 * time.Second)
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintf(f, "%d %d\n", os.Getpid(), time.Now().Unix())
			f.Close()
			return &configLock{path: lockPath, held: true}, nil
		}
		if !os.IsExist(err) {
			return nil, newErr(CodeInternal, "创建配置锁失败: "+err.Error(), "")
		}
		// 锁已存在：可能是别人正在写，也可能是崩溃残留。
		// 接管前先确认持有者确实已经不在了——避免误删正在工作的进程刚建的锁。
		if st, serr := os.Stat(lockPath); serr == nil && time.Since(st.ModTime()) > lockStaleAfter {
			content, _ := os.ReadFile(lockPath)
			pid, _, parsed := parseLockContent(string(content))
			if parsed && processAlive(pid) {
				// 锁虽旧但持有者还活着：可能是长事务或系统时钟被调整过，
				// 交给对方释放，不要接管。仍要检查 deadline，避免无限等待。
				if time.Now().After(deadline) {
					return nil, newErr(CodeInternal,
						"配置正被另一个 dav 进程修改（等待 5 秒仍未释放）",
						"若确认没有其他 dav 在运行，可删除锁文件后重试: "+lockPath)
				}
				time.Sleep(20 * time.Millisecond)
				continue
			}
			// 再次确认：从判定陈旧到真正删除之间，锁可能已被别的进程接管。
			// 比对内容与 mtime，不一致就退回循环重新判断，避免删掉别人的新锁。
			st2, serr2 := os.Stat(lockPath)
			content2, _ := os.ReadFile(lockPath)
			if serr2 == nil && st2.ModTime().Equal(st.ModTime()) && string(content2) == string(content) {
				_ = os.Remove(lockPath) // 陈旧锁，接管
			}
			continue
		}
		if time.Now().After(deadline) {
			return nil, newErr(CodeInternal,
				"配置正被另一个 dav 进程修改（等待 5 秒仍未释放）",
				"若确认没有其他 dav 在运行，可删除锁文件后重试: "+lockPath)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (l *configLock) release() {
	if l == nil || !l.held {
		return
	}
	l.held = false
	_ = os.Remove(l.path)
}

// updateConfig 在锁保护下完成一次「读 → 改 → 写」。
// 所有会修改配置的命令都必须走这里，否则并发时会静默丢更新。
func updateConfig(mutate func(*Config) error) (*Config, error) {
	lock, err := acquireConfigLock()
	if err != nil {
		return nil, err
	}
	defer lock.release()

	cfg, err := loadConfig()
	if err != nil {
		return nil, err
	}
	if err := mutate(cfg); err != nil {
		return nil, err
	}
	if err := saveConfig(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// resolveProfile 取出本次要用的 profile，优先级：
// --profile 参数 > DAV_PROFILE 环境变量 > 配置里的 current。
//
// 环境变量这一层是为了多会话隔离：多个 agent 会话并发跑时，
// 谁执行 dav use 都会改全局 current，最后写入者生效；
// 给每个会话设一个 DAV_PROFILE 就能互不干扰。
func resolveProfile(c *Config, name string) (*Profile, error) {
	if name == "" {
		name = strings.TrimSpace(os.Getenv("DAV_PROFILE"))
	}
	if name == "" {
		name = c.Current
	}
	if len(c.Profiles) == 0 {
		return nil, newErr(CodeNoProfile, "本地没有任何已保存的账号",
			"先执行 dav login <webdav-url> --user <用户名> --password-stdin")
	}
	if name == "" {
		// 有账号但未激活（执行过 logout），这不等于没登录过，提示也不同
		names := make([]string, 0, len(c.Profiles))
		for k := range c.Profiles {
			names = append(names, k)
		}
		sort.Strings(names)
		return nil, newErr(CodeNoActive, "当前没有激活的账号（未连接任何服务器）",
			"用 dav use <名字> 激活已有账号（可选: "+strings.Join(names, ", ")+"）")
	}
	p, ok := c.Profiles[name]
	if !ok {
		return nil, newErr(CodeProfileMiss, "账号配置不存在: "+name,
			"执行 dav use 查看已有账号，或重新 dav login")
	}
	return p, nil
}

// configPathForDisplay 仅用于输出提示，不参与逻辑。
func configPathForDisplay() string {
	p, err := configPath()
	if err != nil {
		return "(未知)"
	}
	return p
}
