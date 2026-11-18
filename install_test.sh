#!/usr/bin/env bash
# 安装/卸载行为验收：不依赖任何网络与 WebDAV 服务端。
# 用法: DAV=/path/to/dav bash install_test.sh
set -u

DAV=${DAV:-./dav}
OK=0
BAD=0
ROOT=$(mktemp -d)
trap 'rm -rf "$ROOT"' EXIT

pass() { OK=$((OK + 1)); echo "  PASS $1"; }
# 版本号从二进制自身读取，避免每次发版都要改测试
VER=$("$DAV" --version 2>/dev/null | sed -n 's/.*"version": "\([^"]*\)".*/\1/p' | head -1)
failcase() { BAD=$((BAD + 1)); echo "  FAIL $1"; shift; for l in "$@"; do echo "        $l"; done; }

# 每个用例用独立的 HOME，避免互相污染
newhome() { local h; h="$ROOT/h$RANDOM$RANDOM"; mkdir -p "$h"; echo "$h"; }

# 从信封里取字段：json_get <json> <python 表达式，变量名 d 指 data>
json_get() {
  printf '%s' "$1" | python3 -c 'import json,sys
try:
    d=json.load(sys.stdin).get("data") or {}
except Exception:
    print(""); sys.exit(0)
print(eval(sys.argv[1], {"d": d}))' "$2" 2>/dev/null
}

# 取错误对象里的字段：err_get <json> <表达式，变量名 e 指 error>
err_get() {
  printf '%s' "$1" | python3 -c 'import json,sys
try:
    e=json.load(sys.stdin).get("error") or {}
except Exception:
    print(""); sys.exit(0)
print(eval(sys.argv[1], {"e": e}))' "$2" 2>/dev/null
}

# has <文本> <子串>
has() { case "$1" in *"$2"*) return 0 ;; *) return 1 ;; esac; }

# 不指定路径时把 PATH 里的用户级 bin 固定到 $H/.local/bin，保证用例可预期
binpath() { echo "$1/.local/bin:$PATH"; }

echo "== 1. 不指定目录：报错并列出候选，不擅自安装"
H=$(newhome)
out=$(HOME="$H" PATH="$(binpath "$H")" "$DAV" install 2>/dev/null)
[ "$(err_get "$out" "e.get('code')")" = "usage_error" ] && pass "返回 usage_error" || failcase "返回 usage_error" "$out"
has "$out" "未指定技能安装目录" && pass "错误说明清楚" || failcase "错误说明清楚" "$out"
has "$out" "candidates" && pass "给出候选目录" || failcase "给出候选目录" "$out"
[ ! -e "$H/.local/bin/dav" ] && pass "未创建任何文件" || failcase "未创建任何文件"
[ ! -e "$H/.dav" ] && pass "未私自创建 .dav" || failcase "未私自创建 .dav"

echo "== 2. 探测已有 agent 技能目录并列为候选"
H=$(newhome)
mkdir -p "$H/.someagent/skills" "$H/.another/skills"
out=$(HOME="$H" "$DAV" install 2>/dev/null)
has "$out" ".someagent/skills/webdav" && pass "候选中含探测到的目录 A" || failcase "候选中含探测到的目录 A" "$out"
has "$out" ".another/skills/webdav" && pass "候选中含探测到的目录 B" || failcase "候选中含探测到的目录 B" "$out"

echo "== 3. dry-run 不落盘"
H=$(newhome)
SD="$H/.myagent/skills/webdav"
out=$(HOME="$H" PATH="$(binpath "$H")" "$DAV" install --skill-dir "$SD" --dry-run 2>/dev/null)
[ "$(json_get "$out" "d['version']")" = "$VER" ] && pass "dry-run 返回版本信息" || failcase "dry-run 返回版本信息" "$out"
[ ! -e "$SD" ] && pass "dry-run 未创建目录" || failcase "dry-run 未创建目录"
[ ! -e "$H/.local/bin/dav" ] && pass "dry-run 未创建命令入口" || failcase "dry-run 未创建命令入口"

