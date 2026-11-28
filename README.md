# dav — 给 AI 用的通用 WebDAV 客户端

一个静态编译的单文件命令行工具，让 AI（以及人）通过 JSON 接口读写 WebDAV 网盘：登录、列目录、上传、下载、删除文件与目录。当前版本 **1.0.0**，面向 **Linux x64** 与 **Windows x64** 两个平台。

纯 Go 标准库实现，**零第三方依赖**，不需要 Python / Node / rclone，也不需要系统 keyring。

本仓库的读者是开发者与维护者。如果你是使用者，看 [packaging/README.md](packaging/README.md)（安装与配置）；如果你是 AI，读 [skill/SKILL.md](skill/SKILL.md)（操作规范与错误码）；本文讲项目全貌与代码结构。

---

## 一、它解决什么问题

AI agent 需要一个「能稳定解析、能自助纠错」的网盘接口。传统 CLI 对人类友好，但对 AI 不友好：输出是人读的文本、错误没有稳定编码、参数写错静默忽略。dav 的设计目标是把这三点反过来：

1. **输出恒为 JSON**。`stdout` 只有一份 JSON 信封，进度与日志全走 `stderr`，管道解析永不被污染。
2. **错误可分支**。每个错误带稳定的 `code` 和给下一步动作的 `hint`，AI 靠 `code` 判断、靠 `hint` 决策，不做文本匹配。
3. **不静默**。多余参数、越界路径、同名覆盖、非空目录一律显式报错，绝不「猜你想要什么然后悄悄做了」。

配套 `SKILL.md` 编进二进制，安装时写到技能目录与二进制同目录——**文档与实现永远同版本**，拷走整个目录即可在任意 agent 软件中使用。

---

## 二、快速开始

```bash
# 构建
go build -o dav .

# 登录（密码走 stdin，不进进程列表）
echo '密码' | ./dav login https://nas.example.com/dav/team/docs --user alice --password-stdin

# 确认状态 → 列目录 → 上传 → 下载
./dav whoami
./dav ls
./dav up ./report.md 2026/report.md
./dav get 2026/report.md -o ./downloaded.md
```

输出示例：

```json
{
  "ok": true,
  "data": {
    "root": "/team/docs",
    "path": ".",
    "count": 1,
    "entries": [
      { "name": "report.md", "path": "report.md", "is_dir": false, "size": 1024 }
    ]
  }
}
```

---

## 三、代码结构

单一 `main` 包，25 个文件，按职责分层。核心是「命令层 → 客户端层 → 路径层」三层。

| 文件 | 职责 |
|---|---|
| `main.go` | 入口与命令分发、全局选项前置、帮助路由、命令帮助文本 |
| `cli.go` | 全部 `cmd*` 命令实现（登录/账号/目录/传输），参数校验与 JSON 输出组装 |
| `client.go` | `Client` 与 HTTP 层：认证、重试、重定向策略、网络/状态错误映射 |
| `webdav.go` | WebDAV 语义：PROPFIND 解析、条目构建、MKCOL/DELETE、递归列举 |
| `transfer.go` | PUT/GET 流：请求体重放、下载写入跟踪、目录 Content-Type 拦截 |
| `paths.go` | 远端路径规范化与边界、本机配置与凭证、并发文件锁 |
| `errors.go` | 错误码常量、`AppError`、统一 JSON 信封与退出码 |
| `signal.go` | Ctrl-C 时清理未完成下载临时文件 |
| `install.go` | 安装/卸载技能、命令入口、Windows 用户 PATH 注册表操作 |
| `owner_unix.go` / `owner_windows.go` | 文件属主校验的平台实现（`!windows` / `windows` 构建标签） |
| `skill/SKILL.md` | 面向 AI 的技能文档，通过 `go:embed` 编入二进制 |
| `packaging/` | 发布包用户说明（`README.md`）；发布包只含二进制 + `SKILL.md` + 本文档，解压即用 |
| `mkpkg.sh` | 构建 linux-x64 / windows-x64 两个发布包 |

辅助文件 `*_test.go` 与 `*.sh` 见「测试」一节。

### 数据流

```
os.Args
  → main.go 分发（前置全局选项、帮助短路）
  → cli.go 命令实现（参数校验 → open() 取配置与账号 → c.resolve() 边界检查）
  → client.go / webdav.go / transfer.go（发 HTTP 请求）
  → errors.go 统一信封写 stdout
```

