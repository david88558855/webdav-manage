package main

import (
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
)

// 安装目标：技能目录内同时存放 SKILL.md 与本可执行文件。
// 这样技能是自包含的——拷走整个目录就能用，不会出现「SKILL.md 说的方法
// 本机二进制不支持」这种版本错配。

const skillDirEnv = "DAV_SKILL_DIR"

// entryEnv 指定命令入口（符号链接）放在哪个 PATH 目录，设成 "-" 表示不建。
const entryEnv = "DAV_BIN_DIR"

// binName 返回当前平台的二进制文件名。
func binName() string {
	if runtime.GOOS == "windows" {
		return "dav.exe"
	}
	return "dav"
}

// skillDirCandidates 汇总机器上已知的技能目录约定，只用于「没有指定目录时
// 给出建议」，不作为隐式默认值。
//
// 刻意不内置任何一家 agent 的固定路径做默认：各家技能目录不同且随版本变化，
// 猜错会让 AI 找不到程序。这里只列出探测到的候选，由调用方显式选择。
func skillDirCandidates() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	var out []string
	add := func(p string) {
		for _, x := range out {
			if sameCleanPath(x, p) {
				return
			}
		}
		out = append(out, p)
	}
	// 环境变量里直接给了技能根目录的（常见于宿主注入）
	for _, k := range []string{"AGENT_SKILLS_DIR", "SKILLS_DIR", "CLAUDE_SKILLS_DIR"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			if abs, e := expandUserPath(v); e == nil {
				add(filepath.Join(abs, "webdav"))
			}
		}
	}
	// 通用约定：~/.<任意>skills*/<技能名>，以及 ~/.config/<任意>/skills/<技能名>
	if m, _ := filepath.Glob(filepath.Join(home, ".*", "skills*")); len(m) > 0 {
		sortStrings(m)
		for _, d := range m {
			if st, e := os.Stat(d); e == nil && st.IsDir() {
				add(filepath.Join(d, "webdav"))
			}
		}
	}
	if m, _ := filepath.Glob(filepath.Join(home, ".config", "*", "skills")); len(m) > 0 {
		sortStrings(m)
		for _, d := range m {
			if st, e := os.Stat(d); e == nil && st.IsDir() {
				add(filepath.Join(d, "webdav"))
			}
		}
	}
	// 兜底：一个中性的独立位置，任何 agent 都能用
	add(filepath.Join(home, ".dav"))
	return out
}

// sortStrings 是 sort.Strings 的本地包装，避免为一行调用引入额外依赖顺序。
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// noSkillDirErr 在没指定技能目录时报错，并把探测到的候选位置一并给出。
func noSkillDirErr() error {
	e := usageErr("未指定技能安装目录",
		"用 --skill-dir <目录> 指向你的 agent 软件的技能目录，或设置环境变量 "+skillDirEnv)
	e.Details = map[string]any{
		"candidates": skillDirCandidates(),
		"examples": []string{
			"dav install --skill-dir <你的agent目录>/skills/webdav",
			"dav install --skill-dir ~/.dav   # 中立的独立位置，任何 agent 都可用",
			"DAV_SKILL_DIR=<你的agent目录>/skills/webdav dav install",
		},
	}
	return e
}

// expandUserPath 展开 ~ 前缀，并转成绝对路径。
func expandUserPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", newErr(CodeInternal, "无法确定用户主目录", "请设置 HOME（Windows 为 USERPROFILE）环境变量")
		}
		if len(p) == 1 {
			p = home
		} else {
			p = filepath.Join(home, p[2:])
		}
	}
	if !filepath.IsAbs(p) {
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", newErr(CodeUsage, "无法解析为绝对路径: "+p, err.Error())
		}
		p = abs
	}
	return filepath.Clean(p), nil
}

// resolveSkillDir 按 参数 > 环境变量 的顺序确定技能目录；
// 两者都没有就报错并给出候选，绝不静默挑一个目录装下去。
func resolveSkillDir(flagVal string) (string, error) {
	if strings.TrimSpace(flagVal) != "" {
		return expandUserPath(flagVal)
	}
	if env := strings.TrimSpace(os.Getenv(skillDirEnv)); env != "" {
		return expandUserPath(env)
	}
	return "", noSkillDirErr()
}

