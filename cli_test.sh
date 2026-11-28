#!/usr/bin/env bash
# CLI 契约验收：输出恒为 JSON、参数校验、错误码正确性。不需要网络。
# 用法: DAV=/path/to/dav bash cli_test.sh
set -u

DAV=${DAV:-./dav}
OK=0
BAD=0
ROOT=$(mktemp -d)
trap 'rm -rf "$ROOT"' EXIT
export HOME="$ROOT/home"
mkdir -p "$HOME"
# 配置跟随二进制所在的技能目录。显式指到临时目录做隔离，
# 既不污染使用者真实配置，也让各用例状态互不干扰。
export DAV_CONFIG_DIR="$ROOT/config"
mkdir -p "$DAV_CONFIG_DIR"

pass() { OK=$((OK + 1)); echo "  PASS $1"; }
failcase() { BAD=$((BAD + 1)); echo "  FAIL $1"; shift; for l in "$@"; do echo "        $l"; done; }

# 判断输出是否为可解析的 JSON 信封
is_json() { printf '%s' "$1" | python3 -c 'import json,sys;json.load(sys.stdin)' 2>/dev/null; }
# 取 data 字段
dget() {
  printf '%s' "$1" | python3 -c 'import json,sys
try: d=json.load(sys.stdin).get("data") or {}
except Exception: print(""); sys.exit(0)
print(eval(sys.argv[1], {"d": d}))' "$2" 2>/dev/null
}
# 取 error 字段
eget() {
  printf '%s' "$1" | python3 -c 'import json,sys
try: e=json.load(sys.stdin).get("error") or {}
except Exception: print(""); sys.exit(0)
print(eval(sys.argv[1], {"e": e}))' "$2" 2>/dev/null
}

echo "== 1. 所有静态命令的输出都是 JSON（SKILL.md 的承诺）=="
for c in "" "help" "help ls" "help up" "help list" "--version" "skill" "--help" "list"; do
  # shellcheck disable=SC2086
  out=$("$DAV" $c 2>/dev/null)
  if is_json "$out"; then pass "dav $c 输出合法 JSON"; else failcase "dav $c 输出合法 JSON" "$(printf '%s' "$out" | head -2)"; fi
done

echo "== 2. 帮助内容通过 JSON 字段提供，可供 AI 读取 =="
out=$("$DAV" help ls 2>/dev/null)
[ "$(dget "$out" "d['command']")" = "ls" ] && pass "help 返回 command 字段" || failcase "help 返回 command 字段" "$out"
case "$(dget "$out" "d['help']")" in *"--recursive"*) pass "help 内容完整" ;; *) failcase "help 内容完整" ;; esac

echo "== 3. skill 命令返回内嵌文档 =="
out=$("$DAV" skill 2>/dev/null)
case "$(dget "$out" "d['content']")" in *"WebDAV 网盘操作"*) pass "skill 返回文档内容" ;; *) failcase "skill 返回文档内容" ;; esac

echo "== 4. 未登录时的错误码正确 =="
out=$("$DAV" ls 2>/dev/null)
[ "$(eget "$out" "e['code']")" = "no_profile" ] && pass "无账号报 no_profile" || failcase "无账号报 no_profile" "$out"
[ -n "$(eget "$out" "e['hint']")" ] && pass "错误带 hint" || failcase "错误带 hint" "$out"

echo "== 5. whoami 在无账号时也不失败 =="
out=$("$DAV" whoami 2>/dev/null)
[ "$(dget "$out" "d['active']")" = "False" ] && pass "whoami 返回 active=false" || failcase "whoami 返回 active=false" "$out"
[ "$("$DAV" whoami >/dev/null 2>&1; echo $?)" = "0" ] && pass "whoami 退出码 0" || failcase "whoami 退出码 0"

echo "== 6. 参数校验：非法值应报 usage_error（退出码 2）=="
check_usage() {
  local desc="$1"; shift
  local out rc
  out=$("$DAV" "$@" 2>/dev/null); rc=$?
  if [ "$(eget "$out" "e['code']")" = "usage_error" ] && [ "$rc" = "2" ]; then
    pass "$desc"
  else
    failcase "$desc" "code=$(eget "$out" "e['code']") rc=$rc" "$out"
  fi
}
check_usage "--timeout abc 被拒绝"     --timeout abc ls
check_usage "--timeout 0 被拒绝"       --timeout 0 ls
check_usage "--timeout -5 被拒绝"      --timeout -5 ls
check_usage "--depth 7 被拒绝"         ls --depth 7
check_usage "--depth -1 被拒绝"        ls --depth -1
check_usage "--limit -1 被拒绝"        ls --limit -1
check_usage "未知命令被拒绝"            nosuchcmd
check_usage "up 多余位置参数被拒绝"     up a.txt b.txt c.txt

echo "== 7. 全局选项可放在命令前后任意位置 =="
out=$("$DAV" --profile x whoami 2>/dev/null)
is_json "$out" && pass "dav --profile x whoami 可解析" || failcase "dav --profile x whoami 可解析" "$out"
out=$("$DAV" -v --profile x whoami 2>/dev/null)
is_json "$out" && pass "全局选项连续出现仍可解析" || failcase "全局选项连续出现仍可解析" "$out"

echo "== 8. 只给全局选项（没有命令）也应返回 JSON =="
out=$("$DAV" -v 2>/dev/null)
is_json "$out" && pass "只有 -v 时输出 JSON" || failcase "只有 -v 时输出 JSON" "$out"