echo "== 4. 装到任意 agent 目录：二进制与 SKILL.md 同目录"
out=$(HOME="$H" PATH="$(binpath "$H")" "$DAV" install --skill-dir "$SD" 2>/dev/null)
[ -x "$SD/dav" ] && pass "二进制落在技能目录且可执行" || failcase "二进制落在技能目录且可执行" "$out"
[ -f "$SD/SKILL.md" ] && pass "SKILL.md 与二进制同目录" || failcase "SKILL.md 与二进制同目录" "$out"
files=$(ls -A "$SD" | LC_ALL=C sort | tr '\n' ' ')
[ "$files" = "SKILL.md dav " ] && pass "目录内只有这两个文件" || failcase "目录内只有这两个文件" "[$files]"
[ "$(stat -c %a "$SD/dav")" = "755" ] && pass "二进制权限 0755" || failcase "二进制权限 0755" "$(stat -c %a "$SD/dav")"
[ "$(stat -c %a "$SD/SKILL.md")" = "644" ] && pass "SKILL.md 权限 0644" || failcase "SKILL.md 权限 0644" "$(stat -c %a "$SD/SKILL.md")"
"$SD/dav" skill | python3 -c 'import json,sys;sys.stdout.write(json.load(sys.stdin)["data"]["content"])' > "$ROOT/embedded.md" 2>/dev/null
cmp -s "$ROOT/embedded.md" "$SD/SKILL.md" && pass "SKILL.md 与二进制内嵌内容一致" || failcase "SKILL.md 与二进制内嵌内容一致"
[ "$(json_get "$out" "d['verified']")" = "True" ] && pass "安装后自检通过" || failcase "安装后自检通过" "$out"
[ "$(json_get "$out" "d['binary']")" = "$SD/dav" ] && pass "输出报告真实安装位置" || failcase "输出报告真实安装位置" "$out"
[ "$(json_get "$out" "d['path_updated']")" = "False" ] && pass "未修改任何 PATH" || failcase "未修改任何 PATH" "$out"
# 技能目录内必须有一个叫 dav 的可调用入口，AI 才能不依赖 PATH 直接用本目录这份
[ "$(json_get "$out" "d['skill_entry']")" = "$SD/dav" ] && pass "报告技能目录内入口" || failcase "报告技能目录内入口" "$out"
SKILL_DIR="$SD" env -i PATH=/usr/bin:/bin "$SD/dav" --version >/dev/null 2>&1
[ $? -eq 0 ] && pass "目录内入口在空 PATH 下可执行" || failcase "目录内入口在空 PATH 下可执行"
[ "$(env -i PATH=/usr/bin:/bin "$SD/dav" --version | grep -c "$VER")" = "1" ] && pass "目录内入口版本正确" \
  || failcase "目录内入口版本正确"

echo "== 5. 技能目录可任意：不同 agent 目录并存互不影响"
H2=$(newhome)
SD_A="$H2/agentA/skills/webdav"
SD_B="$H2/agentB/skills/webdav"
HOME="$H2" "$DAV" install --skill-dir "$SD_A" --no-path >/dev/null 2>&1
HOME="$H2" "$DAV" install --skill-dir "$SD_B" --no-path >/dev/null 2>&1
{ [ -x "$SD_A/dav" ] && [ -x "$SD_B/dav" ]; } && pass "两套技能目录独立共存" || failcase "两套技能目录独立共存"
[ "$("$SD_A/dav" --version | grep -c "$VER")" = "1" ] && pass "A 可运行" || failcase "A 可运行"
[ "$("$SD_B/dav" --version | grep -c "$VER")" = "1" ] && pass "B 可运行" || failcase "B 可运行"

