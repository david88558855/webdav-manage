package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

const version = "1.3.2"

const usageText = `dav %s —— 给 AI 使用的通用 WebDAV 客户端

全局选项（可放在任意位置）:
  --profile <名字>       指定账号（默认用当前账号）
  --allow-outside        允许操作工作根之外的路径
  --timeout <秒>         单次请求超时，默认 60
  -v, --verbose          打印请求日志到 stderr
  --version              显示版本

命令:
  login <url>            登录 WebDAV 并设为当前账号
  logout                 退出登录（只取消激活，凭证保留）
  remove <名字>...       删除账号及其凭证（不可恢复）
  list                   列出全部账号与当前激活的是哪个
  use [名字]             列出账号 / 切换当前账号
  whoami                 显示当前账号与工作根
  base [路径]            查看或修改工作根目录
  ls [路径]              列出目录内容（JSON）
  mkdir <路径>           创建目录（自动逐层创建）
  rmdir <路径>           删除目录（默认仅允许空目录）
  up <本地路径|-> [远端]  上传文件，- 表示从标准输入读取
  get <远端> [-o 路径|-] 下载文件，- 表示输出到标准输出
  rm <路径>...           删除文件
  install                安装技能（二进制 + SKILL.md 同目录）
  uninstall              卸载技能（默认保留账号配置）
  skill                  输出内置的 SKILL.md 内容

执行 dav help <命令> 查看单条命令的完整参数。
`

// ctx 承载一次命令执行所需的公共环境。
type ctx struct {
	cfg          *Config
	prof         *Profile
	client       *Client
	allowOutside bool
}

// parseCommon 提取全局选项并返回剩余参数。
func parseCommon(args []string) (profile string, allowOutside bool, timeout int, verbose bool, rest []string, err error) {
	rest = make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--profile":
			if i+1 >= len(args) {
				return "", false, 0, false, nil, usageErr("--profile 需要一个参数", "形如 --profile work")
			}
			profile = args[i+1]
			i++
		case strings.HasPrefix(a, "--profile="):
			profile = strings.TrimPrefix(a, "--profile=")
		case a == "--allow-outside":
			allowOutside = true
		case a == "--timeout":
			if i+1 >= len(args) {
				return "", false, 0, false, nil, usageErr("--timeout 需要一个秒数", "形如 --timeout 120")
			}
			n, perr := strconv.Atoi(args[i+1])
			if perr != nil || n <= 0 {
				return "", false, 0, false, nil, usageErr("--timeout 需要正整数秒数，收到: "+args[i+1], "形如 --timeout 120")
			}
			timeout = n
			i++
		case strings.HasPrefix(a, "--timeout="):
			n, perr := strconv.Atoi(strings.TrimPrefix(a, "--timeout="))
			if perr != nil || n <= 0 {
				return "", false, 0, false, nil, usageErr("--timeout 需要正整数秒数", "形如 --timeout 120")
			}
			timeout = n
		case a == "-v" || a == "--verbose":
			verbose = true
		default:
			rest = append(rest, a)
		}
	}
	return
}

// open 加载配置与账号并建好客户端。
func open(profile string, allowOutside bool, timeout int, verbose bool, needClient bool) (*ctx, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, err
	}
	c := &ctx{cfg: cfg, allowOutside: allowOutside}
	if !needClient {
		return c, nil
	}
	p, err := resolveProfile(cfg, profile)
	if err != nil {
		return nil, err
	}
	// 命令行 --timeout 覆盖配置
	if timeout > 0 {
		cp := *p
		cp.Timeout = timeout
		p = &cp
	}
	if err := ensureURLHasBase(p); err != nil {
		return nil, err
	}
	cl, err := newClient(p, verbose)
	if err != nil {
		return nil, err
	}
	if verbose {
		cl.verbose = true
	}
	c.prof = p
	c.client = cl
	return c, nil
}

// resolve 把用户输入路径转成远端绝对路径，并强制工作根边界。
func (c *ctx) resolve(input string) (string, error) {
	if input == "" {
		return c.client.root, nil
	}
	abs := joinRemote(c.client.root, input)
	if !c.allowOutside && !withinBase(c.client.root, abs) {
		return "", &AppError{
			Code:    CodePathOutside,
			Message: fmt.Sprintf("路径越出工作根：%s", input),
			Hint: fmt.Sprintf("当前工作根是 %s。若要访问根外路径，请加 --allow-outside，或用 dav base 调整工作根",
				c.client.root),
			Path: input,
		}
	}
	return abs, nil
}

// ---------- login ----------

type loginResult struct {
	Profile    string `json:"profile"`
	Server     string `json:"server"`
	Root       string `json:"root"`
	User       string `json:"user,omitempty"`
	Auth       string `json:"auth"`
	CanList    bool   `json:"verified"`
	EntryCount int    `json:"entry_count"`
	Replaced   bool   `json:"replaced,omitempty"` // 是否顶掉了另一个账号的配置
	Note       string `json:"note,omitempty"`
	Message    string `json:"message"`
}