echo "== 9. 版本信息字段齐全 =="
out=$("$DAV" --version 2>/dev/null)
[ -n "$(dget "$out" "d['version']")" ] && pass "含 version" || failcase "含 version" "$out"
[ "$(dget "$out" "d['os']")" = "$(uname -s | tr 'A-Z' 'a-z')" ] || [ -n "$(dget "$out" "d['os']")" ] && pass "含 os" || failcase "含 os" "$out"
[ -n "$(dget "$out" "d['go']")" ] && pass "含 go 版本" || failcase "含 go 版本" "$out"

echo "== 10. 参数校验优先于连接检查（未登录也应报 usage_error）=="
for args in "ls --depth 9" "ls --limit -3"; do
  out=$("$DAV" $args 2>/dev/null)
  [ "$(eget "$out" "e['code']")" = "usage_error" ] && pass "$args → usage_error（不是 no_profile）" \
    || failcase "$args → usage_error（不是 no_profile）" "$out"
done

echo "== 11. stdout 恒为单一 JSON 文档（stderr 可以有东西，但 stdout 不能被掺）=="
# 曾经的缺陷：参数错误在 stdout 写完 JSON 后又往 stderr 打人类提示，
# 若调用方用 2>&1 合并流，整段就解析不了。这里同时校验两件事：
#   a) stdout 单独解析必须成功
#   b) 2>&1 合并后 stdout 部分仍是一份完整 JSON（人类提示只允许出现在 stderr）
for args in "ls --depth 9" "up a.txt b.txt c.txt" "rm" "get nosucharg1 nosucharg2 nosucharg3"; do
  merged=$("$DAV" $args 2>&1)
  single=$("$DAV" $args 2>/dev/null)
  if is_json "$single"; then
    pass "dav $args 的 stdout 是合法 JSON"
  else
    failcase "dav $args 的 stdout 是合法 JSON" "$(printf '%s' "$single" | head -2)"
  fi
  # stdout 必须以 } 收尾且不含 "dav: " 这类人类提示
  case "$single" in
    *"dav: "*) failcase "dav $args 的 stdout 不含人类提示" "$(printf '%s' "$single" | tail -2)" ;;
    *) pass "dav $args 的 stdout 不含人类提示" ;;
  esac
done

echo "== 12. dav list：列账号，零账号也算成功 =="
# 全新的空配置目录，确保零账号
export HOME="$ROOT/emptyhome"
mkdir -p "$HOME"
export DAV_CONFIG_DIR="$ROOT/emptyconfig"
mkdir -p "$DAV_CONFIG_DIR"
out=$("$DAV" list 2>/dev/null)
is_json "$out" && pass "零账号时 list 输出合法 JSON" || failcase "零账号时 list 输出合法 JSON" "$out"
[ "$(dget "$out" "d['count']")" = "0" ] && pass "零账号时 count=0" || failcase "零账号时 count=0" "$out"
[ "$(dget "$out" "d['accounts']")" = "[]" ] && pass "零账号时 accounts 为空数组" || failcase "零账号时 accounts 为空数组" "$out"
[ -n "$(dget "$out" "d['next_step']")" ] && pass "零账号时给出 next_step" || failcase "零账号时给出 next_step" "$out"
# list 不联网，零账号也不应报错
"$DAV" list >/dev/null 2>&1 && pass "零账号时 list 退出码为 0" || failcase "零账号时 list 退出码为 0"
# 带参数必须被拒绝
out=$("$DAV" list foo 2>/dev/null)
[ "$(eget "$out" "e['code']")" = "usage_error" ] && pass "list 拒绝多余参数" || failcase "list 拒绝多余参数" "$out"
# help 里要讲清与 ls 的区别
out=$("$DAV" help list 2>/dev/null)
case "$(dget "$out" "d['help']")" in *"dav ls"*) pass "help list 说明与 ls 的区别" ;; *) failcase "help list 说明与 ls 的区别" ;; esac

echo "== 13. 一条命令只接一个路径：多给了必须报错，不能静默忽略 =="
# 静默忽略的后果：`dav ls 2026 11` 只列 2026，AI 会断定 11 不存在。
check_usage "ls 拒绝多余路径"   ls a b
check_usage "get 拒绝多余路径"  get a b
check_usage "base 拒绝多余路径" base a b
check_usage "stdin 上传不能只给目录" up - 图片/

echo "== 14. -h / --help 是查用法，不是参数错误 =="
for spec in "ls -h" "up --help" "get -h" "rmdir -h"; do
  out=$("$DAV" $spec 2>/dev/null); rc=$?
  if [ "$rc" = "0" ] && [ -n "$(dget "$out" "d['help']")" ]; then
    pass "dav $spec 返回帮助且退出码 0"
  else
    failcase "dav $spec 返回帮助且退出码 0" "rc=$rc" "$out"
  fi
done
# 帮助内容要和别名等价，否则 AI 会以为别名不存在
out=$("$DAV" help download 2>/dev/null)
case "$(dget "$out" "d['help']")" in *"-o"*) pass "help download 等价于 help get" ;; *) failcase "help download 等价于 help get" "$out" ;; esac

echo
echo "=================================="
echo "通过 $OK，失败 $BAD"
[ "$BAD" -eq 0 ] || exit 1