// checkSkillDir 拦住明显写错的路径，避免把技能装到根目录/主目录后
// 卸载时误删无关文件。
func checkSkillDir(dir string, force bool) error {
	if force {
		return nil
	}
	clean := filepath.Clean(dir)
	if clean == string(filepath.Separator) || clean == "." {
		return usageErr("拒绝把技能安装到根目录: "+clean, "请用 --skill-dir 指定一个专用子目录，例如 ~/.dav 或 <你的agent>/skills/webdav")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if sameCleanPath(clean, home) {
			return usageErr("拒绝把技能安装到用户主目录: "+clean, "请指定子目录，例如 ~/.dav 或 <你的agent>/skills/webdav")
		}
	}
	if runtime.GOOS == "windows" {
		for _, sys := range []string{os.Getenv("SystemRoot"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")} {
			if sys == "" {
				continue
			}
			if sameCleanPath(clean, sys) || strings.HasPrefix(strings.ToLower(clean), strings.ToLower(filepath.Clean(sys))+`\`) {
				return usageErr("拒绝把技能安装到系统目录: "+clean, "请指定用户目录下的子目录")
			}
		}
	}
	return nil
}

func sameCleanPath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// detectVersion 运行目标位置的旧二进制取版本号，用于展示「从哪个版本升级」
// 以及安装后自检。取不到就返回空串，不影响安装。
//
// 这里会执行磁盘上的文件，所以先做两道检查再跑：
//   - 必须是普通文件且带可执行位（Unix），避免被目录/管道之类糊弄；
//   - 必须属于当前用户（Unix），避免在共享目录里执行别人放的二进制。
//
// 自检场景下目标文件就是我们刚写进去的那个，两项都自然满足。
func detectVersion(path string) string {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	if runtime.GOOS != "windows" {
		if st.Mode().Perm()&0o111 == 0 {
			return ""
		}
		if !ownedByCurrentUser(st) {
			return ""
		}
	}
	cmd := exec.Command(path, "--version")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Version string `json:"version"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &env); err != nil || !env.OK {
		return ""
	}
	return env.Data.Version
}

// copyFileAtomic 先写同目录临时文件再改名，避免中途失败留下半个可执行文件。
func copyFileAtomic(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return newErr(CodeInternal, "读取源文件失败: "+err.Error(), "")
	}
	defer in.Close()

	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".dav-install-*")
	if err != nil {
		return newErr(CodeInternal, "创建临时文件失败: "+err.Error(), "确认目录可写: "+dir)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	if _, err := io.Copy(tmp, in); err != nil {
		cleanup()
		return newErr(CodeInternal, "写入二进制失败: "+err.Error(), "磁盘空间是否足够？")
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return newErr(CodeInternal, "写入二进制失败: "+err.Error(), "")
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return newErr(CodeInternal, "写入二进制失败: "+err.Error(), "")
	}
	if err := os.Chmod(tmpName, perm); err != nil && runtime.GOOS != "windows" {
		os.Remove(tmpName)
		return newErr(CodeInternal, "设置可执行权限失败: "+err.Error(), "确认该目录未挂载为 noexec")
	}
	if err := replaceFile(tmpName, dst); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// replaceFile 用临时文件替换目标文件。
// Windows 上目标正被运行时 rename 会失败，这里先把它改名备份再改名新文件，
// 失败则回滚备份——绝不能「先删目标再改名」，否则两步之间出错会永久丢文件
// （config.json 一丢就是全部账号凭证）。
func replaceFile(tmp, dst string) error {
	if err := os.Rename(tmp, dst); err == nil {
		return nil
	} else if runtime.GOOS == "windows" {
		// 目标本来就不存在：没有需要保护的原文件，直接再试一次改名
		if _, serr := os.Stat(dst); serr != nil && os.IsNotExist(serr) {
			if err2 := os.Rename(tmp, dst); err2 == nil {
				return nil
			}
		}
		// 先把旧目标挪到备份名：rename 是原子的，不会留下「目标已删」的窗口
		backup := dst + ".dav-backup"
		os.Remove(backup) // 清掉上次的残留备份
		if berr := os.Rename(dst, backup); berr == nil {
			if err2 := os.Rename(tmp, dst); err2 == nil {
				os.Remove(backup) // 新文件已就位，备份可删
				return nil
			}
			// 新文件改名失败：把备份恢复回去，保证目标不丢
			_ = os.Rename(backup, dst)
		}
		return newErr(CodeInternal, "替换文件失败: "+err.Error(),
			"目标文件可能正被占用（Windows 上常见于正在运行的 dav），请关闭后重试；也可先执行 dav uninstall 再安装")
	} else {
		return newErr(CodeInternal, "替换文件失败: "+err.Error(), "")
	}
}

// writeFileAtomic 同样用「临时文件 + 改名」写文本文件。
func writeFileAtomic(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".dav-skill-*")
	if err != nil {
		return newErr(CodeInternal, "创建临时文件失败: "+err.Error(), "确认目录可写: "+dir)
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return newErr(CodeInternal, "写入文件失败: "+err.Error(), "")
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return newErr(CodeInternal, "写入文件失败: "+err.Error(), "")
	}
	if err := os.Chmod(name, perm); err != nil && runtime.GOOS != "windows" {
		os.Remove(name)
		return newErr(CodeInternal, "设置文件权限失败: "+err.Error(), "")
	}
	if err := replaceFile(name, dst); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// ---------- 命令 ----------

type installResult struct {
	Version     string   `json:"version"`
	SkillDir    string   `json:"skill_dir"`
	Binary      string   `json:"binary"`
	SkillFile   string   `json:"skill_file"`
	Shim        string   `json:"command_shim,omitempty"`
	SkillEntry  string   `json:"skill_entry,omitempty"`
	InPath      bool     `json:"in_path"`
	PathUpdated bool     `json:"path_updated"`
	Verified    bool     `json:"verified"`
	UpgradeFrom string   `json:"upgrade_from,omitempty"`
	Actions     []string `json:"actions"`
	Warnings    []string `json:"warnings,omitempty"`
	NextSteps   []string `json:"next_steps,omitempty"`
	DryRun      bool     `json:"dry_run,omitempty"`
}

func cmdInstall(args []string) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	skillDir := fs.String("skill-dir", "", "技能目录（必填，或设 "+skillDirEnv+"）")
	noPath := fs.Bool("no-path", false, "不在用户级 bin 目录另建命令入口")
	binDir := fs.String("bin-dir", "", "把命令入口放到指定目录（默认取 PATH 中第一个用户级 bin）")
	addPath := fs.Bool("add-path", false, "Windows：把技能目录写入用户 PATH（默认不改）")
	dryRun := fs.Bool("dry-run", false, "只显示将执行的动作，不落盘")
	force := fs.Bool("force", false, "跳过目录安全检查（仅用于自定义位置）")
	rest, err := parseFlagSet(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usageErr("install 不接受位置参数: "+strings.Join(rest, " "),
			"用法: dav install --skill-dir <目录> [--no-path] [--add-path] [--bin-dir 目录] [--dry-run]")
	}

	dir, err := resolveSkillDir(*skillDir)
	if err != nil {
		return err
	}
	dir = filepath.Clean(dir)
	if err := checkSkillDir(dir, *force); err != nil {
		return err
	}

	self, err := os.Executable()
	if err != nil {
		return newErr(CodeInternal, "无法定位当前可执行文件: "+err.Error(), "")
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}

	binPath := filepath.Join(dir, binName())
	skillPath := filepath.Join(dir, "SKILL.md")

	res := installResult{
		Version:   version,
		SkillDir:  dir,
		Binary:    binPath,
		SkillFile: skillPath,
		DryRun:    *dryRun,
		Actions:   []string{},
	}
	prev := detectVersion(binPath)
	if prev != "" && prev != version {
		res.UpgradeFrom = prev
	}

	sameFile := false
	if dstInfo, err := os.Stat(binPath); err == nil {
		if srcInfo, err := os.Stat(self); err == nil {
			sameFile = os.SameFile(srcInfo, dstInfo)
		}
	}

	pathsExisted := map[string]bool{}
	for _, p := range []string{dir, binPath, skillPath} {
		_, statErr := os.Stat(p)
		pathsExisted[p] = statErr == nil
	}

	if *dryRun {
		if pathsExisted[dir] {
			res.Actions = append(res.Actions, fmt.Sprintf("目录已存在 %s", dir))
		} else {
			res.Actions = append(res.Actions, fmt.Sprintf("创建目录 %s", dir))
		}
		if sameFile {
			res.Actions = append(res.Actions, fmt.Sprintf("二进制已就位，跳过复制: %s", binPath))
		} else {
			res.Actions = append(res.Actions, fmt.Sprintf("复制二进制 %s -> %s", self, binPath))
		}
		res.Actions = append(res.Actions, fmt.Sprintf("写入技能说明 %s", skillPath))
		if p, perr := skillEntryPath(dir, binPath); perr == nil && p != "" {
			res.SkillEntry = p
			res.Actions = append(res.Actions, fmt.Sprintf("在技能目录内建立入口 %s", p))
		}
		if extraDir := resolveEntryDir(*binDir, *noPath); extraDir != "" {
			res.Actions = append(res.Actions, fmt.Sprintf("在 %s 建命令入口链接 -> %s（若尚未存在）", extraDir, binPath))
		}
		if runtime.GOOS == "windows" && *addPath {
			res.Actions = append(res.Actions, fmt.Sprintf("把 %s 加入用户 PATH（若尚未存在）", dir))
		}
		res.InPath = pathHasDir(dir)
		emit(res)
		return nil
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return newErr(CodeInternal, "创建技能目录失败: "+err.Error(),
			"确认父目录存在且有写权限: "+filepath.Dir(dir))
	}
	if !pathsExisted[dir] {
		res.Actions = append(res.Actions, "已创建目录 "+dir)
	}

	// 1) 二进制
	switch {
	case sameFile:
		res.Actions = append(res.Actions, "二进制已是目标位置上的当前文件，跳过复制")
	default:
		if err := copyFileAtomic(self, binPath, 0o755); err != nil {
			return err
		}
		if prev != "" && prev != version {
			res.Actions = append(res.Actions, fmt.Sprintf("已升级二进制 %s -> %s", prev, version))
		} else if pathsExisted[binPath] {
			res.Actions = append(res.Actions, "已覆盖二进制 "+binPath)
		} else {
			res.Actions = append(res.Actions, "已安装二进制 "+binPath)
		}
	}

	// 2) SKILL.md —— 永远以二进制内嵌的版本为准，保证「文档与实现同版本」
	//    覆盖前如果发现是别的 agent/别的版本装的，如实提示，但不阻断
	if old, rerr := os.ReadFile(skillPath); rerr == nil {
		if string(old) != skillMD {
			res.Actions = append(res.Actions, "已覆盖原有的 SKILL.md（内容与本版本不同）")
		}
	}
	if err := writeFileAtomic(skillPath, []byte(skillMD), 0o644); err != nil {
		return err
	}
	res.Actions = append(res.Actions, "已写入技能说明 "+skillPath)

	// 2.5) 技能目录内的调用路口
	//      AI 只保证知道自己读的那份 SKILL.md 在哪，所以这里必须有一个
	//      「目录内的 dav」可指——无论它是指向主二进制的软链，还是副平台
	//      的转发器。这样「用本技能目录里的这份」不依赖 PATH 顺序。
	if p, perr := ensureSkillEntry(dir, binPath); perr != nil {
		res.Warnings = append(res.Warnings, "创建技能目录内容入口失败: "+perr.Error()+
			"；AI 可能调用到 PATH 里其他版本的 dav")
	} else if p != "" {
		res.SkillEntry = p
		res.Actions = append(res.Actions, "已就绪技能目录内入口 "+p)
	}

	// 3) 可选命令入口：只在用户级 bin 里放一个链接，不动系统 PATH
	//    - Windows 没有符号链接可依赖，改成可选地写用户 PATH（--add-path）
	if runtime.GOOS == "windows" {
		if *addPath {
			changed, perr := addUserPath(dir)
			if perr != nil {
				res.Warnings = append(res.Warnings, "加入 PATH 失败: "+perr.Error()+
					"；可用完整路径调用 "+binPath)
			} else if changed {
				res.PathUpdated = true
				res.Actions = append(res.Actions, "已把 "+dir+" 加入用户 PATH（新终端生效）")
			} else {
				res.Actions = append(res.Actions, "用户 PATH 中已包含 "+dir)
			}
		}
	} else if extraDir := resolveEntryDir(*binDir, *noPath); extraDir != "" {
		shim, status, serr := ensureCommandShim(extraDir, binPath)
		res.Shim = shim
		if serr != nil {
			res.Warnings = append(res.Warnings, "创建命令入口失败: "+serr.Error()+
				"；可直接用完整路径调用 "+binPath)
		} else {
			switch status {
			case "created":
				res.Actions = append(res.Actions, "已创建命令入口 "+shim)
			case "updated":
				res.Actions = append(res.Actions, "已更新命令入口 "+shim)
			case "replaced":
				res.Actions = append(res.Actions, "已用命令入口替换同名旧文件 "+shim+"（原文件备份为 .bak）")
			case "same":
				res.Actions = append(res.Actions, "命令入口已存在且指向本二进制 "+shim)
			}
		}
	} else if *addPath {
		// 非 Windows 上 --add-path 没有意义，别让调用方以为 PATH 已经被改过
		res.Warnings = append(res.Warnings,
			"--add-path 仅 Windows 需要；本平台通过命令入口链接生效，已忽略该参数")
	}
	res.InPath = pathHasDir(dir) || (res.Shim != "" && pathHasDir(filepath.Dir(res.Shim)))

	// 4) 自检：跑一次目标二进制，确认它真的能启动
	if sameFile {
		res.Verified = true
	} else if got := detectVersion(binPath); got == version {
		res.Verified = true
	} else if got == "" {
		res.Warnings = append(res.Warnings, "安装后的二进制未能执行自检（可能被安全软件拦截），请手动运行: "+binPath+" --version")
	} else {
		res.Warnings = append(res.Warnings, "安装后的二进制版本为 "+got+"，与当前 "+version+" 不一致")
	}

	if !res.InPath {
		switch {
		case res.PathUpdated:
			res.Warnings = append(res.Warnings,
				"已把 "+dir+" 加入用户 PATH，但当前会话尚未生效。"+
					"新开终端后可直接用 dav；当前会话请用完整路径 "+binPath)
			res.NextSteps = append(res.NextSteps, "新开一个终端后 dav 命令即可全局使用")
		case res.Shim != "":
			res.Warnings = append(res.Warnings,
				"命令入口 "+res.Shim+" 已就绪，但它所在的目录不在当前 PATH 中。"+
					"把 export PATH=\""+filepath.Dir(res.Shim)+":$PATH\" 加入 shell 配置，或使用完整路径 "+binPath)
			res.NextSteps = append(res.NextSteps, "让 dav 命令全局可用: export PATH=\""+filepath.Dir(res.Shim)+":$PATH\"")
		default:
			res.Warnings = append(res.Warnings, "技能目录不在 PATH 中，AI 调用可能需要写完整路径: "+binPath)
		}
	}

	// 命令可直接调用就用短名，否则给带引号的完整路径，避免 AI 照抄一条跑不通的命令
	call := binName()
	if !res.InPath {
		call = quoteForShell(binPath)
	}
	// 注意要用 append：上面 PATH 相关的分支已经往 NextSteps 里放过了建议，
	// 直接赋值会把「让它全局可用」这条最关键的动作冲掉（曾经的真实缺陷）。
	res.NextSteps = append(res.NextSteps,
		"登录网盘: echo '<密码>' | "+call+" login <webdav-地址> --user <用户名> --password-stdin",
		"验证: "+call+" whoami && "+call+" ls",
	)
	emit(res)
	return nil
}

// resolveEntryDir 决定是否额外建命令入口：
//
//	--bin-dir 指定 > DAV_BIN_DIR 环境变量 > PATH 中第一个用户级 bin；
//	--no-path 或环境变量为 "-" 时返回空串（不建）。
func resolveEntryDir(flagVal string, noPath bool) string {
	if noPath {
		return ""
	}
	if strings.TrimSpace(flagVal) != "" {
		if p, err := expandUserPath(flagVal); err == nil {
			return p
		}
		return ""
	}
	if v := strings.TrimSpace(os.Getenv(entryEnv)); v != "" {
		if v == "-" {
			return ""
		}
		if p, err := expandUserPath(v); err == nil {
			return p
		}
		return ""
	}
	return commandBinDir()
}

// quoteForShell 仅在路径含空白时加引号，用于输出示例命令。
func quoteForShell(p string) string {
	if strings.ContainsAny(p, " \t") {
		return `"` + p + `"`
	}
	return p
}

func cmdUninstall(args []string) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	skillDir := fs.String("skill-dir", "", "技能目录（必填，或设 "+skillDirEnv+"）")
	binDir := fs.String("bin-dir", "", "命令入口所在目录（默认清理 PATH 中第一个用户级 bin）")
	dryRun := fs.Bool("dry-run", false, "只显示将删除的内容")
	purge := fs.Bool("purge", false, "同时删除账号配置与凭证")
	force := fs.Bool("force", false, "目录看起来不像 dav 技能时仍强制删除")
	rest, err := parseFlagSet(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usageErr("uninstall 不接受位置参数: "+strings.Join(rest, " "),
			"用法: dav uninstall [--skill-dir 目录] [--purge] [--dry-run]")
	}
	dir, err := resolveSkillDir(*skillDir)
	if err != nil {
		return err
	}
	dir = filepath.Clean(dir)
	if err := checkSkillDir(dir, *force); err != nil {
		return err
	}

	binPath := filepath.Join(dir, binName())
	skillPath := filepath.Join(dir, "SKILL.md")

	binExists := fileExists(binPath)
	skillExists := fileExists(skillPath)
	if !binExists && !skillExists && !*force {
		emit(map[string]any{
			"skill_dir": dir,
			"removed":   []string{},
			"message":   "该目录下没有找到 dav 技能文件，未做任何修改",
			"hint":      "若装在别处，请用 --skill-dir 指定；确实要清理该目录请加 --force",
		})
		return nil
	}

	removed := []string{}
	kept := []string{}
	if binExists {
		removed = append(removed, binPath)
	}
	if skillExists {
		removed = append(removed, skillPath)
	}

	shimRemoved := ""
	if runtime.GOOS != "windows" {
		// 两个位置都要查：默认的用户级 bin，以及显式指定的 bin 目录
		for _, d := range uniqDirs(resolveEntryDir(*binDir, false), commandBinDir()) {
			if shim, ok := shimPointingTo(d, binPath); ok {
				shimRemoved = shim
				break
			}
		}
	}
	pathRemoved := false

	if *dryRun {
		res := map[string]any{
			"skill_dir": dir,
			"dry_run":   true,
			"would_remove": append(append([]string{}, removed...),
				func() []string {
					var extra []string
					if shimRemoved != "" {
						extra = append(extra, shimRemoved)
					}
					if *purge {
						// 按 --skill-dir 目标定位，不能用当前二进制目录
						extra = append(extra, configFilesIn(dir)...)
					}
					return extra
				}()...),
			"keep_config": !*purge,
		}
		emit(res)
		return nil
	}
	var firstErr error
	for _, p := range []string{binPath, skillPath} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			if firstErr == nil {
				firstErr = newErr(CodeInternal, "删除失败: "+p+" ("+err.Error()+")",
					"确认文件未被占用（Windows 上请先结束 dav 进程）")
			}
			// 删除失败的保留在 kept 里，如实汇报
			for i, r := range removed {
				if r == p {
					removed = append(removed[:i], removed[i+1:]...)
					break
				}
			}
			kept = append(kept, p)
		}
	}

	if shimRemoved != "" {
		if err := os.Remove(shimRemoved); err != nil {
			if !os.IsNotExist(err) {
				kept = append(kept, shimRemoved)
			}
		} else {
			removed = append(removed, shimRemoved)
		}
	}

	if runtime.GOOS == "windows" {
		if changed, perr := removeUserPath(dir); perr != nil {
			kept = append(kept, "PATH 条目: "+dir)
		} else if changed {
			pathRemoved = true
		}
	}

	// 目录空了才删，避免连用户放在里面的别的东西一起删掉
	dirRemoved := false
	// 目录空了才删，避免连用户放在里面的别的东西一起删掉。
	// 但若 dir 本身是符号链接，绝不删它——那是用户自己建的映射（如 ln -s /opt/dav ~/.dav），
	// 安装时写的是链接指向的目录，删链接等于毁掉用户的配置。
	if st, lerr := os.Lstat(dir); lerr == nil && st.Mode()&os.ModeSymlink != 0 {
		// 保留链接
	} else if ents, err := os.ReadDir(dir); err == nil && len(ents) == 0 {
		if err := os.Remove(dir); err == nil {
			dirRemoved = true
		}
	}

	res := map[string]any{
		"skill_dir":    dir,
		"removed":      removed,
		"dir_removed":  dirRemoved,
		"path_updated": pathRemoved,
		"config_kept":  !*purge,
		"message":      "已卸载技能（账号配置与凭证保留，重新安装后可直接使用）",
	}
	if len(kept) > 0 {
		res["kept"] = kept
		res["message"] = "部分文件未能删除，见 kept 字段"
	}

	if *purge {
		// 配置与技能同目录，只删本工具拥有的 config.json 与 .lock。
		// 早期版本删的是独立系统配置目录，可以整目录 RemoveAll；现在技能目录里
		// 还有 SKILL.md、二进制和用户可能放的其它文件，整目录删除会造成误伤。
		purged := false
		var purgeErr error
		for _, f := range configFilesIn(dir) {
			if err := os.Remove(f); err != nil && !os.IsNotExist(err) && purgeErr == nil {
				purgeErr = err
			} else if err == nil {
				purged = true
			}
		}
		res["config_removed"] = purged && purgeErr == nil
		if purgeErr != nil {
			res["config_error"] = purgeErr.Error()
		}
	}

	// 有文件删不掉时只能发一份 JSON：先前这里是「先 emit 成功信封、再返回
	// 错误」，于是 stdout 上出现两个 JSON 对象，jq / json.Unmarshal 直接
	// 解析失败（"invalid character after top-level value"）。
	// 改为失败时只发错误信封，把已删除/保留的明细放进 details。
	if firstErr != nil {
		ae := toApp(firstErr)
		ae.Details = res
		return ae
	}
	emit(res)
	return nil
}