凭证与配置经 `paths.go` 的 `loadConfig` / `updateConfig` 读写；所有会改配置的命令都必须走 `updateConfig`，它在文件锁保护下完成「读 → 改 → 写」，避免多进程丢更新。

---

## 四、关键设计决策

这些决策都是踩过坑后的产物，改动前请先理解原因。

### 1. 路径坐标全程统一

内部一律用「解码后的 UTF-8、以 `/` 开头、不含协议与主机」的远端绝对路径。`normalizeRemote` 负责输入规范化，`escapeRemote` 逐段编码拼 URL，`hrefToRemote` 是**唯一**解码服务端 href 的地方——解两次会把名字里字面存在的 `%20` 变成空格，导致下载必然 404。`withinBase` 在段边界上判断边界，`/docs` 不会把 `/docs2` 误当成子目录。

### 2. 请求体不可重放就绝不重试

网络错误或 5xx 重试时，若请求体没有 `GetBody`（如标准输入上传），直接放弃重试并报错。否则第一次已消费掉 body，重试发的会是「剩下的半段」，服务端收到截断文件却回 201——用户以为上传 1 MB 成功，实际只存了 3 KB。

### 3. 拦截写操作的重定向降级

Go 默认会把 301/302 上的非 GET 请求改写成 GET，对 PUT/DELETE/PROPFIND 来说等于「悄悄变成读请求还报成功」。`CheckRedirect` 拦下这类跳转，把 `Location` 通过 `redirect` 错误码交给调用方重新登录。

### 4. 工作根是硬边界

所有路径都在登录设定的工作根内，`../../etc/passwd` 报 `path_outside_base`。工作根与服务器根 `/` 都不能删。要越界必须显式 `--allow-outside` 或 `dav base ..`。

### 5. 并发安全

配置的读改写用 O_EXCL 文件锁保护，进程崩溃留下的陈旧锁 20 秒后自动接管。账号切换是全局状态，多会话并行请各自 `export DAV_PROFILE=<名字>`。

### 6. 自包含的技能安装

`install` 复制**当前正在运行的二进制**到技能目录（不从网络下载，版本必然一致），并把内嵌的 `SKILL.md` 写到同目录。Windows 上默认不改 PATH（加 `--add-path` 才写用户 PATH），且操作注册表时保留 `REG_EXPAND_SZ`，不会把 `%USERPROFILE%` 展开写死。

### 7. 凭证存储

`basic` 密码与 `bearer` token 存在**技能目录内的 `config.json`**（与二进制、`SKILL.md` 同目录），文件权限 0600。技能因此自包含——拷走整个目录，账号也跟着走；**不读写任何系统配置目录**。这是无系统 keyring 时的权衡——**不要把技能目录放进同步盘**。日志经 `redactURL` 脱敏，不打印认证头。

定位依据是运行时二进制所在目录（解析符号链接后），通过 PATH 软链调用时仍落在真实技能目录。高级用法可用 `DAV_CONFIG_DIR` 显式覆盖配置目录（测试也用它隔离）。

---

## 五、命令一览

| 命令 | 作用 |
|---|---|
| `login <url>` | 登录、保存凭证并激活；支持 `--user` / `--password-stdin` / `--token-stdin` / `--insecure` / `--strip` |
| `logout` / `logout --all` | 退出当前 / 退出所有账号登录态（均保留凭证） |
| `use <名字>` / `list` / `remove` | 切换（旧账号自动退出）/ 查看 / 删除账号 |
| `whoami` | 当前账号与工作根（无账号时也返回 `ok:true`） |
| `base [路径]` | 查看 / 修改工作根，`/` 为服务器根 |
| `ls [路径]` | 列目录，`--depth` / `--recursive` / `--limit` |
| `mkdir` / `rmdir` / `rm` | 建目录（自动逐级）/ 删目录（默认仅空）/ 删文件 |
| `up <本地\|-> [远端]` | 上传，`-` 为 stdin，`--force` / `--no-mkdir` / `--dry-run` |
| `get <远端> [-o 路径\|-]` | 下载，`-` 为 stdout，`--force` |
| `install` / `uninstall` | 技能安装与卸载 |
| `skill` | 输出内嵌的 SKILL.md |

完整参数见 `dav help <命令>`，错误码对照见 SKILL.md。

---

## 六、构建与测试

### 构建

