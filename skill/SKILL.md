---
name: webdav
description: 通过 dav 命令读写 WebDAV 网盘。当用户要求上传文件到网盘、从网盘下载、查看网盘有哪些文件/目录、删除网盘文件，或提到 WebDAV、Nextcloud、坚果云、群晖、Alist、NAS 网盘时使用。安装位置与 agent 无关，可在任意 agent 软件中使用。
---

# WebDAV 网盘操作

用 `dav` 命令操作已登录的 WebDAV 网盘。所有输出都是 JSON，按 `ok` 字段判断成败。

## 可执行文件在哪（调用优先级）

本技能目录内同时放着技能文件和可执行文件，两者永远同目录，所以技能是自包含的：
**拷走整个目录就能用**。

调用时按下面的顺序执行，**不要跳过第 1 步**：

1. **优先用本 SKILL.md 同目录下的可执行文件**（`<技能目录>/dav`，Windows 为 `dav.exe` 或同目录的 `dav.cmd`）。
   这是与本文件同版本的那一份，行为一定和下面描述的一致。
2. 只有在第 1 步不可用时，才退回调用 PATH 里的 `dav`。

```bash
# Linux/macOS：<技能目录> = 本 SKILL.md 所在目录
"<技能目录>/dav" whoami
```

```powershell
# Windows
& "<技能目录>\dav.exe" whoami     # 或 & "<技能目录>\dav.cmd" whoami
```

三条要点：

- **路径以本文件的实际位置为准**，不要假设它装在某个固定目录里。
- **不要用 PATH 里碰巧找到的 `dav` 顶替**。系统里可能装着另一个版本，
  用它会出现「文档说的参数不存在」之类的怪问题。找不到本目录这份时，
  应执行 `dav uninstall` 后重新安装，而不是换个 dav 硬跑。
- 二进制是静态链接的单文件，同目录即可运行，不依赖 PATH、不依赖系统其他位置。

## 前置检查

每次开始操作前先确认状态：

```bash
dav whoami
```

这条命令不会失败，看 `data.active`：

- `"active": true` → 已激活账号。`data.profile` 是账号名，`data.root` 是工作根，后续所有路径都相对它。
- `"active": false` → 当前没有激活任何账号。再看 `data.accounts`：
  - **有账号** → 用 `dav use <名字>` 激活，不要让用户重新输密码。
  - **空列表** → 才需要登录：

    ```bash
    echo '<密码>' | dav login <webdav-地址> --user <用户名> --password-stdin
    ```

    同一台服务器要存第二个账号（另一个人、或同一人的另一个工作目录），直接再 `login` 一次即可，
    会自动得到一个不冲突的账号名；要指定名字就加 `--name <名字>`。

不要自己猜密码，也不要假设"上次用的账号"还在——`dav whoami` 是唯一的判断依据。

## 命令速查

| 目的 | 命令 |
|---|---|
| 看当前账号与工作根 | `dav whoami` |
| 列出全部账号 + 当前激活的是哪个 | `dav list` |
| 列出全部账号 / 切换 | `dav use` / `dav use <名字>` |
| 退出登录（保凭证） | `dav logout` |
| 删除账号（清凭证） | `dav remove <名字>` |
| 列目录 | `dav ls` / `dav ls 子目录` |
| 递归列出全部 | `dav ls --recursive --limit 500` |
| 建目录（自动逐级） | `dav mkdir a/b/c` |
| 上传本地文件 | `dav up ./本地文件 远端路径` |
| 上传文本内容（不落盘） | `cat 文件 \| dav up - 远端路径` 或 heredoc |
| 下载 | `dav get 远端路径 -o 本地路径` |
| 直接读取文件内容 | `dav get 远端路径 -o -` |
| 删除文件 | `dav rm 远端路径` |
| 删除空目录 | `dav rmdir 远端路径` |
| 递归删目录 | `dav rmdir 远端路径 --recursive` |

## 输出格式

成功：

```json
{"ok": true, "data": {"count": 2, "root": "/team/docs", "path": "2026", "entries": [
  {"name": "报告.md", "path": "2026/报告.md", "is_dir": false, "size": 1024,
   "mtime": "2026-11-18T08:00:00Z", "etag": "abc"}
]}}
```

失败：

```json
{"ok": false, "error": {"code": "not_found", "message": "远端文件不存在",
 "hint": "先执行 dav ls 确认文件名（注意大小写）", "path": "2026/x.md"}}
```

读 `error.hint`，它通常直接给出下一步该做什么。退出码非 0 表示失败。

## 错误码对照

`error.code` 是稳定字符串，可以直接据此分支处理，不要靠 `message` 文本匹配。