// ---------- 辅助：PATH 与命令入口 ----------

func shimExists(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode()&os.ModeSymlink != 0
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// commandBinDir 返回可选的用户级命令入口目录（仅 Unix）。
// 这里不再硬编码 .local/bin：优先用 PATH 里已存在的用户级目录，否则退回
// ~/.local/bin。写入前会由调用方确认是否被允许。
func commandBinDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	if p := firstUserBinInPath(home); p != "" {
		return p
	}
	return filepath.Join(home, ".local", "bin")
}

// firstUserBinInPath 从 PATH 里挑一个「用户级、已存在」的 bin 目录。
// 选已存在的目录，避免为了一个链接去凭空创建系统级路径。
func firstUserBinInPath(home string) string {
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		c := filepath.Clean(p)
		homeClean := filepath.Clean(home)
		// 必须在 home 之下，且不是 home 本身。Windows 路径不区分大小写，
		// 这里统一按平台规则比较，避免 C:\Users\A 与 c:\users\a 被当成两个地方。
		under := strings.HasPrefix(c, homeClean+string(filepath.Separator))
		if runtime.GOOS == "windows" {
			under = strings.HasPrefix(strings.ToLower(c), strings.ToLower(homeClean)+string(filepath.Separator))
		}
		if !under {
			continue
		}
		if strings.HasSuffix(c, string(filepath.Separator)+".local"+string(filepath.Separator)+"bin") {
			return c
		}
		if st, err := os.Stat(c); err == nil && st.IsDir() && filepath.Base(c) == "bin" {
			return c
		}
	}
	return ""
}