```bash
go build -o dav .                                    # 本机
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -o dav-linux .     # Linux x64
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o dav.exe .       # Windows x64
bash mkpkg.sh                                         # 两个平台的发布包
```

发布包只面向这两个平台，与 `mkpkg.sh` 的目标一致。`go.mod` 声明 `go 1.27.4`，无第三方依赖。

### 测试

```bash
go vet ./...                          # 静态检查
go test ./...                         # 单元测试
go test -race ./...                   # 竞态检测（需 cgo / C 编译器）
bash cli_test.sh                      # CLI 契约：输出恒为 JSON、退出码、参数校验
bash install_test.sh                  # 安装/卸载行为
bash e2e.sh                           # 端到端：需本地 WebDAV 服务端，见脚本头部变量
```

Go 测试用 `httptest` 起假服务端，覆盖认证头、状态码映射、重定向降级、请求体重放、URL 编码、路径边界、配置并发等关键路径。

> **测试隔离**：`config_test.go` 的 `withTempConfig` 用 `t.Setenv("DAV_CONFIG_DIR", t.TempDir())` 把配置指到临时目录，测试结束自动恢复。因此测试既不污染用户真实配置，也不会在 Windows 上因 `%AppData%` 与 `HOME` 无关而失败——配置文件默认跟随二进制所在的技能目录，与系统配置目录彻底解耦。

### 本机验证基线（1.0.0）

- `go vet ./...`、`go build ./...` 通过
- Linux x64 与 Windows x64 交叉编译成功
- 隔离配置后 `TestUpdateConfigNoLostUpdate` 连跑 5 次通过，12 个并发账号零丢失

---

## 七、账号状态模型

单账号登录模型：同一时刻最多一个账号处于登录态（`config.json` 的 `current`）。四种动作语义严格区分：

| 动作 | 命令 | 对登录态 | 对账号资料/凭证 |
|---|---|---|---|
| 添加 | `login` | 激活新账号，旧账号自动退出 | 写入新账号 |
| 切换 | `use <名字>` | 切到目标，旧账号**自动退出登录态** | 全部保留 |
| 退出 | `logout` / `logout --all` | 清空激活态（无账号登录） | **完整保留**，可随时切回 |
| 删除 | `remove <名字>` | 若删的是当前账号则变为未激活 | **清除凭证**，不可恢复 |

`logout --all` 用于明确表达"退出所有账号登录态"的意图；由于是单激活模型，它与 `logout` 的效果同为清空 `current`，但输出会列出全部账号并说明均未激活。退出后联网命令报 `no_active_user`，不会自动挑账号顶上。

`dav list`（及 `dav use` 无参数）同时给出两个字段回答"现在登录的是谁"：`login_status` 是账号名、**无登录时为 `无`**（给人直接读）；`active` 是账号名 / `null`（给 AI 用 `null` 判断未登录，保持兼容）。每条账号的 `active: true/false` 标出各自是否处于登录态。

## 八、已知问题与改进方向

按优先级排列，供后续维护者参考。

1. **（中）凭证明文**：配置文件以明文保存密码/token，依赖文件权限保护。若要长期增强，可接入平台凭据库（Windows Credential Manager / libsecret），但会引入 cgo 与第三方依赖，与「零依赖单文件」的定位冲突，需权衡。
2. **（低）自检执行**：`install` 的 `detectVersion` 会执行目标位置的二进制。Unix 上已校验属主与可执行位；Windows 上未校验属主，但目标目录由 `--skill-dir` 显式指定，风险可接受。
3. **（低）竞态检测**：本仓库未在 CI 中固定运行 `go test -race`，建议在 Linux CI 上补上。
4. **（低）配置目录可写性**：配置与技能同目录，若技能装在只读位置（如系统级 `/opt/skills`），需确保当前用户对该目录可写，否则 `login` 会失败。用户级目录（如 `~/.dav`）无此问题。

---

## 九、文档索引

| 文档 | 读者 | 内容 |
|---|---|---|
| 本文 `README.md` | 开发者 / 维护者 | 项目全貌、代码结构、设计决策、构建测试 |
| `packaging/README.md` | 使用者 | 安装、升级、卸载、账号模型、常见问题 |
| `skill/SKILL.md` | AI agent | 命令速查、输出格式、错误码、操作规范 |

---

## 十、许可与状态

项目版本 1.0.0，非 git 仓库（源码以目录形式分发）。权限制约：仅支持上述两个 64 位平台，无 macOS / ARM 构建目标。
