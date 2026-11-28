package main

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
)

//go:embed skill/SKILL.md
var skillMD string

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		// 不给参数时仍输出 JSON：SKILL.md 承诺「所有输出都是 JSON」，
		// 若这里输出纯文本，AI 直接调用会解析失败。人类可读的用法说明走 stderr。
		emit(map[string]any{
			"version": version,
			"usage":   fmt.Sprintf(usageText, version),
			"message": "未指定命令。完整用法见 usage 字段，或执行 dav help <命令>",
		})
		return
	}
	// 兼容全局选项出现在最前面：dav -v ls 等价于 dav ls -v。
	// 子命令内部本来就能识别任意位置的全局选项，这里只把开头那一段挪到后面。
	cmd, rest := splitLeadingGlobals(args)
	if cmd == "" {
		emit(map[string]any{
			"version": version,
			"usage":   fmt.Sprintf(usageText, version),
			"message": "只给了全局选项，没有指定命令",
		})
		return
	}

	// 任意子命令后跟 -h/--help 都按「查用法」处理。没有 flag 的命令
	// （logout/remove/list/use/whoami/base/mkdir）否则会把 "-h" 当位置参数，
	// 于是 `dav remove -h` 会去找一个叫 "-h" 的账号，报 profile_not_found。
	// 放在 help/version 分支之前，`dav version -h` 也能得到一致的结果。
	if cmd != "help" && cmd != "-h" && cmd != "--help" && wantsHelp(rest) {
		emit(map[string]any{"command": cmd, "help": cmdHelp(cmd)})
		return
	}

	switch cmd {
	case "-h", "--help", "help":
		if len(rest) > 0 {
			emit(map[string]any{"command": rest[0], "help": cmdHelp(rest[0])})
			return
		}
		emit(map[string]any{"version": version, "usage": fmt.Sprintf(usageText, version)})
		return
	case "--version", "version":
		emit(map[string]any{"version": version, "go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH})
		return
	}

	var err error
	switch cmd {
	case "login":
		err = cmdLogin(rest)
	case "logout":
		err = cmdLogout(rest)
	case "remove", "del", "delete":
		err = cmdRemove(rest)
	case "use":
		err = cmdUse(rest)
	case "list", "accounts":
		err = cmdList(rest)
	case "whoami":
		err = cmdWhoami(rest)
	case "base":
		err = cmdBase(rest)
	case "ls":
		err = cmdLs(rest)
	case "mkdir":
		err = cmdMkdir(rest)
	case "rmdir":
		err = cmdRmdir(rest)
	case "rm":
		err = cmdRm(rest)
	case "up", "upload", "put":
		err = cmdUp(rest)
	case "get", "download":
		err = cmdGet(rest)
	case "install":
		err = cmdInstall(rest)
	case "uninstall":
		err = cmdUninstall(rest)
	case "skill":
		// 仍是 JSON 信封：AI 可能用 json 解析，保持「所有输出都是 JSON」的一致性
		emit(map[string]any{
			"skill_file": "SKILL.md",
			"version":    version,
			"content":    skillMD,
		})
		return
	default:
		err = usageErr("未知命令: "+cmd, "执行 dav help 查看全部命令")
	}
	if err != nil {
		// -h / --help 是「想看用法」，不是参数错误：给帮助、退出码 0。
		var hr *helpRequest
		if errors.As(err, &hr) {
			emit(map[string]any{"command": hr.cmd, "help": cmdHelp(hr.cmd)})
			return
		}
		os.Exit(fail(err))
	}
}

var cmdHelps = map[string]string{
	"login": `dav login <webdav-url> [选项]

把用户名密码保存到本地，并全部校验一次。

选项:
  --user <用户名>         Basic 认证用户名
  --password-stdin        从标准输入读密码（推荐）
  --password <密码>       直接给密码（会出现在进程列表，不推荐）
  --token-stdin           从标准输入读 Bearer token
  --token <token>         直接给 Bearer token
  --root <路径>           工作根目录，相对服务器路径（可直接写进 url）
  --name <账号名>         保存用的名字，默认取主机名
  --insecure              跳过 TLS 证书校验（自签证书）
  --timeout <秒>          请求超时，默认 60

示例:
  echo '密码' | dav login https://nas.example.com/dav/team/docs --user alice --password-stdin
  dav login https://dav.jianguoyun.com/dav/ --user me@x.com --password-stdin
`,
	"ls": `dav ls [路径] [选项]

列出目录内容，输出 JSON。

选项:
  --depth <n>       1=下一层（默认），0=仅该路径自身
  --recursive       递归列出全部层级
  --limit <n>       最多返回 n 条，用于大目录

示例:
  dav ls
  dav ls 2026/报告
  dav ls --recursive --limit 200
`,
	"mkdir": `dav mkdir <路径>...

创建目录，会自动逐层创建（等价 mkdir -p）。
目录已存在不会报错。

示例:
  dav mkdir 2026/11/周报
`,
	"rmdir": `dav rmdir <路径>... [选项]

删除目录。默认只允许删空目录，非空会报 dir_not_empty。

选项:
  --recursive      连同目录内容一起删除（不可恢复）
  --dry-run        只检查，不删除

示例:
  dav rmdir 2026/临时
  dav rmdir 2026/废弃 --recursive
`,
	"rm": `dav rm <路径>... [选项]

删除文件。若目标是目录会拒绝，请改用 rmdir。

选项:
  --dry-run        只检查，不删除

示例:
  dav rm 2026/a.md 2026/b.md
`,
	"up": `dav up <本地路径|-> [远端路径] [选项]

上传文件。本地为 - 时从标准输入读取。

选项:
  --force          覆盖远端同名文件
  --no-mkdir       不自动创建远端父目录
  --dry-run        只检查不上传

示例:
  dav up ./report.md 2026/report.md
  cat report.md | dav up - 2026/report.md
  dav up ./a.png 图片/          # 以 / 结尾表示目录，自动拼文件名
`,
	"get": `dav get <远端路径> [选项]

下载文件。

选项:
  -o <本地路径>    保存位置；- 表示输出到标准输出
  --force          覆盖本地已存在的文件

示例:
  dav get 2026/report.md -o ./report.md
  dav get 2026/report.md -o -        # 直接打印内容
  dav get 配置/nginx.conf            # 保存为当前目录同名文件
`,
	"base": `dav base [路径]

不带参数：显示当前工作根。
带参数：把工作根改为指定路径。
  相对路径（含 ..）按当前根解析；以 / 开头表示服务器根下的绝对路径。

示例:
  dav base                  # 查看
  dav base 2026             # 进入 2026 子目录
  dav base ..               # 回到上一层
  dav base /                # 直接回到服务器根
`,
	"logout": `dav logout [--all]

退出登录：取消账号的激活状态，但绝不删除账号资料与凭证，之后可随时 dav use 切回来。
退出后处于「无账号状态」，所有需要联网的命令都会报 no_active_user，
也不会自动切到别的账号。

本工具是单账号登录模型——同一时刻只有一个账号处于登录态。因此：
  dav logout        退出当前账号（凭证保留）
  dav logout --all  退出所有账号的登录状态（效果同为清空激活，用于明确表达意图）

退出 ≠ 删除：logout 只是断开，账号和凭证都还在；只有 dav remove 才真正删除。

示例:
  dav logout           # 退出当前账号，凭据保留
  dav logout --all     # 退出全部账号的登录状态，凭据保留
  dav use <账号名>     # 重新激活
  dav remove <账号名>  # 真正删除（见 dav help remove）
`,
	"remove": `dav remove <账号名>...

真正删除账号：连同本地保存的凭证一起清除，不可恢复。
与 logout 的区别：logout 只是退出，随时能切回来；remove 才是删掉。

示例:
  dav remove <账号名>
`,
	"list": `dav list

列出本地保存的全部账号，并标出当前激活的是哪个。不联网、不切换、不改动任何状态。
一个账号都没有时返回 ok:true 与空列表（不算错误）。

注意：list 列的是「账号」，要列远端目录请用 dav ls。

每条账号包含:
  name               账号名，dav use <name> 用它切换
  server             服务器地址
  root               工作根（相对路径的基准）
  user               用户名（bearer 认证为空）
  auth               basic / bearer
  active             是否当前激活（恰好一条为 true）
  label              人类可读标识，如 alice@nas:5000/team
  credential_stored  本地是否保存了凭证

示例:
  dav list
`,
	"use": `dav use [账号名]

不带参数：列出全部账号，并标出当前激活的是哪个。
带参数：切换激活账号，之后所有命令都在该账号下执行。
切换时原账号会自动退出登录状态（单账号登录模型，不会有两个同时激活），
账号资料与凭证都保留，随时能切回去。

注意：切换状态保存在本地配置，对所有进程生效。多个会话并行时，
请各自设置环境变量 DAV_PROFILE=<账号名> 锁定，避免互相覆盖。

示例:
  dav use              # 看有哪些账号、当前是哪个
  dav use <账号名>     # 切过去，旧账号自动退出登录态
`,
	"install": `dav install [选项]

把本可执行文件与内置的 SKILL.md 一起装到技能目录（同一目录下并存）。
装到哪里由你指定，程序不假设任何 agent 软件的固定路径。
未指定时会报错并列出本机探测到的候选目录。

选项:
  --skill-dir <目录>  技能目录（必填，或设环境变量 DAV_SKILL_DIR）
  --bin-dir <目录>    额外命令入口所在目录（默认取 PATH 中第一个用户级 bin）
  --no-path           不建额外命令入口、不碰 PATH
  --add-path          Windows：把技能目录写入用户 PATH（默认不改）
  --dry-run           只显示将执行的动作
  --force             跳过目录安全检查（自定义位置时用）

示例:
  dav install --skill-dir ~/.dav
  dav install --skill-dir <你的agent目录>/skills/webdav
  DAV_SKILL_DIR=/opt/skills/webdav dav install
  dav install --skill-dir ~/.dav --no-path --dry-run
`,
	"uninstall": `dav uninstall [选项]

删除技能目录内的二进制与 SKILL.md，并清理命令入口。
默认保留账号配置与凭证，重新安装后可直接使用。
只删自己放进去的两个文件，目录里其他内容一律不动。

选项:
  --skill-dir <目录>  技能目录（必填，或设环境变量 DAV_SKILL_DIR）
  --bin-dir <目录>    命令入口所在目录
  --purge             连同账号配置与凭证一起删除
  --dry-run           只显示将删除的内容
  --force             目录不像 dav 技能时仍强制清理

示例:
  dav uninstall --skill-dir ~/.dav
  dav uninstall --skill-dir ~/.dav --purge
`,
	"whoami": `dav whoami

显示当前账号、服务器地址、工作根、配置文件位置。

示例:
  dav whoami
`,
}

// splitLeadingGlobals 把命令行开头连续的全局选项摘出来，放到子命令参数前面。
// 这样 `dav --profile work ls` 与 `dav ls --profile work` 等价。
func splitLeadingGlobals(args []string) (cmd string, rest []string) {
	var globals []string
	i := 0
loop:
	for i < len(args) {
		a := args[i]
		switch {
		case a == "-v" || a == "--verbose" || a == "--allow-outside":
			globals = append(globals, a)
			i++
		case a == "--profile" || a == "--timeout":
			if i+1 >= len(args) {
				globals = append(globals, a)
				i++
				break loop
			}
			globals = append(globals, a, args[i+1])
			i += 2
		case strings.HasPrefix(a, "--profile="), strings.HasPrefix(a, "--timeout="):
			globals = append(globals, a)
			i++
		default:
			break loop
		}
	}
	if i >= len(args) {
		return "", nil
	}
	rest = append(globals, args[i+1:]...)
	return args[i], rest
}

// wantsHelp 判断参数里是否出现了 -h / --help（`--` 之后的同名参数算路径，不算求助）。
func wantsHelp(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "-h" || a == "--help" {
			return true
		}
	}
	return false
}

func cmdHelp(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	// 别名要和主命令等价：dav help download 应该给 get 的说明，
	// 而不是一整页用法（AI 会以为这个别名不存在）。
	switch name {
	case "accounts":
		name = "list"
	case "del", "delete":
		name = "remove"
	case "upload", "put":
		name = "up"
	case "download":
		name = "get"
	}
	if h, ok := cmdHelps[name]; ok {
		return h
	}
	return fmt.Sprintf(usageText, version)
}