func cmdLogin(args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var (
		user       = fs.String("user", "", "用户名")
		password   = fs.String("password", "", "密码（不推荐，会出现在进程列表）")
		passStdin  = fs.Bool("password-stdin", false, "从标准输入读取密码")
		token      = fs.String("token", "", "Bearer token")
		tokenStdin = fs.Bool("token-stdin", false, "从标准输入读取 token")
		name       = fs.String("name", "", "账号名，默认取服务器主机名")
		root       = fs.String("root", "", "工作根目录（相对服务器路径）")
		urlRoot    = fs.String("url-root", "", "从服务器地址中剥离的路径，作为工作根")
		stripSegs  = fs.Int("strip", 0, "从服务器地址路径中去掉最后 n 段，其余作为工作根")
		stripRaw   = fs.Lookup("strip") // 用于区分「没写 --strip」和「写了 --strip 0」
		insecure   = fs.Bool("insecure", false, "跳过 TLS 证书校验")
		timeout    = fs.Int("timeout", 60, "请求超时秒数")
	)
	rest, err := parseFlagSet(fs, args)
	if err != nil {
		return err
	}
	if len(rest) < 1 {
		return usageErr("缺少 WebDAV 地址",
			`dav login https://nas.example.com/dav/ --user alice --password-stdin`)
	}
	if *timeout <= 0 {
		return usageErr(fmt.Sprintf("--timeout 需要正整数秒数，收到: %d", *timeout),
			"形如 --timeout 120")
	}

	rawURL := rest[0]
	u, perr := url.Parse(rawURL)
	if perr != nil || u.Host == "" {
		return usageErr("地址不合法: "+rawURL, "应形如 https://nas.example.com/dav/")
	}

	prof := &Profile{
		URL:      rawURL,
		User:     *user,
		Insecure: *insecure,
		Timeout:  *timeout,
	}

	// 地址里带路径时（https://host/dav/team/docs），把它拆成「服务器」+「工作根」。
	// 否则 root 恒为 /，两个不同的子目录会变成两条一模一样的账号，列表里分不出来，
	// 而且 SKILL.md 里"工作根"的语义也对不上。
	// 用户显式给了 --root / --url-root / --strip 时以显式值为准，不做猜测。
	stripGiven := false
	if stripRaw != nil {
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "strip" {
				stripGiven = true
			}
		})
	}
	// --strip 0 是「不要把地址路径拆成工作根」的显式指令
	explicitRoot := *root != "" || *urlRoot != "" || stripGiven
	if !explicitRoot {
		base, workRoot := splitURLIntoBaseRoot(u.Path)
		if workRoot != "/" {
			prof.URL = u.Scheme + "://" + u.Host + base // base 已含结尾斜杠
			prof.Root = workRoot
			logf("已把地址拆成：服务器 %s，工作根 %s（要留作服务器路径请加 --strip 0）", prof.URL, prof.Root)
		}
	}

	if *root != "" {
		r, _ := normalizeRemote(*root)
		prof.Root = r
	}
	if *urlRoot != "" {
		r, _ := normalizeRemote(*urlRoot)
		prof.Root = r
	}
	if *stripSegs > 0 {
		// 同样只解一次：u.Path 已经是解码后的形式
		segs := strings.Split(strings.Trim(u.Path, "/"), "/")
		n := *stripSegs
		if n >= len(segs) {
			return usageErr(fmt.Sprintf("--strip %d 超过了地址路径的层数（共 %d 层）", n, len(segs)),
				"示例: https://host/dav/team/docs 用 --strip 2 得到工作根 /team/docs")
		}
		base := "/" + strings.Join(segs[:len(segs)-n], "/")
		rootPath := "/" + strings.Join(segs[len(segs)-n:], "/")
		prof.URL = u.Scheme + "://" + u.Host + base + "/"
		prof.Root = rootPath
		logf("已把地址拆成：服务器 %s，工作根 %s", prof.URL, prof.Root)
	}
	if prof.Root == "" {
		prof.Root = "/"
	}

	switch {
	case *token != "" || *tokenStdin:
		prof.Auth = "bearer"
		if *tokenStdin {
			b, err := readAllStdin()
			if err != nil {
				return err
			}
			prof.Token = strings.TrimSpace(b)
		} else {
			prof.Token = *token
		}
	case *passStdin:
		b, err := readAllStdin()
		if err != nil {
			return err
		}
		prof.Auth = "basic"
		prof.Token = strings.TrimRight(string(b), "\r\n") // 只去行尾换行，密码可能含空格
		if *user == "" {
			return usageErr("Basic 认证需要 --user", "dav login <url> --user <用户名> --password-stdin")
		}
	case *password != "":
		prof.Auth = "basic"
		prof.Token = *password
		logf("警告: 通过 --password 传密码会暴露在进程列表中，建议改用 --password-stdin")
	default:
		prof.Auth = "basic"
	}

	// 校验：真连一次，避免把错密码存进去
	cl, err := newClient(prof, false)
	if err != nil {
		return err
	}
	entries, lerr := cl.propfind(cl.root, "1")

	// 认证类失败不落盘：先判定，再决定要不要写配置。
	// 顺序很重要——若先写配置再报错，错误密码也会被存下来。
	var fatalErr *AppError
	var softMsg string
	if lerr != nil {
		ae := toApp(lerr)
		switch ae.Code {
		case CodeAuthFailed, CodeTLSCert, CodeNetwork, CodeTimeout, CodeNotFound:
			fatalErr = &AppError{
				Code:    ae.Code,
				Message: "登录失败：" + ae.Message,
				Hint:    ae.Hint + "。检查无误后可加 --verbose 查看请求细节",
			}
		default:
			softMsg = "凭证已保存，但列目录校验未通过：" + ae.Message
		}
	}
	if fatalErr != nil {
		return fatalErr
	}

	var (
		pname    string
		replaced *Profile
	)
	// 账号名分配 + 落盘必须在同一把锁里：否则两个并发 login 会各自
	// 读到同一份旧配置，后写的把前者刚加的账号抹掉。
	if _, err := updateConfig(func(c *Config) error {
		n, r, perr := pickProfileName(c, *name, u, prof)
		if perr != nil {
			return perr
		}
		pname, replaced = n, r
		prof.Name = n
		c.Profiles[n] = prof
		c.Current = n
		return nil
	}); err != nil {
		return err
	}
	// 只有「顶掉了另一个账号」才需要提示；同一账号重登属于正常刷新凭证。
	note := ""
	if replaced != nil && profileIdentity(replaced.URL, replaced.Root, replaced.User) !=
		profileIdentity(prof.URL, prof.Root, prof.User) {
		note = fmt.Sprintf("账号名 %s 原先属于 %s，已被本次登录覆盖；如需保留，请改用 --name 另起一个名字",
			pname, profileLabel(replaced))
	}

	res := loginResult{
		Profile:  pname,
		Server:   prof.URL,
		Root:     cl.root,
		User:     prof.User,
		Auth:     prof.Auth,
		Replaced: note != "",
		Note:     note,
	}
	if softMsg != "" {
		res.Message = softMsg
	} else {
		res.CanList = true
		res.EntryCount = len(entries)
		res.Message = "登录成功，后续命令可直接使用相对路径"
	}
	if !res.CanList {
		// 能返回带 XML 的 207 才能确认是 WebDAV 端点；否则大概率地址填错
		res.Message = "未确认该地址是有效 WebDAV 端点，凭证已保存。请执行 dav ls 验证；" +
			"若报 not_supported，说明该地址不是 WebDAV 服务（常见于把站点首页当成网盘地址）"
	}
	if note != "" {
		res.Message = note + "。" + res.Message
	}
	emit(res)
	return nil
}

func deriveName(u *url.URL, root string) string {
	base := u.Hostname()
	// 非默认端口要写进名字：nas:5000 和 nas 是两个不同的服务端，
	// 只用主机名会让它们撞在同一个账号名下。
	if p := u.Port(); p != "" && p != "80" && p != "443" {
		base += "_" + p
	}
	if root != "" && root != "/" {
		segs := strings.Split(strings.Trim(root, "/"), "/")
		base += "-" + segs[len(segs)-1]
	}
	base = strings.NewReplacer(":", "_", " ", "_", "\\", "_", "/", "_").Replace(base)
	return base
}

// profileIdentity 判断两条配置是不是「同一个账号」。
// 同一地址 + 同一用户 + 同一工作根 = 同一账号，重复 login 应当原地刷新凭证。
// 用户名是这里的关键：同一个网盘地址用不同账号登录，必然是两个不同的账号，
// 各有各的权限，绝不能互相覆盖。
func profileIdentity(urlStr, root, user string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(urlStr), "/")) +
		"|" + strings.TrimRight(root, "/") + "|" + user
}

// sanitizeNamePart 把用户名整理成适合放进账号名的形式。
func sanitizeNamePart(s string) string {
	s = strings.TrimSpace(s)
	s = strings.NewReplacer(" ", "_", "/", "_", "\\", "_", ":", "_", "\t", "_").Replace(s)
	if len([]rune(s)) > 32 {
		s = string([]rune(s)[:32])
	}
	return s
}

// pickProfileName 决定这次 login 存到哪个账号名下。返回值 replaced 是被顶掉的
// 旧账号（可能为 nil），用于在结果里如实告知调用方。
//
// 规则（顺序即优先级）：
//  1. 显式 --name 优先：用户点名要这个名字，就覆盖同名旧账号（会报告被覆盖的是谁）
//  2. 本机已有「同一地址 + 同一用户 + 同一工作根」的账号 → 复用它，等于刷新凭证
//  3. 否则新建：基名空着就用基名
//  4. 基名已被「别的账号」占着 → 追加用户名；仍冲突则再追加序号
func pickProfileName(cfg *Config, explicit string, u *url.URL, prof *Profile) (string, *Profile, error) {
	id := profileIdentity(prof.URL, prof.Root, prof.User)

	if explicit != "" {
		return explicit, cfg.Profiles[explicit], nil
	}

	// 先看本机是否已有「同一个账号」，哪怕它当初是用 --name 起的名字。
	// 否则重登会凭空多出一个同身份账号，两边凭证还可能不一致。
	if n := findSameIdentity(cfg, id); n != "" {
		return n, cfg.Profiles[n], nil
	}

	base := deriveName(u, prof.Root)
	stem := base
	if s := sanitizeNamePart(prof.User); s != "" {
		stem = base + "-" + s
	}

	for i := 1; i <= 99; i++ {
		cand := stem
		if i > 1 {
			cand = fmt.Sprintf("%s-%d", stem, i)
		}
		if _, taken := cfg.Profiles[cand]; !taken {
			return cand, nil, nil
		}
	}

	return "", nil, usageErr(
		fmt.Sprintf("无法为 %s（用户 %s）分配账号名：候选名 %s 及后续序号都已被占用", prof.URL, prof.User, stem),
		"用 --name <名字> 显式指定一个账号名")
}