echo "== 6. 命令入口：用户级 bin 中的符号链接"
[ -L "$H/.local/bin/dav" ] && pass "命令入口是符号链接" || failcase "命令入口是符号链接"
[ "$(readlink "$H/.local/bin/dav")" = "$SD/dav" ] && pass "链接指向技能目录内二进制" || failcase "链接指向技能目录内二进制"
HOME="$H" PATH="$(binpath "$H")" dav whoami >/dev/null 2>&1
[ $? -eq 0 ] && pass "通过命令入口可执行" || failcase "通过命令入口可执行"

echo "== 7. --no-path / DAV_BIN_DIR=- / --bin-dir"
H3=$(newhome)
HOME="$H3" PATH="$(binpath "$H3")" "$DAV" install --skill-dir "$H3/a/skills/webdav" --no-path >/dev/null 2>&1
[ -x "$H3/a/skills/webdav/dav" ] && pass "--no-path 仍安装二进制" || failcase "--no-path 仍安装二进制"
[ ! -e "$H3/.local/bin" ] && pass "--no-path 未创建用户 bin" || failcase "--no-path 未创建用户 bin"
H4=$(newhome)
HOME="$H4" PATH="$(binpath "$H4")" DAV_BIN_DIR=- "$DAV" install --skill-dir "$H4/a/skills/webdav" >/dev/null 2>&1
[ ! -e "$H4/.local/bin" ] && pass "DAV_BIN_DIR=- 等价于 --no-path" || failcase "DAV_BIN_DIR=- 等价于 --no-path"
H5=$(newhome)
mkdir -p "$H5/mytools"
out=$(HOME="$H5" PATH="$(binpath "$H5")" "$DAV" install --skill-dir "$H5/a/skills/webdav" --bin-dir "$H5/mytools" 2>/dev/null)
[ -L "$H5/mytools/dav" ] && pass "--bin-dir 生效" || failcase "--bin-dir 生效" "$out"
[ ! -e "$H5/.local/bin/dav" ] && pass "--bin-dir 时不写默认位置" || failcase "--bin-dir 时不写默认位置"

echo "== 8. 重复安装（升级路径）：不产生副本"
before=$(ls -A "$SD" | wc -l)
out=$(HOME="$H" PATH="$(binpath "$H")" "$DAV" install --skill-dir "$SD" 2>/dev/null)
after=$(ls -A "$SD" | wc -l)
[ "$before" = "$after" ] && pass "重复安装文件数不变" || failcase "重复安装文件数不变" "$before -> $after"
has "$out" "已覆盖二进制" && pass "重复安装覆盖而非新增" || failcase "重复安装覆盖而非新增" "$out"
[ -L "$H/.local/bin/dav" ] && pass "重复安装后链接仍是链接" || failcase "重复安装后链接仍是链接"

echo "== 9. 从技能目录内自装（同一文件不复制）"
out=$(HOME="$H" PATH="$(binpath "$H")" "$SD/dav" install --skill-dir "$SD" 2>/dev/null)
has "$out" "跳过复制" && pass "同文件时跳过复制" || failcase "同文件时跳过复制" "$out"
has "$out" "命令入口已存在" && pass "链接已正确时不重复创建" || failcase "链接已正确时不重复创建" "$out"

echo "== 10. 覆盖别家装过的 SKILL.md 时如实提示"
H6=$(newhome)
mkdir -p "$H6/a/skills/webdav"
echo "# 别的工具装过的旧版本" > "$H6/a/skills/webdav/SKILL.md"
out=$(HOME="$H6" "$DAV" install --skill-dir "$H6/a/skills/webdav" --no-path 2>/dev/null)
has "$out" "已覆盖原有的 SKILL.md" && pass "提示发生了覆盖" || failcase "提示发生了覆盖" "$out"
has "$(cat "$H6/a/skills/webdav/SKILL.md")" "WebDAV 网盘操作" \
  && pass "内容已更新为当前版本" || failcase "内容已更新为当前版本"