// psLiteral 把字符串转成 PowerShell 单引号字面量，内部单引号翻倍。
func psLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// runPowerShell 执行一段 PowerShell 脚本并返回输出。
// 用 -EncodedCommand（UTF-16LE + base64）传脚本，彻底绕开引号与转义差异，
// 也不受当前代码页影响（否则中文路径会被截断）。
func runPowerShell(script string) (string, error) {
	if runtime.GOOS != "windows" {
		return "", fmt.Errorf("仅 Windows 可用")
	}
	units := utf16.Encode([]rune(script))
	buf := make([]byte, len(units)*2)
	for i, u := range units {
		buf[i*2] = byte(u)
		buf[i*2+1] = byte(u >> 8)
	}
	for _, shell := range []string{"powershell", "pwsh"} {
		cmd := exec.Command(shell, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
			"-EncodedCommand", base64.StdEncoding.EncodeToString(buf))
		out, err := cmd.CombinedOutput()
		if err == nil {
			return strings.TrimSpace(string(out)), nil
		}
		if !errorsIsNotFound(err) {
			return "", fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
	}
	return "", fmt.Errorf("找不到 powershell，可手动把目录加入用户 PATH")
}

func errorsIsNotFound(err error) bool {
	if e, ok := err.(*exec.Error); ok {
		return strings.Contains(e.Error(), "executable file not found")
	}
	return false
}

// addUserPath 把目录写入「用户级」PATH（不需要管理员权限）。
//
// 关键：不能用 [Environment]::SetEnvironmentVariable。它是按「已展开」的值读、
// 再按「字符串」写回，会把用户 PATH 里的 %USERPROFILE%\bin 之类永久变成
// C:\Users\x\bin，还会把 REG_EXPAND_SZ 降级成 REG_SZ——改一次 PATH 就毁掉
// 用户所有变量引用。这里直接操作注册表，并用 DoNotExpandEnvironmentNames
// 读取、按原 ValueKind 写回，保证其它条目一字不动。
func addUserPath(dir string) (bool, error) {
	script := `
$ErrorActionPreference = 'Stop'
$dir = ` + psLiteral(dir) + `
$key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
if ($null -eq $key) { 'error:no-key'; exit 0 }
try {
  $cur  = $key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
  $kind = 'String'
  try { $kind = $key.GetValueKind('Path') } catch { $kind = 'String' }
  if ($null -eq $cur) { $cur = '' }
  $norm = { param($p) $p.TrimEnd('\') }
  $found = $false
  foreach ($p in $cur.Split(';')) {
    if ($p -ne '' -and (& $norm $p) -ieq (& $norm $dir)) { $found = $true }
  }
  if ($found) { 'exists' } else {
    $new = if ($cur.Trim() -eq '') { $dir } else { $cur.TrimEnd(';') + ';' + $dir }
    if ($new.Length -gt 1900) { 'error:too-long' } else {
      $key.SetValue('Path', $new, [Microsoft.Win32.RegistryValueKind]::$kind)
      'added'
    }
  }
} finally { $key.Close() }`
	out, err := runPowerShell(script)
	if err != nil {
		return false, err
	}
	switch {
	case strings.Contains(out, "error:too-long"):
		return false, fmt.Errorf("用户 PATH 已接近 Windows 上限（1900 字符），未做修改")
	case strings.Contains(out, "error:no-key"):
		return false, fmt.Errorf("无法打开注册表项 HKCU\\Environment")
	}
	return strings.Contains(out, "added"), nil
}

// removeUserPath 从用户级 PATH 中移除目录，同样按原 ValueKind 写回。
func removeUserPath(dir string) (bool, error) {
	script := `
$ErrorActionPreference = 'Stop'
$dir = ` + psLiteral(dir) + `
$key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
if ($null -eq $key) { 'absent'; exit 0 }
try {
  $cur = $key.GetValue('Path', $null, 'DoNotExpandEnvironmentNames')
  if ($null -eq $cur) { 'absent'; exit 0 }
  $kind = 'String'
  try { $kind = $key.GetValueKind('Path') } catch { $kind = 'String' }
  $norm = { param($p) $p.TrimEnd('\') }
  $keep = @()
  $removed = $false
  foreach ($p in $cur.Split(';')) {
    if ($p -eq '') { continue }
    if ((& $norm $p) -ieq (& $norm $dir)) { $removed = $true } else { $keep += $p }
  }
  if ($removed) {
    $key.SetValue('Path', ($keep -join ';'), [Microsoft.Win32.RegistryValueKind]::$kind)
    'removed'
  } else { 'absent' }
} finally { $key.Close() }`
	out, err := runPowerShell(script)
	if err != nil {
		return false, err
	}
	return strings.Contains(out, "removed"), nil
}

// pathHasDir 判断目录是否已在 PATH 中。
func pathHasDir(dir string) bool {
	if dir == "" {
		return false
	}
	want := filepath.Clean(dir)
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if p == "" {
			continue
		}
		if sameCleanPath(filepath.Clean(p), want) {
			return true
		}
	}
	return false
}

