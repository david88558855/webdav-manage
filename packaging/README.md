# dav —— 给 AI 使用的 WebDAV 客户端

单文件二进制，无任何运行时依赖（不需要 Python、Node、rclone）。
配合 `SKILL.md` 使用，AI 可直接登录网盘、列目录、上传、下载、删除文件与目录。

- 版本：1.3.2
- 平台：Linux x64 / Windows x64
- 二进制：静态编译，约 6 MB

---

## 一、安装

### 不绑定任何 agent 软件

`dav` **不假设**你用的是哪家 agent 软件。各家的技能目录不同且随版本变化，
所以装到哪里由你（或你的 agent 工作台）**显式指定**，程序不会去猜。

只要满足一条：**技能目录里同时有 `SKILL.md` 和二进制**。

```
<你的 agent 技能目录>/webdav/
├── SKILL.md        技能说明（AI 读取）
└── dav             可执行文件（Windows 为 dav.exe）
```

整个目录拷走就能用，不会出现「文档说的功能这个二进制不支持」。

### 调用优先级

技能目录内的那份二进制是**唯一权威版本**，AI 按这个顺序调用：

1. **`<技能目录>/dav`**（Windows 为 `dav.exe` 或同目录的 `dav.cmd`）—— 优先，且不依赖 PATH；
2. 仅当第 1 步不可用时，才退回 PATH 里的 `dav`。

这样做是为了避免「系统里另有一个旧版本 dav」导致的行为不一致。
安装后 JSON 里的 `skill_entry` 字段就是第 1 条路径，`binary` 是同一位置的真实二进制。

| 平台 | 技能目录内的入口 |
|---|---|
| Linux | 主二进制本身就叫 `dav`，直接是入口 |
| Windows | 主二进制 `dav.exe`；能建软链时建 `dav` 软链，否则自动生成 `dav.cmd` 转发器 |

既然入口就在技能目录里，**即使完全不改 PATH 也能正常调用**——`--no-path` 只是少建一个额外的用户级链接，不影响 AI 使用。

没指定目录时，`dav install` 会**报错并列出机器上探测到的候选位置**，
而不是擅自装到某个固定目录：

```bash
$ dav install
{
  "ok": false,
  "error": {
    "code": "usage_error",
    "message": "未指定技能安装目录",
    "hint": "用 --skill-dir <目录> 指向你的 agent 软件的技能目录，或设置环境变量 DAV_SKILL_DIR",
    "details": {
      "candidates": ["/home/me/.someagent/skills/webdav", "/home/me/.dav"],
      "examples": ["dav install --skill-dir <你的agent目录>/skills/webdav", ...]
    }
  }
}
```

### 装到哪里

| 你的情况 | 用哪个目录 |
|---|---|
| 知道 agent 的技能目录 | 直接填，如 `<agent目录>/skills/webdav` |
| 不知道 / 想给多个 agent 共用 | `~/.dav`（中立位置，任何 agent 都能读） |
| 企业批量部署 | 任意绝对路径，如 `/opt/skills/webdav` |

### 命令入口（可关闭）

技能目录内的二进制才是真身，命令入口只是让终端里少打几个字：

| 平台 | 默认行为 |
|---|---|
| Linux | 在 PATH 里第一个**用户级** `bin` 目录建符号链接（通常是 `~/.local/bin/dav`），指向技能目录内二进制 |
| Windows | **默认什么都不改**；加 `--add-path` 才把技能目录写入用户级 PATH |

**默认不修改系统 PATH、不创建系统级目录。** 想完全不碰用户 bin：

```bash
dav install --skill-dir <目录> --no-path      # 或 DAV_BIN_DIR=- dav install
```

想指定入口位置：`--bin-dir /opt/bin`。

### Linux x64

```bash
tar -xzf dav-linux-x64-1.3.2.tar.gz
cd dav-linux-x64-1.3.2
./install.sh --skill-dir ~/.dav
```

### Windows x64

```powershell
Expand-Archive dav-windows-x64-1.3.2.zip -DestinationPath .
cd dav-windows-x64-1.3.2
.\install.ps1 -SkillDir "$env:USERPROFILE\.dav"
```

若提示「无法加载文件，未对文件进行数字签名」：

```powershell
Set-ExecutionPolicy -Scope Process -ExecutionPolicy Bypass
.\install.ps1 -SkillDir "$env:USERPROFILE\.dav"
```

### 环境变量（便于 agent 工作台自动化）

| 变量 | 作用 |
|---|---|
| `DAV_SKILL_DIR` | 技能目录，等价于 `--skill-dir` |
| `DAV_BIN_DIR` | 命令入口目录；设为 `-` 表示不建入口 |