| code | 含义 | 应对 |
|---|---|---|
| `no_active_user` | 有账号但已退出登录 | 用 `dav use <名字>` 激活，别让用户重新输密码 |
| `no_profile` | 本地一个账号都没有 | 让用户登录，不要自己试密码 |
| `profile_not_found` | 指定的账号名不存在 | `dav list` 看真实账号名，别猜 |
| `auth_failed` | 密码错/需应用专用密码 | 告知用户，**不要重试**（重试会触发账号锁定） |
| `forbidden` | 该账号无权限 | 换账号或换目录；不要反复重试 |
| `not_found` | 路径不存在 | 先 `dav ls` 看真实文件名 |
| `path_outside_base` | 越出工作根 | 见下面「边界规则」 |
| `dir_not_empty` | 目录非空 | 确认后再加 `--recursive` |
| `local_file_exists` | 本地/远端已有同名文件 | 确认后再加 `--force` |
| `local_file_missing` | 本地待上传的文件不存在 | 检查路径拼写 |
| `parent_missing` | 父目录不存在 | 先 `dav mkdir`，或去掉 `--no-mkdir` |
| `locked` | 文件被其他客户端锁住 | 稍后重试，不要强行覆盖 |
| `conflict` | 资源已被他人修改（ETag 不符） | 重新 `dav ls` 后再决定 |
| `quota_exceeded` | 空间不足 | 告知用户 |
| `too_large` | 文件或响应过大 | 拆分文件，或对子目录分批列举 |
| `not_supported` | 服务端不支持/拒绝了该方法（400、405），或地址不是 WebDAV 端点 | 确认地址是否为 WebDAV 端点；别原样重试 |
| `redirect` | 服务端要求跳转（常见 http→https、地址少结尾斜杠） | 用 `error.hint` 给出的地址重新 `login`，原样重试没有意义 |
| `server_error` | 服务端 5xx / 限流 | 可退避重试一次；持续失败告知用户 |
| `network_error` / `timeout` | 网络问题 | 可重试一次，仍失败则告知用户 |
| `tls_cert_invalid` | 证书问题 | 自签证书需登录时加 `--insecure` |
| `usage_error` | 参数写错了 | 按 `hint` 修正，这是你自己的问题，不要重试 |
| `internal_error` | 未分类的失败 | 加 `-v` 重跑一次拿到细节，再决定 |

退出码：`0` 成功，`1` 业务失败，`2` 参数错误（`usage_error`）。

## 账号状态（四个动作，别混淆）

| 动作 | 命令 | 效果 |
|---|---|---|
| 登录 | `dav login ...` | 保存凭证并**激活**该账号 |
| 切换 | `dav use <名字>` | 激活指定账号，**原账号自动退出登录态**；后续所有命令都用它 |
| 退出 | `dav logout` / `dav logout --all` | **只取消激活，凭证保留**；之后可 `dav use` 切回 |
| 删除 | `dav remove <名字>` | 真正删除账号和凭证，不可恢复 |

要点：

- **单账号登录模型**：同一时刻最多一个账号处于登录态。`use` 切到新账号时，旧账号立即自动退出，不会有两个同时激活。输出里的 `previous_deactivated` 字段就是刚退出的旧账号。
- **状态是锁定的**。`dav use <名字>` 之后，所有后续命令（含新进程、新终端）都只在该账号下执行，不会漂移到别的账号，也不会回落到上一个账号。
- **退出全部**：`dav logout --all` 明确退出所有账号的登录状态（效果同为清空激活）；`--all` 为 true 时输出里 `data.all=true`。退出后是「无账号状态」：`dav ls` 这类命令报 `no_active_user`，不会自动挑一个账号替代。
- **退出 ≠ 删除**。退出（含 `--all`）后账号仍在 `dav use` 列表里，凭证也还在，随时可以切回、不用重新输密码。只有 `dav remove` 才真正清除账号资料。
- 查看当前状态：`dav whoami`（未激活时也返回 `ok:true`，看 `data.active`）。
- 多会话并行时，各自 `export DAV_PROFILE=<名字>` 锁定，避免互相覆盖全局状态。

### 账号名怎么来的（同一地址多个用户）

不指定 `--name` 时，账号名按 **主机[_端口][-工作根] - 用户名** 自动生成，例如
`nas.example.com-alice`、`192.168.1.9_5000-bob`。规则：

- **同一地址、不同用户 → 一定是两个账号**，各自保留凭证，互不覆盖。这是硬要求：同一个网盘地址下
  `alice` 和 `bob` 的权限不同，覆盖等于丢账号。
- **同一地址、同一用户、不同工作根 → 也是两个账号**（可用于把同一网盘的两个目录当两个上下文）。
- **同一地址、同一用户、同一工作根重复登录 → 原地刷新凭证**，不会新增账号。哪怕当初是用
  `--name work` 起的名字，之后不带 `--name` 重登也会认出来并回填到 `work`。