// ensureCommandShim 在 linkDir 建立指向技能目录内二进制的符号链接。
// 只做链接、不复制，保证「一处二进制、多处可调用」，升级不会产生两个版本。
func ensureCommandShim(linkDir, target string) (shim string, status string, err error) {
	dir := linkDir
	if dir == "" {
		return "", "", newErr(CodeInternal, "未指定命令入口目录", "")
	}
	shim = filepath.Join(dir, binName())
	if sameCleanPath(shim, target) {
		return shim, "same", nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", newErr(CodeInternal, "创建目录失败: "+err.Error(), dir)
	}
	st, lerr := os.Lstat(shim)
	switch {
	case os.IsNotExist(lerr):
		if err := os.Symlink(target, shim); err != nil {
			return "", "", newErr(CodeInternal, "创建符号链接失败: "+err.Error(), "")
		}
		return shim, "created", nil
	case lerr != nil:
		return "", "", newErr(CodeInternal, "检查已有命令入口失败: "+lerr.Error(), "")
	case st.Mode()&os.ModeSymlink != 0:
		old, _ := os.Readlink(shim)
		if sameCleanPath(old, target) {
			return shim, "same", nil
		}
		_ = os.Remove(shim)
		if err := os.Symlink(target, shim); err != nil {
			return "", "", newErr(CodeInternal, "更新符号链接失败: "+err.Error(), "")
		}
		return shim, "updated", nil
	default:
		// 旧版本把二进制直接装在这里。备份后改成链接，避免删掉用户的文件。
		bak := shim + ".bak"
		if fileExists(bak) {
			bak = fmt.Sprintf("%s.bak.%d", shim, time.Now().Unix())
		}
		if err := os.Rename(shim, bak); err != nil {
			return "", "", newErr(CodeInternal, "备份同名旧文件失败: "+err.Error(), "")
		}
		if err := os.Symlink(target, shim); err != nil {
			_ = os.Rename(bak, shim) // 回滚
			return "", "", newErr(CodeInternal, "创建符号链接失败: "+err.Error(), "")
		}
		return shim, "replaced", nil
	}
}