```bash
export DAV_SKILL_DIR=/opt/agent/skills/webdav
export DAV_BIN_DIR=-
dav install
```

### 安装做了什么

1. 创建技能目录，把**当前正在运行的二进制**复制进去（不从网络下载，版本必然一致）；
2. 把**编进二进制里的** `SKILL.md` 写到同目录——文档与实现永远同版本；
   若目标位置已有别的内容不同的 `SKILL.md`，会覆盖并在 `actions` 里如实说明；
3. 建可选命令入口（见上表）；
4. 跑一次 `dav --version` 自检，确认装好的文件真能执行。

### 升级与卸载

重复执行安装就是升级：先写临时文件再原子改名，中途失败不会留下半个二进制；
账号配置和凭证完全不受影响。

```bash
dav uninstall --skill-dir <目录>            # 删二进制与 SKILL.md，保留账号配置
dav uninstall --skill-dir <目录> --purge    # 连同账号配置与凭证一起删
```

卸载只删自己放进去的两个文件，目录里其他东西一律不动；目录空了才会一并删掉。

### 手动安装（不用脚本）

```bash
./dav install --skill-dir <目录> --dry-run   # 先看会做什么
./dav install --skill-dir <目录>             # 与 ./install.sh 等价
```

`install.sh` / `install.ps1` 只是薄封装，真正的逻辑在二进制里。

---

## 二、第一次使用

```bash
# 1. 登录（密码走标准输入，不会出现在进程列表和 shell 历史里）
echo '你的密码' | dav login https://nas.example.com/dav/team/docs --user alice --password-stdin

# 2. 确认当前指向
dav whoami

# 3. 试用
dav ls
```

登录时可直接把工作目录写进地址：`https://nas.example.com/dav/team/docs`
——末尾的 `/team/docs` 会成为工作根，之后所有命令都用相对路径。

如果地址里的目录层次不好判断（网关前缀各不相同），用 `--strip` 显式指定：

```bash
# 地址 https://nas/dav/team/docs → 服务器 https://nas/dav/ + 工作根 /team/docs
echo '密码' | dav login https://nas/dav/team/docs --user alice --password-stdin --strip 2
```

自签证书的 NAS 加 `--insecure`。

---

## 三、命令一览

| 命令 | 作用 |
|---|---|
| `dav login <url>` | 登录、保存凭证并激活 |
| `dav logout` | 退出登录（**只取消激活，凭证保留**） |
| `dav list` | 列出全部账号 + 当前激活的是哪个（不联网、不切换） |
| `dav use [名字]` | 列出账号 / 切换激活账号 |
| `dav remove <名字>` | 删除账号及其凭证（不可恢复） |
| `dav whoami` | 当前账号与工作根 |
| `dav base [路径]` | 查看 / 修改工作根（`/` 表示服务器根） |
| `dav ls [路径]` | 列目录（JSON） |
| `dav mkdir <路径>` | 建目录，自动逐级 |
| `dav rmdir <路径>` | 删目录，默认只删空目录 |
| `dav up <本地\|-> [远端]` | 上传，`-` 表示 stdin |
| `dav get <远端> [-o 路径\|-]` | 下载，`-` 表示输出到 stdout |
| `dav rm <路径>...` | 删文件 |
| `dav install` / `dav uninstall` | 安装 / 卸载技能 |
| `dav skill` | 输出 SKILL.md |

每条命令都有详细帮助：`dav help up`。

---

## 四、账号状态模型

四种动作，语义完全分开：

| 动作 | 命令 | 状态变化 | 凭证 |
|---|---|---|---|
| 登录 | `dav login` | 激活该账号 | 写入 |
| 切换 | `dav use <名字>` | 切到目标账号，原账号**自动退出登录态** | 不变 |
| 退出 | `dav logout` / `dav logout --all` | 变为「无账号状态」 | **保留** |
| 删除 | `dav remove <名字>` | 账号消失 | 清除 |

本工具是**单账号登录模型**：同一时刻最多一个账号处于登录态。因此 `logout`（退出当前）和 `logout --all`（退出所有账号的登录态）效果相同，都是清空激活状态；`--all` 用于明确表达"全部退出"的意图，输出会列出所有账号并说明均未激活。

几条明确的行为保证：

1. **切换即顶替，旧账号自动退出**。`dav use <名字>` 之后，原账号立即失去登录态，新开的终端、新的进程都只在目标账号下执行，不会有两个账号同时激活。
2. **退出后不接管**。`dav logout` / `dav logout --all` 之后不会自动挑一个账号顶上，任何联网命令都报 `no_active_user`，逼你明确选择。
3. **退出 ≠ 删除**。退出只是断开激活，`dav use` 列表里账号和凭证都还在，切回来不用重新输密码。只有 `dav remove` 才真正删除账号资料。
4. **删除激活中的账号**，状态变为「无激活」，同样不自动接管剩余的账号。