echo "== 11. 卸载：删技能文件、保账号配置"
mkdir -p "$H/.config/dav"
printf '%s' '{"current":"x","profiles":{"x":{"url":"http://h/","root":"/","auth":"basic"}}}' > "$H/.config/dav/config.json"
out=$(HOME="$H" PATH="$(binpath "$H")" "$SD/dav" uninstall --skill-dir "$SD" 2>/dev/null)
{ [ ! -e "$SD/dav" ] && [ ! -e "$SD/SKILL.md" ]; } && pass "二进制与 SKILL.md 已删除" || failcase "二进制与 SKILL.md 已删除" "$out"
[ ! -e "$H/.local/bin/dav" ] && pass "命令入口已清理" || failcase "命令入口已清理" "$out"
[ -f "$H/.config/dav/config.json" ] && pass "账号配置保留" || failcase "账号配置保留"
[ ! -e "$SD" ] && pass "空目录已移除" || failcase "空目录已移除" "$(ls -A "$SD" 2>/dev/null)"
[ "$(json_get "$out" "d['config_kept']")" = "True" ] && pass "输出标明配置保留" || failcase "输出标明配置保留" "$out"

echo "== 12. 卸载幂等 + 不误删别处"
out=$(HOME="$H" PATH="$(binpath "$H")" "$DAV" uninstall --skill-dir "$SD" 2>/dev/null)
has "$out" '"ok": true' && pass "重复卸载返回 ok" || failcase "重复卸载返回 ok" "$out"
[ -x "$SD_A/dav" ] && pass "另一个 agent 的安装未受影响" || failcase "另一个 agent 的安装未受影响"

echo "== 13. --purge 连配置一起删"
H7=$(newhome)
HOME="$H7" "$DAV" install --skill-dir "$H7/a/skills/webdav" --no-path >/dev/null 2>&1
mkdir -p "$H7/.config/dav" && printf '%s' '{"profiles":{}}' > "$H7/.config/dav/config.json"
out=$(HOME="$H7" "$H7/a/skills/webdav/dav" uninstall --purge --skill-dir "$H7/a/skills/webdav" 2>/dev/null)
[ ! -e "$H7/.config/dav" ] && pass "--purge 删除配置目录" || failcase "--purge 删除配置目录" "$out"
[ "$(json_get "$out" "d['config_removed']")" = "True" ] && pass "输出标明配置已删" || failcase "输出标明配置已删" "$out"

echo "== 14. 目录守卫"
H8=$(newhome)
out=$(HOME="$H8" "$DAV" install --skill-dir "$H8" 2>/dev/null)
has "$out" '"code": "usage_error"' && pass "拒绝装到用户主目录" || failcase "拒绝装到用户主目录" "$out"
out=$(HOME="$H8" "$DAV" install --skill-dir "/" 2>/dev/null)
has "$out" '"code": "usage_error"' && pass "拒绝装到根目录" || failcase "拒绝装到根目录" "$out"
[ -z "$(ls -A "$H8")" ] && pass "被拒后未留下任何文件" || failcase "被拒后未留下任何文件" "$(ls -A "$H8")"

echo "== 15. 含空格路径与 ~ 展开"
H9=$(newhome)
out=$(HOME="$H9" PATH="$(binpath "$H9")" "$DAV" install --skill-dir "~/my skills/web dav" 2>/dev/null)
{ [ -x "$H9/my skills/web dav/dav" ] && [ -f "$H9/my skills/web dav/SKILL.md" ]; } && pass "空格路径安装成功" \
  || failcase "空格路径安装成功" "$out"
[ "$(readlink "$H9/.local/bin/dav")" = "$H9/my skills/web dav/dav" ] && pass "空格路径链接正确" \
  || failcase "空格路径链接正确" "$(readlink "$H9/.local/bin/dav" 2>/dev/null)"
HOME="$H9" PATH="$(binpath "$H9")" "$DAV" uninstall --skill-dir "~/my skills/web dav" >/dev/null 2>&1