// shimPointingTo 找出 dir 中指向 target 的命令入口，用于卸载。
func shimPointingTo(dir, target string) (string, bool) {
	if dir == "" {
		return "", false
	}
	shim := filepath.Join(dir, binName())
	st, err := os.Lstat(shim)
	if err != nil || st.Mode()&os.ModeSymlink == 0 {
		return "", false
	}
	old, err := os.Readlink(shim)
	if err != nil {
		return "", false
	}
	if !filepath.IsAbs(old) {
		old = filepath.Join(dir, old)
	}
	if sameCleanPath(filepath.Clean(old), filepath.Clean(target)) {
		return shim, true
	}
	return "", false
}

// callerName 是 Skill 文件里约定的「目录内入口」名字。
// Windows 上它是 dav.cmd，转发到同目录真实二进制。
func callerName() string {
	if runtime.GOOS == "windows" {
		return "dav.cmd"
	}
	return "dav"
}

// ensureSkillEntry 保证技能目录内有一个名为 dav 的可调用入口。
//
// Unix：主二进制本身就叫 dav，已在目录内，无需额外处理。
// Windows：主二进制是 dav.exe，而 SKILL.md 里统一写 `dav`。若无法建软链
// （普通用户默认无权限），则写一个 dav.cmd 转发器，保证「目录内 dav」可用。
func ensureSkillEntry(dir, binPath string) (string, error) {
	entry := filepath.Join(dir, callerName())
	if sameCleanPath(entry, binPath) {
		return entry, nil // Unix：主二进制即入口
	}
	st, err := os.Lstat(entry)
	if err == nil && st.Mode()&os.ModeSymlink != 0 {
		old, _ := os.Readlink(entry)
		if !filepath.IsAbs(old) {
			old = filepath.Join(dir, old)
		}
		if sameCleanPath(filepath.Clean(old), binPath) {
			return entry, nil
		}
		_ = os.Remove(entry) // 指向别处，重建
	} else if err == nil {
		return entry, nil // 已存在普通文件（用户自己的），不动
	}

	// 先试软链（Windows 开发者模式/有权限时最干净）
	if serr := os.Symlink(binPath, entry); serr == nil {
		return entry, nil
	}
	if runtime.GOOS != "windows" {
		return "", newErr(CodeInternal, "创建技能目录内入口失败", entry)
	}

	// Windows 无软链权限：写 dav.cmd 转发器，指到同目录的 dav.exe
	cmdPath := filepath.Join(dir, "dav.cmd")
	if _, err := os.Lstat(cmdPath); err == nil {
		return cmdPath, nil // 已存在则沿用
	}
	script := "@echo off\r\n" +
		"rem 由 dav install 生成：转发到同目录的 dav.exe\r\n" +
		"\"%~dp0" + binName() + "\" %*\r\n"
	if err := writeFileAtomic(cmdPath, []byte(script), 0o644); err != nil {
		return "", err
	}
	return cmdPath, nil
}

// skillEntryPath 返回本平台下技能目录内容入口的路径（仅用于展示与预测，
// 不产生副作用）。Windows 上主二进制即 dav.exe，没有额外入口，返回空串。
func skillEntryPath(dir, binPath string) (string, error) {
	if runtime.GOOS == "windows" {
		return "", nil
	}
	entry := filepath.Join(dir, callerName())
	return entry, nil
}

// uniqDirs 去重并丢掉空串，用于同时检查多个候选入口目录。
func uniqDirs(dirs ...string) []string {
	var out []string
	for _, d := range dirs {
		if strings.TrimSpace(d) == "" {
			continue
		}
		dup := false
		for _, x := range out {
			if sameCleanPath(x, d) {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, d)
		}
	}
	return out
}