// findSameIdentity 找出与本机已有配置同身份（同地址 + 同用户 + 同工作根）的账号名。
// 有多个时优先取当前账号，保证结果稳定。
func findSameIdentity(cfg *Config, id string) string {
	matches := make([]string, 0, 2)
	for n, p := range cfg.Profiles {
		if profileIdentity(p.URL, p.Root, p.User) == id {
			matches = append(matches, n)
		}
	}
	if len(matches) == 0 {
		return ""
	}
	sort.Strings(matches)
	for _, n := range matches {
		if n == cfg.Current {
			return n
		}
	}
	return matches[0]
}

// profileLabel 给人看的账号标识，形如 alice@nas.example.com。
func profileLabel(p *Profile) string {
	host := p.URL
	if u, err := url.Parse(p.URL); err == nil && u.Host != "" {
		host = u.Host
	}
	if p.User != "" {
		return p.User + "@" + host
	}
	return host
}

func readAllStdin() (string, error) {
	st, err := os.Stdin.Stat()
	if err != nil {
		return "", newErr(CodeUsage, "无法读取标准输入: "+err.Error(), "")
	}
	if st.Mode()&os.ModeCharDevice != 0 {
		return "", usageErr("期望从标准输入读取密码，但标准输入是终端",
			`用管道传入: echo '密码' | dav login <url> --user <用户名> --password-stdin`)
	}
	// 多读 1 字节来判断是否超长：静默截断会让密码/token 变成另一个值，
	// 之后的 auth_failed 完全看不出是这里截断导致的。
	b, err := io.ReadAll(io.LimitReader(os.Stdin, 8193))
	if err != nil {
		return "", newErr(CodeUsage, "读取标准输入失败: "+err.Error(), "")
	}
	if len(b) > 8192 {
		return "", usageErr("标准输入内容超过 8192 字节，不像密码或 token",
			"确认管道里传的是凭据本身，而不是整个文件；文件请用 dav up 上传")
	}
	return string(b), nil
}

// ---------- logout / use / whoami / base ----------