echo "== 16. DAV_SKILL_DIR 环境变量"
H10=$(newhome)
out=$(HOME="$H10" DAV_SKILL_DIR="$H10/custom/dir" "$DAV" install --no-path 2>/dev/null)
[ -x "$H10/custom/dir/dav" ] && pass "环境变量生效" || failcase "环境变量生效" "$out"
has "$(json_get "$out" "d['skill_dir']")" "custom/dir" && pass "输出报告自定义目录" || failcase "输出报告自定义目录" "$out"
HOME="$H10" DAV_SKILL_DIR="$H10/custom/dir" "$DAV" uninstall >/dev/null 2>&1

echo "== 17. 目标路径被文件占用时报错可读"
H11=$(newhome)
: > "$H11/blocker"
out=$(HOME="$H11" "$DAV" install --skill-dir "$H11/blocker/webdav" 2>/dev/null)
has "$out" '"ok": false' && pass "失败时返回结构化错误" || failcase "失败时返回结构化错误" "$out"
has "$out" '"hint"' && pass "错误带可执行建议" || failcase "错误带可执行建议" "$out"
[ "$(json_get "$out" "d['version']")" = "" ] && pass "失败时不误报成功" || failcase "失败时不误报成功" "$out"

echo "== 18. 旧版布局（二进制在 ~/.local/bin）平滑升级"
H12=$(newhome)
mkdir -p "$H12/.local/bin"
cp "$DAV" "$H12/.local/bin/dav"
out=$(HOME="$H12" PATH="$(binpath "$H12")" "$H12/.local/bin/dav" install --skill-dir "$H12/a/skills/webdav" 2>/dev/null)
[ -L "$H12/.local/bin/dav" ] && pass "旧文件已替换为链接" || failcase "旧文件已替换为链接" "$out"
[ -f "$H12/.local/bin/dav.bak" ] && pass "旧文件已备份" || failcase "旧文件已备份" "$(ls -A "$H12/.local/bin")"
[ -x "$H12/a/skills/webdav/dav" ] && pass "新版装到技能目录" || failcase "新版装到技能目录" "$out"
has "$out" "已用命令入口替换同名旧文件" && pass "输出说明替换行为" || failcase "输出说明替换行为" "$out"

echo "== 19. 卸载不会误删目录里的其他文件"
H13=$(newhome)
SD13="$H13/a/skills/webdav"
HOME="$H13" "$DAV" install --skill-dir "$SD13" --no-path >/dev/null 2>&1
: > "$SD13/用户自己的笔记.md"
out=$(HOME="$H13" "$SD13/dav" uninstall --skill-dir "$SD13" 2>/dev/null)
[ -f "$SD13/用户自己的笔记.md" ] && pass "保留用户自有文件" || failcase "保留用户自有文件" "$out"
[ ! -e "$SD13/dav" ] && pass "技能文件已删" || failcase "技能文件已删" "$out"
[ -d "$SD13" ] && pass "非空目录未被强删" || failcase "非空目录未被强删" "$out"

echo "== 20. skill_dir 是符号链接时卸载不毁链接 =="
H14=$(newhome)
mkdir -p "$H14/real"
ln -s "$H14/real" "$H14/link"
HOME="$H14" "$DAV" install --skill-dir "$H14/link" --no-path >/dev/null 2>&1
out=$(HOME="$H14" "$DAV" uninstall --skill-dir "$H14/link" 2>/dev/null)
[ -L "$H14/link" ] && pass "符号链接本身被保留" || failcase "符号链接本身被保留" "$out"
[ -z "$(ls -A "$H14/real")" ] && pass "链接指向的目录内容已清空" || failcase "链接指向的目录内容已清空" "$(ls -A "$H14/real")"
[ "$(json_get "$out" "d['dir_removed']")" = "False" ] && pass "如实报告目录未删除" || failcase "如实报告目录未删除" "$out"

echo
echo "=================================="
echo "通过 $OK，失败 $BAD"
[ "$BAD" -eq 0 ] || exit 1