多会话并行时，各自 `export DAV_PROFILE=<名字>` 锁定，避免互相覆盖全局状态：

```bash
DAV_PROFILE=客户A dav ls     # 这个进程只用客户A
```

### 同一地址多个账号，名字怎么定

不指定 `--name` 时，账号名自动按 **主机[_端口][-工作根] - 用户名** 生成：

| 登录参数 | 生成的账号名 |
|---|---|
| `https://nas/dav/` + `--user alice` | `nas-alice` |
| 同一地址 + `--user bob` | `nas-bob` |
| `http://nas:5000/dav/` + `--user alice` | `nas_5000-alice` |
| `https://nas/dav/` + `--user alice --root /team/docs` | `nas-docs-alice` |

判定「是不是同一个账号」看三样：**地址 + 用户名 + 工作根**。

- 三者全同 → 视为同一账号，重复 `login` **原地刷新凭证**，不新增条目（哪怕当初是用 `--name` 起的名字）。
- 任一不同 → 一定是两个账号。同一地址换用户尤其如此：`alice` 和 `bob` 权限不同，覆盖等于丢账号，所以基名被占用时会追加用户名，还冲突就继续加 `-2`、`-3`。
- `--name` 是显式指令，会覆盖同名账号；此时返回 `"replaced": true` 和 `"note"`，明确告诉你是谁被顶掉了。

`dav list` 和 `dav use`（不带参数）返回的账号数据完全一致，都带 `server` / `root` / `user`，
同主机的多个账号据此区分。`dav list` 不联网、不切换、不改状态，只想「看一眼」时用它；
注意它列的是**本地账号**，列远端目录要用 `dav ls`。实际输出：

```json
{
  "active": "nas-alice",
  "login_status": "nas-alice",
  "count": 2,
  "accounts": [
    { "name": "nas-alice",      "server": "https://nas/dav/", "root": "/",
      "user": "alice", "auth": "basic", "active": true,
      "label": "alice@nas",     "credential_stored": true },
    { "name": "nas-alice-team", "server": "https://nas/dav/", "root": "/team",
      "user": "alice", "auth": "basic", "active": false,
      "label": "alice@nas/team", "credential_stored": true }
  ],
  "message": "当前登录状态：nas-alice（alice@nas，工作根 /）"
}
```

- `login_status` 直接回答「现在登录的是谁」：**有登录时是账号名，一个都没登录时是 `无`**（零账号、或退出登录后都是 `无`）。`dav use`（不带参数）输出同样的字段。
- `active` 是当前激活的账号名，未激活时为 `null`；`accounts` 里恰好一条 `active: true`。两者保留不变，供 AI 用 `null` 判断未登录。
- `label` 是给人看的标识：`alice@nas` 和 `bob@nas` 是不同的人，`alice@nas` 和 `alice@nas/team` 是同一个人的两个目录。
- `credential_stored` 表示本地是否存了凭证（bearer 账号串 token 时也能看出来）。
- 未激活时 `dav whoami` 会额外返回 `account_details`，把「账号名 → `alice@nas 工作根 /team`」列清楚，可直接拿去 `dav use`。

## 五、安全设计

1. **工作根隔离**：所有路径都在登录时设定的工作根之内。`../../etc/passwd` 这类越界路径直接报 `path_outside_base`，不会被静默执行。确需越界用 `--allow-outside`，或用 `dav base ..` 调整。
2. **工作根不可删**：`rm .`、`rmdir .` 一律拒绝。
3. **删除分两级**：`rm` 只删文件，遇到目录会报错并提示改用 `rmdir`；`rmdir` 默认只删空目录，非空必须显式 `--recursive`。
4. **不静默覆盖**：上传遇到远端同名文件、下载遇到本地同名文件，都要求显式 `--force`。
5. **下载不留半截文件**：先写临时文件，成功后才改名；覆盖已有文件时，下载失败也不会损坏原文件。下载中被 Ctrl-C 打断，临时文件也会被清掉。
6. **凭证落地权限 0600**，配置文件在技能目录内（与二进制同目录）；`--verbose` 日志不打印认证头。
7. **并发安全**：配置的「读-改-写」有文件锁保护，多个进程同时 `login` / `use` / `remove` 不会互相覆盖、丢账号。锁是 O_EXCL 实现的，进程崩溃留下的陈旧锁会在 20 秒后被接管，不会把工具永久锁死。
8. **断线不重试不可重放的请求体**：从标准输入上传时请求体只能读一次，网络中断会直接报错让你重传，绝不会把「剩下的那半段」当成完整文件发上去。
9. **安装时不执行来历不明的二进制**：自检只运行「属于当前用户、且带可执行位」的目标文件。
10. **不破坏用户的 Windows PATH**：写入用户 PATH 时直接操作注册表并保留 `REG_EXPAND_SZ`，`%USERPROFILE%` 这类变量引用不会被展开写死。