// cmdLogout 只「取消激活」：清空当前账号，凭证原样保留，随时可以 use 回来。
// 真正的删除是 cmdRemove，两者刻意分开。
//
// 本工具是「单激活账号」模型：同一时刻最多一个账号处于登录态。因此
// `logout`（退出当前）与 `logout --all`（退出所有）在效果上都归结为清空
// current，但语义分开——调用方可以明确表达意图，输出也会说清退了谁。
// 两者都绝不删除凭证。
func cmdLogout(args []string) error {
	fs := flag.NewFlagSet("logout", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	all := fs.Bool("all", false, "退出所有账号的登录状态（凭证保留）")
	// 剥离全局选项，避免 `dav --profile x logout` 被当成「退出指定账号」
	_, _, _, _, rest, perr := splitCommon(fs, args)
	if perr != nil {
		return perr
	}
	if len(rest) > 0 {
		return usageErr("logout 不接受账号名，它只取消激活状态",
			"退出全部请用 dav logout --all；要删除某个账号及其凭证，请用: dav remove "+rest[0])
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if len(cfg.Profiles) == 0 {
		return newErr(CodeNoProfile, "本地没有任何已保存的账号", "先执行 dav login <地址> --user <用户名> --password-stdin")
	}
	if cfg.Current == "" {
		emit(map[string]any{
			"deactivated": nil,
			"active":      nil,
			"accounts":    profileNames(cfg),
			"all":         *all,
			"message":     "当前本就没有任何账号处于登录状态，无需操作",
		})
		return nil
	}
	prev := cfg.Current
	if _, err := updateConfig(func(cc *Config) error {
		cc.Current = ""
		return nil
	}); err != nil {
		return err
	}
	res := map[string]any{
		"deactivated": prev,
		"active":      nil,
		"accounts":    profileNames(cfg),
		"all":         *all,
	}
	if *all {
		res["message"] = fmt.Sprintf("已退出全部 %d 个账号的登录状态，所有账号均变为未激活；账号资料与凭证完整保留，可用 dav use <名字> 重新登录",
			len(cfg.Profiles))
	} else {
		res["message"] = "已退出登录，凭证仍保留（未被删除）。重新启用请执行: dav use " + prev
	}
	emit(res)
	return nil
}

// cmdRemove 真正删除账号：连带凭据一起从本地配置里移除，不可恢复。
func cmdRemove(args []string) error {
	_, _, _, _, names, perr := parseCommon(args)
	if perr != nil {
		return perr
	}
	if len(names) == 0 {
		return usageErr("缺少要删除的账号名",
			"执行 dav use 查看全部账号，然后 dav remove <账号名>")
	}
	removed := make([]string, 0, len(names))
	cfg, err := updateConfig(func(c *Config) error {
		// 先在锁内整体校验，避免删了一半才报错
		for _, name := range names {
			if _, ok := c.Profiles[name]; !ok {
				return newErr(CodeProfileMiss, "账号不存在: "+name,
					"执行 dav use 查看全部账号")
			}
		}
		for _, name := range names {
			delete(c.Profiles, name)
			if c.Current == name {
				c.Current = ""
			}
			removed = append(removed, name)
		}
		return nil
	})
	if err != nil {
		return err
	}
	res := map[string]any{
		"removed":   removed,
		"active":    nil,
		"remaining": profileNames(cfg),
	}
	if cfg.Current != "" {
		res["active"] = cfg.Current
		res["message"] = "已删除并清除凭证；当前激活账号未受影响"
	} else {
		res["message"] = "已删除并清除凭证；当前无激活账号，请用 dav use <名字> 激活或 dav login 重新登录"
	}
	emit(res)
	return nil
}

func profileNames(cfg *Config) []string {
	names := make([]string, 0, len(cfg.Profiles))
	for k := range cfg.Profiles {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// accountRow 是账号列表里的一行。同一台服务器上很可能同时躺着同一个人的两个目录
// （同用户不同工作根），以及不同人的账号（不同用户），只给 name 的话 AI 和人都会
// 看糊涂，所以身份三要素必须全给：服务器地址、用户名、工作根。
type accountRow struct {
	Name   string `json:"name"`
	Server string `json:"server"`
	Root   string `json:"root"`
	User   string `json:"user,omitempty"`
	Auth   string `json:"auth"`
	Active bool   `json:"active"`
	// Label 是给人看的标识，形如 alice@nas:5000/dav ，比裸账号名好认
	Label   string `json:"label"`
	HasPass bool   `json:"credential_stored"`
}

// buildAccountRows 生成账号列表，顺序按名字排序以保证输出稳定。
// use / list / whoami 共用这一份实现，避免三处各写一遍导致字段不一致。
func buildAccountRows(cfg *Config) []accountRow {
	names := profileNames(cfg)
	rows := make([]accountRow, 0, len(names))
	// 同一「服务器 + 用户」出现多次时，说明是多工作根，标签里必须带路径区分
	sameOwner := map[string]int{}
	for _, n := range names {
		p := cfg.Profiles[n]
		sameOwner[profileIdentity(p.URL, "/", p.User)]++
	}
	for _, n := range names {
		p := cfg.Profiles[n]
		lbl := profileLabel(p)
		if r, _ := normalizeRemote(p.Root); r != "/" {
			if sameOwner[profileIdentity(p.URL, "/", p.User)] > 1 {
				lbl += r
			}
		}
		rows = append(rows, accountRow{
			Name: n, Server: p.URL, Root: p.Root, User: p.User,
			Auth: p.Auth, Active: n == cfg.Current,
			Label: lbl, HasPass: p.Token != "",
		})
	}
	return rows
}

// loginStatus 返回当前登录状态的账号名；没有任何账号登录时返回「无」。
// 这是给人看的明确字段（login_status），与给 AI 判断用的 active 字段分开：
// active 保持「账号名 / null」不变，避免破坏已有的 null 判断契约。
func loginStatus(cfg *Config) string {
	if cfg.Current == "" {
		return "无"
	}
	return cfg.Current
}

// activeSummary 描述当前激活账号，用于 message 字段。
func activeSummary(cfg *Config) (active any, msg string) {
	if cfg.Current == "" {
		return nil, "当前登录状态：无。用 dav use <名字> 登录其中一个"
	}
	msg = "当前登录状态：" + cfg.Current
	if p, ok := cfg.Profiles[cfg.Current]; ok {
		msg += "（" + profileLabel(p) + "，工作根 " + p.Root + "）"
	}
	return cfg.Current, msg
}

// cmdList 只做一件事：列出全部账号并标出当前激活的那个，不切换、不改动任何状态。
// 与 dav use（不带参数）输出一致，但语义更明确——AI 想「看一眼有哪些账号」时用它，
// 不必担心误切换。注意它列的是「本地已保存的账号」，不是远端目录（那是 dav ls）。
func cmdList(args []string) error {
	// 先剥离全局选项：`dav --profile x list` 这种写法很自然，
	// 不能因为多了个 --profile 就报「不接受参数」。
	_, _, _, _, rest, err := parseCommon(args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usageErr("list 不接受参数，它只列出本地已保存的账号",
			"要切换账号请用: dav use "+rest[0]+"；要列远端目录请用: dav ls")
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	// 一个账号都没有时，仍然返回 ok:true + 空列表：
	// 「列账号」这个动作本身成功了，只是没有内容，不该让调用方去处理错误码。
	rows := buildAccountRows(cfg)
	active, msg := activeSummary(cfg)
	if len(rows) == 0 {
		msg = "本地还没有任何已保存的账号，当前登录状态：无"
	}
	emit(map[string]any{
		"active":       active,
		"login_status": loginStatus(cfg), // 账号名或「无」，给人直接读
		"count":        len(rows),
		"accounts":     rows,
		"config_file":  configPathForDisplay(),
		"message":      msg,
		"hint":         "这里列的是本地保存的账号；要列远端目录请用 dav ls。每条按「服务器 + 用户 + 工作根」区分账号",
		"next_step": func() string {
			if len(rows) == 0 {
				return "用 dav login <地址> --user <用户名> --password-stdin 添加第一个账号"
			}
			return "用 dav use <名字> 切换账号"
		}(),
	})
	return nil
}

// cmdConfig 读配置。list 允许「零账号」，所以这里不因空配置报错。
func cmdConfig() (*Config, error) {
	return loadConfig()
}

func cmdUse(args []string) error {
	_, _, _, _, rest, perr := parseCommon(args)
	if perr != nil {
		return perr
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if len(cfg.Profiles) == 0 {
		return newErr(CodeNoProfile, "本地没有任何已保存的账号",
			"先执行 dav login <地址> --user <用户名> --password-stdin")
	}

	// 不带参数：列全部账号，标出当前激活的是哪个
	if len(rest) == 0 {
		rows := buildAccountRows(cfg)
		active, msg := activeSummary(cfg)
		emit(map[string]any{
			"active":       active,
			"login_status": loginStatus(cfg), // 账号名或「无」，与 list 保持一致
			"count":        len(rows),
			"accounts":     rows,
			"message":      msg,
			"hint":         "每条按「服务器 + 用户 + 工作根」区分账号。同一地址的不同用户是不同账号，凭证各自独立",
		})
		return nil
	}

	if len(rest) > 1 {
		return usageErr("一次只能切换到一个账号", "dav use <名字>")
	}
	name := rest[0]
	var p *Profile
	var prev string
	if _, err := updateConfig(func(c *Config) error {
		// 在锁内校验并取指针：否则另一个进程可能刚好 delete 掉它
		got, ok := c.Profiles[name]
		if !ok {
			return newErr(CodeProfileMiss, "账号不存在: "+name,
				"已保存的账号: "+strings.Join(profileNames(c), ", "))
		}
		p = got
		prev = c.Current
		c.Current = name
		return nil
	}); err != nil {
		return err
	}
	res := map[string]any{
		"active":      name,
		"previous":    nil,
		"server":      p.URL,
		"root":        p.Root,
		"user":        p.User,
		"auth":        p.Auth,
		"label":       profileLabel(p),
		"message":     "已切换到 " + name + "（" + profileLabel(p) + "，工作根 " + p.Root + "），后续所有命令都在该账号下执行",
		"global_hint": "该状态保存在本地配置中，对所有进程生效；多会话并行时请各自设置 DAV_PROFILE 以免互相覆盖",
	}
	if prev != "" && prev != name {
		res["previous"] = prev
		// 明确告诉调用方：切换即把旧账号从登录态退出（凭证保留），
		// 不会出现两个账号同时激活的状态。
		res["previous_deactivated"] = prev
		res["message"] = fmt.Sprintf("已从 %s 切换到 %s；%s 已自动退出登录状态（资料与凭证保留），后续所有命令只在 %s 下执行",
			prev, name, prev, name)
	}
	emit(res)
	return nil
}

// cmdWhoami 永不因「未激活」而失败——AI 需要靠它判断当前状态。
func cmdWhoami(args []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	accounts := profileNames(cfg)

	// 与其它命令保持一致：--profile > DAV_PROFILE > 配置里的 current。
	// 否则 `dav --profile x whoami` 会报出与实际执行不同的账号。
	flagProfile, _, _, _, _, perr := parseCommon(args)
	if perr != nil {
		return perr // 例如 --profile 后面缺值，不能静默忽略
	}
	activeName := strings.TrimSpace(flagProfile)
	source := "flag"
	if activeName == "" {
		activeName = strings.TrimSpace(os.Getenv("DAV_PROFILE"))
		source = "env"
	}
	if activeName == "" {
		activeName = cfg.Current
		source = "active"
	}

	if activeName == "" || len(cfg.Profiles) == 0 {
		msg := "当前未激活任何账号，也没有连接任何服务器"
		hint := "用 dav use <名字> 激活已有账号" + func() string {
			if len(accounts) > 0 {
				return "（可选: " + strings.Join(accounts, ", ") + "）"
			}
			return ""
		}() + "；或 dav login 添加新账号"
		emit(map[string]any{
			"active":          false,
			"profile":         nil,
			"accounts":        accounts,
			"account_details": accountDetails(cfg),
			"config_file":     configPathForDisplay(),
			"message":         msg,
			"next_step":       hint,
		})
		return nil
	}

	p, ok := cfg.Profiles[activeName]
	if !ok {
		return newErr(CodeProfileMiss, "配置指向的账号不存在: "+activeName,
			"执行 dav use 查看可用账号，或 dav logout 清除这个失效指向")
	}
	root, _ := normalizeRemote(p.Root)
	emit(map[string]any{
		"active":         true,
		"profile":        activeName,
		"label":          profileLabel(p),
		"profile_source": source,
		"server":         p.URL,
		"root":           root,
		"user":           p.User,
		"auth":           p.Auth,
		"insecure":       p.Insecure,
		"accounts":       accounts,
		"config_file":    configPathForDisplay(),
	})
	return nil
}

// accountDetails 给出「名字 → 身份」的紧凑映射，让 whoami 在未激活时也能看清有哪些账号。
func accountDetails(cfg *Config) map[string]string {
	m := make(map[string]string, len(cfg.Profiles))
	for n, p := range cfg.Profiles {
		m[n] = profileLabel(p) + " 工作根 " + p.Root
	}
	return m
}

func cmdBase(args []string) error {
	profile, allowOutside, timeout, verbose, rest, err := parseCommon(args)
	if err != nil {
		return err
	}
	// base 会改配置，多给的参数被静默忽略时后果是「工作根跑到别处去了」，
	// 必须在动手之前就拒绝；也要排在取账号之前，参数错误不该被 no_profile 盖掉。
	if len(rest) > 1 {
		return usageErr("base 只接受一个路径，多出: "+strings.Join(rest[1:], " "),
			`一次改一层；要一次进多层请写成 a/b，例如 dav base 2026/11`)
	}
	c, err := open(profile, allowOutside, timeout, verbose, true)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		emit(map[string]any{"profile": c.prof.Name, "root": c.client.root})
		return nil
	}
	// 相对路径（含 ..）按当前工作根解析；以 / 开头则视为服务器根下的绝对路径，
	// 这样 dav base / 能一步回到服务器根，不必数 .. 的层数。
	input := rest[0]
	var newRoot string
	if strings.HasPrefix(input, "/") {
		newRoot, _ = normalizeRemote(input)
	} else {
		newRoot = joinRemote(c.client.root, input)
	}
	curRoot, _ := normalizeRemote(c.client.root)
	if newRoot == "/" && curRoot == "/" && input != "/" {
		return usageErr("工作根已经是最上层: "+c.client.root, "无需再上移")
	}
	// base 是改变边界的命令，不受 allowOutside 限制（这正是它的用途）
	var updated *Profile
	if _, err := updateConfig(func(cc *Config) error {
		p := cc.Profiles[c.prof.Name]
		if p == nil {
			return newErr(CodeProfileMiss, "账号配置丢失: "+c.prof.Name, "重新 login")
		}
		p.Root = newRoot
		updated = p
		return nil
	}); err != nil {
		return err
	}
	emit(map[string]any{"profile": updated.Name, "root": newRoot,
		"message": "工作根已更新，建议执行 dav ls 确认内容"})
	return nil
}

// ---------- ls ----------

func cmdLs(args []string) error {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	depth := fs.Int("depth", 1, "1=当前层, 0=仅该路径自身")
	limit := fs.Int("limit", 0, "最多返回条目数，0 表示不限")
	recursive := fs.Bool("recursive", false, "递归列出所有层级（等价 depth=infinity）")
	profile, allowOutside, timeout, verbose, rest, err := splitCommon(fs, args)
	if err != nil {
		return err
	}
	// 参数校验要排在连接之前：参数本身写错时，不该先要求用户登录，
	// 也不该因为「没账号」把 usage_error 盖成 no_profile。
	if !*recursive && *depth != 0 && *depth != 1 {
		return usageErr(fmt.Sprintf("--depth 只支持 0 或 1，收到: %d", *depth),
			"要递归列出全部层级请用 --recursive")
	}
	if *limit < 0 {
		return usageErr(fmt.Sprintf("--limit 不能为负数，收到: %d", *limit),
			"不限制条数时请不要传 --limit")
	}
	// 多余的位置参数必须报错：`dav ls 2026 11` 只列 2026 的话，AI 会以为
	// 11 这个子目录不存在。路径带空格时少写引号是这类错误的常见来源。
	if len(rest) > 1 {
		return usageErr("ls 只接受一个路径，多出: "+strings.Join(rest[1:], " "),
			`一次列一个路径；路径本身含空格时要用引号，例如 dav ls "2026 报告"`)
	}
	c, err := open(profile, allowOutside, timeout, verbose, true)
	if err != nil {
		return err
	}
	target, err := c.resolve(firstOr(rest, ""))
	if err != nil {
		return err
	}
	d := "1"
	if *recursive {
		d = "infinity"
	} else {
		d = fmt.Sprintf("%d", *depth)
	}

	entries, deep, err := func() ([]Entry, bool, error) {
		if *recursive {
			return c.client.propfindDeep(target)
		}
		e, perr := c.client.propfind(target, d)
		return e, false, perr
	}()
	if err != nil {
		return err
	}

	note := ""
	// 目标是文件时，Depth:1/infinity 只会返回它自己、并在「剔除自身」时被丢掉，
	// 结果看似「空目录」。这里补一次查询，把文件自身的信息返回给 AI。
	// 注意必须排除目录：空目录同样是 0 条，若把目录自己也塞进来，
	// AI 会以为空目录里有一个同名子目录（曾经的真实缺陷）。
	if len(entries) == 0 && note == "" {
		if st, exist, _ := c.client.stat(target); exist && st != nil {
			if st.IsDir {
				note = "该目录为空"
			} else {
				entries = append(entries, *st)
				note = "该路径是文件，已返回它自身的信息；读取内容请用 dav get -o -"
			}
		}
	}
	// BFS 兜底有硬上限，达到上限时结果是不完整的。必须明说，
	// 否则 AI 会以为「列全了」，据此做判断就会漏掉后面的文件。
	if *recursive && len(entries) >= maxDeepEntries {
		note = fmt.Sprintf("已到递归列举上限 %d 条，结果不完整；请对子目录分批列举", maxDeepEntries)
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	truncated := false
	total := len(entries)
	if *limit > 0 && len(entries) > *limit {
		entries = entries[:*limit]
		truncated = true
	}
	// 输出用相对工作根的路径，AI 读起来更短
	for i := range entries {
		entries[i].Path = displayPath(c.client.root, entries[i].Path)
	}
	res := map[string]any{
		"root":      serverPath(c.client.root),
		"path":      displayPath(c.client.root, target),
		"count":     len(entries),
		"truncated": truncated,
		"entries":   entries,
	}
	// 被 --limit 截断时给出总数：否则 AI 只知道「至少 n 条」，
	// 无法判断是漏了几条还是漏了几万条。
	if truncated {
		res["total"] = total
	}
	if note != "" {
		res["note"] = note
	}
	if deep {
		res["recursive_mode"] = "bfs"
		res["note_deep"] = "服务端不支持一次递归列举，已逐层遍历；大目录会较慢"
	}
	emit(res)
	return nil
}

// serverPath 展示用：把 "/" 显示为 "/"
func serverPath(p string) string { return p }

// ---------- mkdir ----------

func cmdMkdir(args []string) error {
	profile, allowOutside, timeout, verbose, rest, err := parseCommon(args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return usageErr("缺少目录路径", "dav mkdir 2026/报告")
	}
	c, err := open(profile, allowOutside, timeout, verbose, true)
	if err != nil {
		return err
	}
	results := []map[string]any{}
	for _, r := range rest {
		target, err := c.resolve(r)
		if err != nil {
			return err
		}
		if target == c.client.root {
			return usageErr("目录已存在（就是工作根）: "+r, "直接执行 dav ls 查看内容")
		}
		created, err := c.client.mkdirAll(target)
		if err != nil {
			return err
		}
		paths := make([]string, 0, len(created))
		for _, p := range created {
			paths = append(paths, displayPath(c.client.root, p))
		}
		results = append(results, map[string]any{
			"path":    displayPath(c.client.root, target),
			"created": len(created) > 0,
			"layers":  paths,
		})
	}
	emit(map[string]any{"results": results})
	return nil
}

// ---------- rmdir ----------

func cmdRmdir(args []string) error {
	fs := flag.NewFlagSet("rmdir", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	recursive := fs.Bool("recursive", false, "递归删除目录及其全部内容（不可恢复）")
	dryRun := fs.Bool("dry-run", false, "只检查不删除")
	profile, allowOutside, timeout, verbose, rest, err := splitCommon(fs, args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return usageErr("缺少目录路径", "dav rmdir 2026/旧报告  # 非空目录需加 --recursive")
	}
	c, err := open(profile, allowOutside, timeout, verbose, true)
	if err != nil {
		return err
	}

	// 两阶段：先逐个确认「存在、确实是目录、空目录保护」，全部通过才开始删。
	type item struct {
		input    string
		target   string
		children int
	}
	items := make([]item, 0, len(rest))
	seenDir := map[string]bool{}
	for _, r := range rest {
		target, err := c.resolve(r)
		if err != nil {
			return err
		}
		if seenDir[target] {
			continue // 重复目标只删一次
		}
		seenDir[target] = true
		if target == c.client.root {
			return &AppError{Code: CodeForbidden, Message: "拒绝对工作根执行删除",
				Hint: "工作根是 " + c.client.root + "。若确需清理，请先 dav base .. 退到上一级"}
		}
		// --allow-outside 下 "/" 是可达的，但删除服务器根等于清空整个网盘，
		// 这种「明显不是本意」的操作一律拒绝。
		if target == "/" {
			return &AppError{Code: CodeForbidden, Message: "拒绝删除服务器根目录",
				Hint: "请给出具体的子目录名；要清理某个目录请先 dav base 进入它的上级"}
		}
		// 先确认类型：只删目录。若目标其实是文件，DELETE 一样会成功，
		// 但那属于 rm 的语义，混着用会让 AI 误删文件。
		st, exist, serr := c.client.stat(target)
		if serr != nil {
			return serr
		}
		if !exist {
			return &AppError{Code: CodeNotFound, Message: "目录不存在: " + r,
				Hint: "先执行 dav ls 查看该目录下有哪些子目录", Path: r}
		}
		if !st.IsDir {
			return &AppError{Code: CodeNotSupported, Message: "该路径是文件，不是目录",
				Hint: "删除文件请用 dav rm", Path: r}
		}
		children, cerr := c.client.countChildren(target)
		if cerr != nil {
			return cerr
		}
		if children > 0 && !*recursive {
			return &AppError{
				Code:    CodeDirNotEmpty,
				Message: fmt.Sprintf("目录非空（含 %d 项），未执行删除", children),
				Hint:    "确认要连同内容一起删除时加 --recursive；不确定内容就先 dav ls",
				Path:    r,
			}
		}
		items = append(items, item{input: r, target: target, children: children})
	}

	if *dryRun {
		results := make([]map[string]any, 0, len(items))
		for _, it := range items {
			results = append(results, map[string]any{
				"path": displayPath(c.client.root, it.target), "children": it.children,
				"deleted": false, "would_delete": true,
			})
		}
		emit(map[string]any{"results": results, "dry_run": true})
		return nil
	}

	results := make([]map[string]any, 0, len(items))
	deleted := make([]string, 0, len(items))
	for _, it := range items {
		if err := c.client.delete(it.target, *recursive); err != nil {
			ae := toApp(err)
			ae.Message = "删除目录 " + it.input + " 失败: " + ae.Message
			ae.Details = map[string]any{"deleted": deleted, "failed": it.input}
			if len(deleted) == 0 {
				ae.Details = map[string]any{"failed": it.input}
			}
			return ae
		}
		deleted = append(deleted, it.input)
		results = append(results, map[string]any{
			"path": displayPath(c.client.root, it.target), "children": it.children, "deleted": true,
		})
	}
	emit(map[string]any{"results": results, "dry_run": false, "deleted": deleted})
	return nil
}

func cmdRm(args []string) error {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dryRun := fs.Bool("dry-run", false, "只检查不删除")
	profile, allowOutside, timeout, verbose, rest, err := splitCommon(fs, args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return usageErr("缺少文件路径", "dav rm 2026/a.md 2026/b.md")
	}
	c, err := open(profile, allowOutside, timeout, verbose, true)
	if err != nil {
		return err
	}

	// 第一阶段：先校验全部目标，再动手。
	// 否则「rm a b c」在 b 是目录时会先删掉 a 才报错，AI 无法判断到底删了什么。
	type item struct{ input, target string }
	items := make([]item, 0, len(rest))
	seen := map[string]bool{}
	for _, r := range rest {
		target, err := c.resolve(r)
		if err != nil {
			return err
		}
		// 同一路径写了两遍（或两种写法指到同一文件）时只删一次，
		// 否则第二次必然报 not_found，整批中途失败。
		if seen[target] {
			continue
		}
		seen[target] = true
		if target == c.client.root {
			return &AppError{Code: CodeForbidden, Message: "拒绝对工作根执行删除", Hint: "目标不能是目录"}
		}
		entries, perr := c.client.propfind(target, "0")
		if perr != nil {
			if toApp(perr).Code == CodeNotFound {
				return &AppError{Code: CodeNotFound, Message: "文件不存在: " + r,
					Hint: "先执行 dav ls 查看该目录下有哪些文件", Path: r}
			}
			return perr
		}
		if len(entries) == 0 {
			return &AppError{Code: CodeNotFound, Message: "文件不存在: " + r,
				Hint: "先执行 dav ls 查看该目录下有哪些文件", Path: r}
		}
		if entries[0].IsDir {
			return &AppError{Code: CodeNotSupported, Message: "该路径是目录，不能用 rm 删除",
				Hint: "删除目录请用 dav rmdir（非空目录需加 --recursive）", Path: r}
		}
		items = append(items, item{input: r, target: target})
	}

	res := map[string]any{"dry_run": *dryRun, "count": len(items)}
	if *dryRun {
		would := make([]map[string]string, 0, len(items))
		for _, it := range items {
			would = append(would, map[string]string{"path": it.input, "action": "would_delete"})
		}
		res["dry_run"] = true
		res["would_delete"] = would
		emit(res)
		return nil
	}

	// 第二阶段：逐个删除。中途失败时把「已删掉哪些」一并返回，
	// 否则 AI 会以为整批都没生效而重复执行。
	deleted := make([]string, 0, len(items))
	for _, it := range items {
		if err := c.client.delete(it.target, false); err != nil {
			ae := toApp(err)
			ae.Message = "删除 " + it.input + " 失败: " + ae.Message
			ae.Details = map[string]any{"deleted": deleted, "failed": it.input}
			if len(deleted) == 0 {
				ae.Details = map[string]any{"failed": it.input}
			}
			return ae
		}
		deleted = append(deleted, it.input)
	}
	res["deleted"] = deleted
	res["count"] = len(deleted)
	emit(res)
	return nil
}

// ---------- up ----------

func cmdUp(args []string) error {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	force := fs.Bool("force", false, "覆盖远端已存在的文件")
	noParents := fs.Bool("no-mkdir", false, "不自动创建远程父目录")
	dryRun := fs.Bool("dry-run", false, "只检查不上传")
	profile, allowOutside, timeout, verbose, rest, err := splitCommon(fs, args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return usageErr("缺少本地文件路径", "dav up ./report.md 2026/report.md  或   cat x | dav up - 2026/x.md")
	}
	local := rest[0]
	remoteArg := ""
	if len(rest) > 1 {
		remoteArg = rest[1]
	}
	// 多余的位置参数必须报错：否则「dav up a.txt b.txt c.txt」只会传第一个，
	// 调用方以为两个都传了，是最容易造成数据缺失的静默行为。
	if len(rest) > 2 {
		return usageErr("up 只接受「本地路径 + 远端路径」两个位置参数，多出: "+
			strings.Join(rest[2:], " "),
			"一次传一个文件；多个文件请分别执行")
	}
	// 路径形状的校验也要排在取账号之前：参数写错了就不该先要求登录。
	// 标准输入没有文件名可推断，远端若只给到目录，拼出来会是 dir/dir，
	// 看起来成功却传到了别处。
	if local == "-" {
		if remoteArg == "" {
			return usageErr("从标准输入上传时必须指定远端路径", "cat x | dav up - 2026/x.md")
		}
		if strings.HasSuffix(remoteArg, "/") || remoteArg == "." {
			return usageErr("从标准输入上传时，远端路径要写到文件名为止: "+remoteArg,
				"例如 cat x | dav up - 2026/x.md（不能只给目录）")
		}
	}

	c, err := open(profile, allowOutside, timeout, verbose, true)
	if err != nil {
		return err
	}

	var (
		src    io.Reader
		size   int64
		name   string
		reopen func() (io.ReadCloser, error)
	)
	if local == "-" {
		src = os.Stdin
		size = -1
		name = path.Base(remoteArg)
	} else {
		st, err := os.Stat(local)
		if err != nil {
			if os.IsNotExist(err) {
				return &AppError{Code: CodeLocalMissing, Message: "本地文件不存在: " + local,
					Hint: "确认路径；Windows 下注意反斜杠需转义或加引号"}
			}
			return newErr(CodeInternal, "读取本地文件失败: "+err.Error(), "")
		}
		if st.IsDir() {
			return &AppError{Code: CodeNotSupported, Message: "暂不支持上传整个目录",
				Hint: "请逐个文件上传，或先打包为压缩文件后上传"}
		}
		// 设备文件、管道、套接字没有确定的长度，按文件大小上传会传成空文件
		// 或者卡死。命令输出请走标准输入。
		if !st.Mode().IsRegular() {
			return &AppError{Code: CodeNotSupported, Message: "只能上传普通文件: " + local,
				Hint: "该路径是设备/管道/套接字；要上传命令输出请用管道: cmd | dav up - 远端路径"}
		}
		f, err := os.Open(local)
		if err != nil {
			return newErr(CodeInternal, "打开本地文件失败: "+err.Error(), "")
		}
		defer f.Close()
		src = f
		size = st.Size()
		name = filepath.Base(local)
		// 让重试/重定向能重新打开文件，否则断线后无法重放请求体
		reopen = func() (io.ReadCloser, error) { return os.Open(local) }
	}

	target := remoteArg
	if target == "" {
		target = name
	}
	// 远端路径以 / 结尾视为「目录」，自动拼上文件名
	if strings.HasSuffix(target, "/") || target == "." {
		target = strings.TrimSuffix(target, "/") + "/" + name
	}
	remote, err := c.resolve(target)
	if err != nil {
		return err
	}
	if remote == c.client.root {
		return usageErr("远端路径指向了工作根本身", "请给出目标文件名")
	}

	// 存在性检查要放在建目录之前：否则「目标是已存在的文件」这种必然失败
	// 的情况，也会先在服务端留下刚创建的空目录（失败命令不该有副作用）。
	if !*force {
		_, exist, serr := c.client.stat(remote)
		if serr != nil {
			// 查不到状态就别硬覆盖：网络抖动时静默覆盖是数据丢失的常见来源
			return serr
		}
		if exist {
			return &AppError{Code: CodeLocalExists, Message: "远端已存在同名文件: " + displayPath(c.client.root, remote),
				Hint: "确认要覆盖请加 --force；若想先看内容可先 dav get", Path: displayPath(c.client.root, remote)}
		}
	}

	parent := path.Dir(remote)
	createdLayers := []string{}
	if !*noParents && parent != "/" {
		if *dryRun {
			// 演练模式不能真的建目录，只报告「将会创建哪些层」
			for _, p := range c.client.missingLayers(parent) {
				createdLayers = append(createdLayers, displayPath(c.client.root, p))
			}
		} else {
			created, err := c.client.mkdirAll(parent)
			if err != nil {
				return err
			}
			for _, p := range created {
				createdLayers = append(createdLayers, displayPath(c.client.root, p))
			}
		}
	}

	if *dryRun {
		out := map[string]any{"dry_run": true, "remote": displayPath(c.client.root, remote),
			"created_dirs": createdLayers}
		if size >= 0 {
			out["size"] = size
		} else {
			out["size"] = nil // 标准输入，长度未知
		}
		emit(out)
		return nil
	}

	if err := c.client.putStream(remote, src, size, reopen); err != nil {
		return err
	}
	out := map[string]any{
		"remote":       displayPath(c.client.root, remote),
		"size":         size,
		"created_dirs": createdLayers,
		"message":      "上传完成",
	}
	// 上传后回读元信息：既确认真的落盘，也把服务端记录的准确大小返回给 AI。
	// 顺带核对大小——反向代理/网盘客户端的单文件上限有时会「静默截断」，
	// 只报「上传完成」而不比对，等于把数据丢失当成成功。
	if st, exist, serr := c.client.stat(remote); serr == nil && exist {
		// 只在服务端明确给出了大小时才比对：不返回 getcontentlength 的
		// 服务端会让 Size 恒为 0，拿它比对就会误报「被截断」。
		if size >= 0 && st.sizeKnown && st.Size != size {
			out["size_expected"] = size
			out["size_mismatch"] = true
			out["note"] = fmt.Sprintf("服务端记录 %d 字节，与本地 %d 字节不一致，可能被网关截断。"+
				"请用 dav get 下载校验，或加 --force 重传", st.Size, size)
			out["message"] = "已上传，但大小校验不一致"
		}
		out["size"] = st.Size
	}

	emit(out)
	return nil
}

// ---------- get ----------

func cmdGet(args []string) error {
	fs := flag.NewFlagSet("get", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	output := fs.String("o", "", "保存到本地路径，- 表示输出到标准输出")
	force := fs.Bool("force", false, "覆盖已存在的本地文件")
	profile, allowOutside, timeout, verbose, rest, err := splitCommon(fs, args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return usageErr("缺少远端文件路径", "dav get 2026/report.md -o ./report.md")
	}
	if len(rest) > 1 {
		return usageErr("get 只接受一个远端路径，多出: "+strings.Join(rest[1:], " "),
			`一次下一个文件；路径含空格时用引号，例如 dav get "2026/周报.md" -o ./周报.md`)
	}
	c, err := open(profile, allowOutside, timeout, verbose, true)
	if err != nil {
		return err
	}
	remote, err := c.resolve(rest[0])
	if err != nil {
		return err
	}

	toStdout := *output == "-"
	if toStdout && resLooksLikeDir(rest[0]) {
		// 只是提醒，继续执行：有些服务端会说目录也能 GET 出内容
		logf("提示: 目标看起来是目录，若要列目录请用 dav ls")
	}

	var dst *os.File
	var dstPath, tmpPath string
	if !toStdout {
		dstPath = *output
		if dstPath == "" {
			dstPath = path.Base(remote)
			if dstPath == "/" || dstPath == "." || dstPath == "" {
				return usageErr("无法从路径推断文件名", "请用 -o 指定本地文件名")
			}
		}
		if st, err := os.Stat(dstPath); err == nil {
			if st.IsDir() {
				return usageErr("-o 指向的是目录: "+dstPath, "请给出文件路径，例如 -o "+filepath.Join(dstPath, path.Base(remote)))
			}
			if !*force {
				return &AppError{Code: CodeLocalExists, Message: "本地文件已存在: " + dstPath,
					Hint: "换个 -o 路径，或加 --force 覆盖", Path: dstPath}
			}
		}
		// 先写临时文件，成功后再改名：既不会留下半个文件，
		// 也能在覆盖已有文件时保证「下载失败 → 原文件完好」。
		if dstDir := filepath.Dir(dstPath); dstDir != "" {
			if _, derr := os.Stat(dstDir); derr != nil {
				return usageErr("-o 指向的目录不存在: "+dstDir,
					"请先创建该目录，或改用一个已存在的目录")
			}
		}
		tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".dav-download-*")
		if err != nil {
			return newErr(CodeInternal, "创建本地文件失败: "+err.Error(), "检查目标目录是否存在、是否有写权限")
		}
		tmpPath = tmp.Name()
		dst = tmp
		// 注册为「待清理」：正常结束后注销，被 Ctrl-C 打断时由信号处理器删掉，
		// 否则用户目录里会堆一串 .dav-download-xxx 垃圾文件。
		trackTemp(tmpPath)
		defer untrackTemp(tmpPath)
	}

	w := io.Writer(dst)
	var cw *countingWriter
	if toStdout {
		// 用计数包装器判断「是否真的有字节流到了 stdout」：
		// 401/404 这类错误发生在写任何内容之前，此时 stdout 仍是干净的，
		// 错误 JSON 可以正常输出到 stdout，AI 解析起来比 stderr 纯文本方便。
		cw = &countingWriter{w: os.Stdout}
		w = cw
	}
	res, err := c.client.get(remote, w)
	if err != nil {
		if dst != nil {
			dst.Close()
			os.Remove(tmpPath)
		}
		if toStdout && cw.n > 0 {
			// 部分文件内容已经进了 stdout，不能再往里写 JSON
			stdoutTainted = true
		}
		return err
	}
	if toStdout {
		// 内容已按原样写到 stdout，不再追加 JSON，保证管道可用
		return nil
	}
	if err := dst.Close(); err != nil {
		os.Remove(tmpPath)
		return newErr(CodeInternal, "写入本地文件失败: "+err.Error(), "")
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(tmpPath, 0o644)
	}
	if err := replaceFile(tmpPath, dstPath); err != nil {
		os.Remove(tmpPath)
		return err
	}

	emit(map[string]any{
		"remote":       displayPath(c.client.root, remote),
		"local":        dstPath,
		"size":         res.Size,
		"content_type": res.ContentType,
		"message":      "下载完成",
	})
	return nil
}

// countingWriter 记录已成功写出的字节数，用于判断 stdout 是否已被污染。
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// resLooksLikeDir 仅用于给出更友好的提示，不做拦截。
func resLooksLikeDir(p string) bool {
	return strings.HasSuffix(p, "/") || p == "." || p == ".."
}

// ---------- 辅助 ----------

type parsedArgs struct {
	flags  []string
	pos    []string
	opaque bool // 遇到 -- 之后全部视为位置参数
}

// splitMixed 把「混写」的参数拆成 flag 与位置参数。
// 支持 -x=1 / -x 1 / 位置参数与 flag 任意交错；-- 之后一律当位置参数。
func splitMixed(args []string, spec map[string]bool) parsedArgs {
	var out parsedArgs
	for i := 0; i < len(args); i++ {
		a := args[i]
		if out.opaque {
			out.pos = append(out.pos, a)
			continue
		}
		if a == "--" {
			out.opaque = true
			continue
		}
		key := a
		if j := strings.Index(a, "="); j >= 0 {
			key = a[:j]
		}
		// flag 包把 --name 与 -name 视为同一个 flag，这里也要等价看待
		key = "-" + strings.TrimLeft(key, "-")
		switch {
		case spec[key] == true: // 该 flag 需要取值
			out.flags = append(out.flags, a)
			if !strings.Contains(a, "=") && i+1 < len(args) {
				out.flags = append(out.flags, args[i+1])
				i++
			}
		case strings.HasPrefix(a, "-") && a != "-":
			out.flags = append(out.flags, a)
		default:
			out.pos = append(out.pos, a)
		}
	}
	return out
}

func normalizeOpt(name string) string { return "-" + strings.TrimLeft(name, "-") }

// helpRequest 表示用户只是想看帮助（-h / --help），不是参数写错。
// flag 包把 -h 当 flag.ErrHelp 返回；若按 usage_error 处理，"想查用法"
// 就变成了退出码 2 的失败，AI 还会以为命令本身有问题。
type helpRequest struct{ cmd string }

func (h *helpRequest) Error() string { return "help requested: " + h.cmd }

// asHelp 把 flag 包的 ErrHelp 转成 helpRequest，其余错误原样交给调用方。
func asHelp(err error, cmd string) error {
	if errors.Is(err, flag.ErrHelp) {
		return &helpRequest{cmd: cmd}
	}
	return nil
}

// parseFlagSet 兼容 flag 包的解析：把 flag 与位置参数混写也认。
func parseFlagSet(fs *flag.FlagSet, args []string) ([]string, error) {
	spec := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		// 布尔 flag 不需要跟值，其余需要
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			return
		}
		spec["-"+f.Name] = true
	})
	p := splitMixed(args, spec)
	if err := fs.Parse(p.flags); err != nil {
		if hr := asHelp(err, fs.Name()); hr != nil {
			return nil, hr
		}
		return nil, usageErr(err.Error(), "执行 dav help "+fs.Name()+" 查看可用参数")
	}
	return p.pos, nil
}

// splitCommon 先剥离全局选项，再把剩余参数交给子命令 flag 解析。
//
// `--` 之后的参数一律是位置参数，不参与任何选项解析：这样名字恰好是
// --timeout / --profile 的文件或远端路径才能被正常操作。做法是先定位 `--`，
// 只对前段做选项解析，后段原样接到位置参数末尾。
func splitCommon(fs *flag.FlagSet, args []string) (string, bool, int, bool, []string, error) {
	head := args
	var tail []string
	for i, a := range args {
		if a == "--" {
			head = args[:i]
			tail = args[i+1:]
			break
		}
	}
	profile, allowOutside, timeout, verbose, rest, err := parseCommon(head)
	if err != nil {
		return "", false, 0, false, nil, err
	}
	spec := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			return
		}
		spec["-"+f.Name] = true
	})
	p := splitMixed(rest, spec)
	if err := fs.Parse(p.flags); err != nil {
		if hr := asHelp(err, fs.Name()); hr != nil {
			return "", false, 0, false, nil, hr
		}
		return "", false, 0, false, nil, usageErr(err.Error(), "执行 dav help "+fs.Name()+" 查看可用参数")
	}
	return profile, allowOutside, timeout, verbose, append(p.pos, tail...), nil
}

func firstOr(s []string, d string) string {
	if len(s) > 0 {
		return s[0]
	}
	return d
}

// webdavBaseSuffixes 是各家 WebDAV 服务的端点特征后缀。
// 路径正好停在这些后缀上时，它就是服务器根，后面没有工作根可拆。
var webdavBaseSuffixes = []string{
	"webdav", "dav", "remote.php/dav/files", "remote.php/webdav",
}

// webdavBasePrefixes 是「端点前缀 + 用户名」形式的地址特征（Nextcloud 常见）：
// /remote.php/dav/files/<用户名> 整体就是该用户的服务器根，用户名不是工作根。
var webdavBasePrefixes = []string{
	"remote.php/dav/files/",
	"remote.php/webdav/",
}

// splitURLIntoBaseRoot 把 URL 路径拆成「服务器基础路径 + 工作根」。
// 例如 /dav/team/docs → base=/dav/team, root=/docs；/dav/ → base=/dav/, root=/
//
// 拆分依据：路径的最后一段是工作根，除非整条路径本身就是 WebDAV 端点
// （如 /dav、/remote.php/dav/files/alice 这种）。宁可少拆也不要乱拆——
// 拆错会把请求打到别的目录，比不拆更糟。
//
// 入参必须是**已解码**的路径（url.URL.Path）。这里绝不能再解一次百分号编码：
// 目录名里字面存在 "%20" 时（别的客户端双重编码留下的），解两次会把
// "a%20b" 变成 "a b"，登录随即 404，而且报错信息完全看不出原因。
func splitURLIntoBaseRoot(p string) (base, root string) {
	clean := strings.Trim(p, "/")
	if clean == "" {
		return "/", "/"
	}
	for _, seg := range webdavBaseSuffixes {
		if clean == seg || strings.HasSuffix(clean, "/"+seg) {
			return "/" + clean + "/", "/"
		}
	}
	for _, pre := range webdavBasePrefixes {
		if strings.HasPrefix(clean, pre) {
			// 前缀后只剩一段用户名 → 整体是端点；还有更多层才拆工作根
			rest := strings.TrimPrefix(clean, pre)
			segs := strings.Split(rest, "/")
			if len(segs) >= 2 {
				keep := pre + strings.Join(segs[:len(segs)-1], "/")
				return "/" + keep + "/", "/" + segs[len(segs)-1]
			}
			return "/" + clean + "/", "/"
		}
	}
	segs := strings.Split(clean, "/")
	if len(segs) < 2 {
		// 只有一段（如 /dav），当作服务器根，避免把端点本身当成工作根
		return "/" + clean + "/", "/"
	}
	return "/" + strings.Join(segs[:len(segs)-1], "/") + "/", "/" + segs[len(segs)-1]
}

// ensureURLHasBase 兼容旧配置：若 URL 里带着工作根（如 https://h/dav/team/docs），
// 自动拆成「服务器 https://h/dav/team/ + 工作根 /docs」，避免路径被重复拼接。
//
// 只在该 profile 还没有明确工作根（空或 /）时才拆。否则会把用户显式设置的
// --root 覆盖掉：例如 url=/dav/nested + root=/nested 本意是 /dav/nested/nested，
// 若无条件拆分就变成 /dav/ + /nested，静默指向了另一个目录。
func ensureURLHasBase(p *Profile) error {
	if r, _ := normalizeRemote(p.Root); r != "/" {
		return nil // 已有明确工作根，尊重它
	}
	u, err := url.Parse(strings.TrimSpace(p.URL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil // 交给 newClient 报错
	}
	base, root := splitURLIntoBaseRoot(u.Path)
	if root == "/" {
		return nil // 已经是服务器根
	}
	p.URL = u.Scheme + "://" + u.Host + base
	p.Root = root
	return nil
}

func toApp(err error) *AppError {
	if a, ok := err.(*AppError); ok {
		return a
	}
	return &AppError{Code: CodeInternal, Message: err.Error()}
}