- **名字冲突时自动避让**：基名被别的身份占用，就追加用户名；再冲突追加 `-2`、`-3`。
- **`--name` 是显式指令**：给定名字就覆盖同名账号，但结果里会返回 `"replaced": true` 和
  `"note"` 说明被覆盖的是谁。看到 `replaced: true` 要意识到有个旧账号没了。
- 排查现有账号：`dav use` 的每条都带 `server` / `root` / `user`，据此区分同主机的多个账号。

### `dav list` 与 `dav use` 输出怎么看

**`dav list`** 专门用来「看一眼有哪些账号、现在是哪个」，不联网、不切换、不改状态。
零账号时也返回 `ok:true` + `accounts: []`（列账号这个动作本身成功了，不是错误）。
它和 `dav use`（不带参数）返回的账号数据完全一致，AI 在只想读、不想动的时候优先用 `list`。

> 注意区别：`dav list` 列的是**本地账号**，`dav ls` 列的是**远端目录**。别用错。

`dav use` 不带参数时返回全部账号。`data.login_status` 直接给出当前登录的账号名；**没有任何账号登录时是 `无`**（零账号、或执行过 logout 后都是 `无`）。`data.active` 则是账号名 / `null`，两者含义一致、字段形态不同，按需要取用。每条账号：

| 字段 | 含义 |
|---|---|
| `name` | 账号名，`dav use <name>` 用它切换 |
| `server` | 服务器地址 |
| `root` | 工作根（所有相对路径相对它） |
| `user` | 用户名；bearer 认证时为空 |
| `auth` | `basic` 或 `bearer` |
| `active` | 是否当前激活（整个列表里恰好一条为 `true`） |
| `label` | 人类可读标识，形如 `alice@nas:5000/dav/team` |
| `credential_stored` | 本地是否保存了凭证 |

**判断该切哪个，看 `label` 最快**：同一台服务器上 `alice@nas` 和 `bob@nas` 是不同的人，
`alice@nas` 和 `alice@nas/team` 是同一个人的两个目录。`message` 里也会写明当前账号的 label 和工作根。

未激活时 `dav whoami` 除了 `accounts` 名字列表，还给 `account_details`（名字 → `alice@nas 工作根 /team`），
可以直接拿去 `dav use`。

## 边界规则（重要）

所有路径都相对 `data.root`，**不能越过工作根**：

- `dav rm ../../other/x.md` → 报 `path_outside_base`，这是保护，不是 bug。
- 确实需要访问根外：加 `--allow-outside`，或先用 `dav base ..` 把工作根上移。
- 工作根自身不能被 `rm` / `rmdir` 删除。

## 操作规范

1. **改之前先看。** 删除、覆盖前先 `dav ls` 确认目标存在且是预期那个。
2. **不要猜路径。** 文件名大小写、空格、中文都可能与你设想的不同，以 `ls` 返回的 `path` 字段为准。
3. **文本内容优先用 stdin。** 不需要先写临时文件：

   ```bash
   dav up - 2026/摘要.md <<'EOF'
   # 今日摘要
   ...
   EOF
   ```

4. **大文件不要 `get -o -`。** 会把二进制内容灌进上下文。先 `dav ls` 看 `size`，超过 1 MB 就下载到文件再由用户处理。
5. **目录删除要显式。** 非空目录必须加 `--recursive`，删除前把 `children` 数量告诉用户。
6. **不确定就 `--dry-run`。** `rm` / `rmdir` / `up` 都支持，先演练再执行。
7. **上传后看 `size_mismatch`。** 出现 `"size_mismatch": true` 表示服务端记录的大小与本地不一致
   （常见于反向代理/网盘的单文件上限静默截断）。这不是成功，应告知用户并用 `dav get` 校验或重传。
8. **路径里的空格要加引号。** `dav ls "2026 报告"`；一条命令只接一个路径，
   多给了会直接报 `usage_error`，不会被悄悄忽略。

## 典型场景

**读取网盘上的一份文档**

```bash
dav ls 2026/
dav get 2026/周报.md -o -
```

**把生成的内容存到网盘**

```bash
dav mkdir 2026/11
dav up - 2026/11/总结.md <<'EOF'
...内容...
EOF
```

**清理旧文件**

```bash
dav ls 2026/临时/
dav rm 2026/临时/草稿.md
dav rmdir 2026/临时/ --recursive
```

**换个账号/目录**

```bash
dav list              # 只想看：有哪些账号、当前是哪个（不动状态）
dav use               # 同上，输出一致；习惯用法
dav use work          # 切到 work（之后一条条命令都在 work 上）
dav base 2026         # 把工作根切到 2026 子目录
dav base ..           # 回到上一层
```

**暂时不用了，但想保留账号**

```bash
dav logout            # 退出，凭证保留
dav use work          # 想用时切回来，不用重新输密码
dav remove work       # 真不要了才删
```