---

## 六、给 AI 用的设计

- **stdout 只有 JSON**，进度与日志全部走 stderr，管道解析不会被污染。
- **统一信封**：`{"ok":true,"data":{...}}` / `{"ok":false,"error":{"code","message","hint","path"}}`。
- **错误带建议**：`hint` 直接告诉 AI 下一步做什么（例如 401 提示“坚果云需要应用专用密码”）。
- **批量操作部分失败有明细**：`rm a b c` 中途失败时，`error.details.deleted` 会列出已经删掉的条目。
- **退出码**：0 成功，1 业务失败，2 参数错误。
- **中文路径**：服务端返回的百分号编码统一解码后输出。

---

## 七、常见问题

**登录报 `auth_failed`?**
坚果云、部分 Nextcloud 实例要求使用「应用专用密码」而非账号登录密码。

**列目录报 `not_supported`?**
地址不是 WebDAV 端点。用 `--verbose` 看实际请求，确认路径（常见：Nextcloud 是 `/remote.php/dav/files/<用户名>/`）。

**报 `redirect`?**
服务端要求跳转（常见 http→https、换了主机、地址少结尾斜杠）。`error.hint` 里带着跳转目标，
用它重新 `dav login` 即可；原样重试没有意义。

**上传返回 `"size_mismatch": true`?**
服务端记录的大小和本地不一致，通常是反向代理或网盘的单文件上限把内容截断了。
这不是成功：用 `dav get` 下载校验，或加 `--force` 重传。之后 `size` 字段是服务端实际记录的值。

**怎么查某个命令的参数?**
`dav help <命令>` 或 `dav <命令> -h`，两者等价，输出都是 JSON（`data.help`），退出码 0。
注意一条命令只接一个路径，多给了会直接报 `usage_error`——路径含空格时记得加引号。

**上传报 `parent_missing`?**
父目录不存在且没有自动创建（你加了 `--no-mkdir`）。去掉该参数，或先 `dav mkdir`。

**大目录 `ls` 很慢?**
加 `--limit 200` 限制返回条数；需要逐层浏览时用 `dav base` 进子目录。
若服务端禁用了 `Depth: infinity`，`--recursive` 会自动退回逐层遍历，输出里的 `recursive_mode` 会说明。

**多个会话/任务并行时会互相影响吗?**
账号与工作根是**全局保存**的（`dav use` 会改变所有后续调用）。并行任务请各自设置：

```bash
export DAV_PROFILE=work    # 或 --profile work
```

这样每个会话锁定自己的账号，不会因为别的会话 `dav use` 而被切走。

**为什么要装在技能目录里，不放 `/usr/local/bin`?**
技能应当自包含：`SKILL.md` 与它描述的二进制同目录、同版本，拷到别的机器或别的 agent 工作台就能直接跑，
也不会出现「系统里还有一个旧版本 dav」的歧义。想全局调用，安装时已经建好了命令入口。

**换一个 agent 软件，要重装吗?**
不用重装，但需要让新 agent 能找到它。两种做法：把技能目录整个拷到新 agent 的技能目录（自包含，推荐），
或在新 agent 的技能目录里放一份 `SKILL.md` 并指向同一份二进制。多个 agent 共用一个 `~/.dav` 也完全可以——
配置文件是全局共享的，账号与工作根都通用。

**会不会改我的系统 PATH?**
不会。Linux 只往 PATH 里**已存在的用户级 bin** 放一个符号链接，不动系统级目录；
Windows 默认完全不改环境变量，要加 `--add-path` 才写用户 PATH。

**升级时正在运行 dav 会怎样?**
Linux 上直接替换没问题；Windows 上目标被占用时会提示「关闭 dav 进程后重试」，
也可以先 `dav uninstall` 再安装。

**配置文件在哪?**
在**技能目录内**，与二进制和 `SKILL.md` 同目录的 `config.json`（不读写系统配置目录）。这让技能自包含：拷走整个目录，账号也跟着走。`dav whoami` 的 `config_file` 字段会显示确切路径。删掉该文件即登出（下次需重新 login），或用 `dav uninstall --purge` 连同账号配置一起清理。高级用法可用环境变量 `DAV_CONFIG_DIR` 覆盖配置目录。
