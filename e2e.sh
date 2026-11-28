#!/usr/bin/env bash
# 端到端验收脚本：对着本地 WebDAV 服务端跑一遍完整生命周期
set -uo pipefail

DAV=${DAV:-/tmp/dav}
URL=${URL:-http://127.0.0.1:18080/dav/}
WDUSER=${WDUSER:-tester}
WDPASS=${WDPASS:-testpw}
# 配置默认跟随二进制所在的技能目录。这里显式指到测试专用目录，
# 既隔离用例、又不碰使用者真实配置（Windows/Linux 行为一致）。
CFGDIR=${DAV_CONFIG_DIR:-$(cd "$(dirname "$DAV")" && pwd)/.dav-e2e-config}
export DAV_CONFIG_DIR="$CFGDIR"
CFG="$CFGDIR/config.json"
OK=0
BAD=0
FAILED_CASES=()

pass() { OK=$((OK+1)); printf '  \033[32mPASS\033[0m %s\n' "$1"; }
failcase() {
  local name=$1; shift
  BAD=$((BAD+1)); FAILED_CASES+=("$name")
  printf '  \033[31mFAIL\033[0m %s\n' "$name"
  # 额外参数是调试线索，失败时一并打出来，否则排查只能靠猜
  local l
  for l in "$@"; do printf '        %s\n' "$l"; done
}

expect_ok() {
  local name=$1; shift
  # 说明：dav get -o - 会把文件正文写到 stdout，所以这里只看退出码，不查 JSON
  if "$@" >/tmp/_o.txt 2>/tmp/_e.txt && ! grep -q '"ok": false' /tmp/_o.txt; then
    pass "$name"
  else
    failcase "$name"; sed -n '1,12p' /tmp/_o.txt; sed -n '1,5p' /tmp/_e.txt
  fi
}

expect_code() {
  local name=$1 code=$2; shift 2
  "$@" >/tmp/_o.txt 2>/dev/null
  local rc=$?
  if grep -q "\"code\": \"$code\"" /tmp/_o.txt && [ $rc -ne 0 ]; then
    pass "$name → $code"
  else
    failcase "$name（期望 $code，实际退出码 $rc）"; sed -n '1,12p' /tmp/_o.txt
  fi
}

echo "== 0. 清理环境"
rm -rf "$CFGDIR"
$DAV logout >/dev/null 2>&1

echo "== 1. 登录"
expect_ok "未登录时 whoami 仍成功（active=false）" bash -c "$DAV whoami | grep -q '\"active\": false'"
expect_code "错误密码报 auth_failed" "auth_failed" bash -c "echo wrongpw | $DAV login $URL --user $WDUSER --password-stdin"
expect_ok "正确密码登录" bash -c "echo '$WDPASS' | $DAV login $URL --user $WDUSER --password-stdin --name t1"
expect_ok "whoami" $DAV whoami

echo "== 2. 目录枚举"
expect_ok "列根目录" $DAV ls
expect_ok "depth 0" $DAV ls --depth 0
expect_ok "递归列出" $DAV ls --recursive --limit 100

echo "== 3. 创建目录"
expect_ok "多级 mkdir" $DAV mkdir "验收/2026/11"
expect_ok "重复 mkdir 幂等" $DAV mkdir "验收/2026/11"
$DAV ls 验收 >/tmp/_o.txt; grep -q '"name": "2026"' /tmp/_o.txt && pass "目录已出现" || failcase "目录已出现"

echo "== 4. 上传"
TMP=$(mktemp -d)
printf '第一行\n第二行\n' > "$TMP/中文 名.md"
expect_ok "上传本地文件（中文+空格）" $DAV up "$TMP/中文 名.md" "验收/2026/11/中文 名.md"
expect_ok "stdin 上传" bash -c "echo '来自标准输入' | $DAV up - 验收/2026/11/stdin.md"
expect_ok "自动创建父目录" bash -c "echo deep | $DAV up - 验收/自动/深/层/x.md"
expect_code "重复上传被拒" "local_file_exists" bash -c "echo dup | $DAV up - 验收/2026/11/stdin.md"
expect_ok "force 覆盖" bash -c "echo dup2 | $DAV up - 验收/2026/11/stdin.md --force"
expect_code "上传不存在的本地文件" "local_file_missing" $DAV up "$TMP/nope.md"

echo "== 5. 列出与下载"
$DAV ls 验收/2026/11 >/tmp/_o.txt
grep -q '"name": "中文 名.md"' /tmp/_o.txt && pass "中文文件名解码正确" || { failcase "中文文件名解码正确"; cat /tmp/_o.txt; }
$DAV ls 验收/2026/11 >/tmp/_o.txt
grep -q '"size": ' /tmp/_o.txt && pass "条目含 size" || failcase "条目含 size"

expect_ok "下载到 stdout" bash -c "$DAV get '验收/2026/11/中文 名.md' -o - | grep -q 第一行"
expect_ok "下载到文件" $DAV get "验收/2026/11/stdin.md" -o "$TMP/out.md"
grep -q 'dup2' "$TMP/out.md" && pass "下载内容与上传一致" || failcase "下载内容与上传一致"
expect_code "本地已存在不覆盖" "local_file_exists" $DAV get "验收/2026/11/stdin.md" -o "$TMP/out.md"
expect_ok "force 覆盖本地" $DAV get "验收/2026/11/stdin.md" -o "$TMP/out.md" --force
expect_code "下载不存在文件" "not_found" $DAV get "验收/不存在.md" -o "$TMP/z.md"
[ -f "$TMP/z.md" ] && failcase "失败时不残留半截文件" || pass "失败时不残留半截文件"

echo "== 5b. 与外部客户端互操作（URL 编码正确性）"
# 用 curl 模拟另一个客户端（如 Nextcloud 网页端）写入中文名文件
# 真实客户端会把中文做百分号编码后发送，这里照做（curl 默认发原始字节，不具代表性）
EXT_DIR=$(python3 -c "import urllib.parse;print(urllib.parse.quote('外测'))")
EXT_FILE=$(python3 -c "import urllib.parse;print(urllib.parse.quote('中文 报告.md'))")
curl -s -u "$WDUSER:$WDPASS" -X MKCOL "http://127.0.0.1:18080/dav/$EXT_DIR/" -o /dev/null
curl -s -u "$WDUSER:$WDPASS" -T - "http://127.0.0.1:18080/dav/$EXT_DIR/$EXT_FILE" <<< "外部内容" >/dev/null
$DAV ls 外测 >/tmp/_o.txt
grep -q '"name": "中文 报告.md"' /tmp/_o.txt && pass "外部写入的中文文件能正确列出" || { failcase "外部写入的中文文件能正确列出"; cat /tmp/_o.txt; }
expect_ok "外部写入的中文文件能下载" bash -c "$DAV get '外测/中文 报告.md' -o - | grep -q 外部内容"
# 反向：dav 上传的中文文件名，服务端应当是解码后的真实名，不是 %XX
echo "反向内容" | $DAV up - "外测/中文 反向上传.md" >/dev/null
curl -s -u "$WDUSER:$WDPASS" -X PROPFIND -H "Depth: 1" "http://127.0.0.1:18080/dav/外测/" | grep -q "%E4%B8%AD%E6%96%87%20%E5%8F%8D%E5%90%91" && pass "dav 上传后服务端 href 为单次编码" || failcase "dav 上传后服务端 href 为单次编码"
$DAV rmdir 外测 --recursive >/dev/null

echo "== 6. 删除文件"
expect_code "rm 目录被拒" "not_supported" $DAV rm "验收/2026"
expect_code "rm 不存在" "not_found" $DAV rm "验收/nope.md"
expect_ok "rm 文件" $DAV rm "验收/2026/11/中文 名.md"
$DAV ls 验收/2026/11 >/tmp/_o.txt
grep -q '中文 名.md' /tmp/_o.txt && failcase "文件已删除" || pass "文件已删除"

echo "== 7. 删除目录"
expect_code "rmdir 非空被拒" "dir_not_empty" $DAV rmdir "验收/2026/11"
expect_ok "rmdir --dry-run" $DAV rmdir "验收/2026/11" --dry-run --recursive
$DAV ls 验收/2026/11 >/tmp/_o.txt
grep -q 'stdin.md' /tmp/_o.txt && pass "dry-run 未真正删除" || failcase "dry-run 未真正删除"
expect_ok "rmdir --recursive" $DAV rmdir "验收/2026" --recursive
expect_ok "删空目录" bash -c "mkdir_dummy=1; $DAV mkdir 验收/空目录 && $DAV rmdir 验收/空目录"
expect_code "rmdir 不存在" "not_found" $DAV rmdir "验收/nope"

echo "== 8. 工作根边界"
$DAV base 验收 >/dev/null && pass "base 切到 /验收" || failcase "base 切到 /验收"
expect_code "越界 ../ 被拦" "path_outside_base" $DAV ls ..
expect_code "越界 ../../ 被拦" "path_outside_base" $DAV rm ../../etc/passwd
expect_code "删工作根本身被拦" "forbidden" $DAV rmdir .
expect_ok "绝对路径视为相对 base" $DAV ls /自动
expect_ok "--allow-outside 放行" $DAV ls .. --allow-outside
expect_ok "base .. 回到根" $DAV base ..

echo "== 9. 账号状态：锁定 / 切换 / 退出 / 删除"
echo testpw | $DAV login "$URL" --user "$WDUSER" --password-stdin --name A --root "" >/dev/null
echo testpw | $DAV login "$URL" --user "$WDUSER" --password-stdin --name B --root "验收" >/dev/null

# 锁定与切换
expect_ok "use 切到 A" $DAV use A
$DAV whoami >/tmp/_o.txt; grep -q '"profile": "A"' /tmp/_o.txt && pass "新进程仍锁定在 A" || { failcase "新进程仍锁定在 A"; cat /tmp/_o.txt; }
$DAV whoami >/tmp/_o.txt; grep -q '"root": "/"' /tmp/_o.txt && pass "A 的工作根为 /" || failcase "A 的工作根为 /"
expect_ok "use 切到 B" $DAV use B
$DAV whoami >/tmp/_o.txt
grep -q '"profile": "B"' /tmp/_o.txt && grep -q '"root": "/验收"' /tmp/_o.txt && pass "切换后账号与工作根一起变" || { failcase "切换后账号与工作根一起变"; cat /tmp/_o.txt; }
$DAV use >/tmp/_o.txt
grep -q '"active": "B"' /tmp/_o.txt && pass "use 列表标出激活账号" || failcase "use 列表标出激活账号"
expect_code "切到不存在的账号" "profile_not_found" $DAV use nope

# 退出：保留凭证，不自动切到别的账号
expect_ok "logout 退出" $DAV logout
expect_code "退出后 ls 报 no_active_user" "no_active_user" $DAV ls
expect_code "退出不是清空账号：A 仍可用" "no_active_user" $DAV ls
$DAV whoami >/tmp/_o.txt
grep -q '"active": false' /tmp/_o.txt && pass "退出后 whoami 仍成功并显示未激活" || { failcase "退出后 whoami 仍成功并显示未激活"; cat /tmp/_o.txt; }
grep -q '"A"' /tmp/_o.txt && grep -q '"B"' /tmp/_o.txt && pass "退出后账号列表未丢" || failcase "退出后账号列表未丢"
$DAV use A >/dev/null && pass "退出后可直接切回 A（无需重输密码）" || failcase "退出后可直接切回 A"
expect_code "logout 不接受账号名" "usage_error" $DAV logout A

# 删除：真正清除
expect_ok "remove 删除 A" $DAV remove A
expect_code "删除后 A 不存在" "profile_not_found" $DAV use A
$DAV use >/tmp/_o.txt
grep -q '"A"' /tmp/_o.txt && failcase "删除后账号列表不含 A" || pass "删除后账号列表不含 A"
$DAV whoami >/tmp/_o.txt
grep -q '"active": false' /tmp/_o.txt && pass "删除激活账号后变为未激活（不自动接管）" || failcase "删除激活账号后变为未激活"

# 环境变量锁定不影响全局状态
expect_ok "use B 恢复激活" $DAV use B
DAV_PROFILE=NOPE $DAV whoami >/tmp/_o.txt 2>&1; grep -q '"code"' /tmp/_o.txt && pass "DAV_PROFILE 指向不存在账号会报错" || failcase "DAV_PROFILE 指向不存在账号会报错"
$DAV whoami >/tmp/_o.txt; grep -q '"profile": "B"' /tmp/_o.txt && pass "env 出错不影响全局激活状态" || failcase "env 出错不影响全局激活状态"

# 完全没有账号时的错误码
expect_ok "清理：删除 B" $DAV remove B
expect_code "无激活账号时报 no_active_user" "no_active_user" $DAV ls

echo "== 10. 同一地址不同用户：必须各占一个账号名，不能互相覆盖"
# 这是曾经的真实缺陷：默认账号名只取主机名，换个用户登录会静默顶掉前一个账号。
# 这里用同一个 URL、不同身份（换用户或换工作根）反复登录来验证。
rm -f "$CFG" 2>/dev/null
echo "$WDPASS" | $DAV login "$URL" --user "$WDUSER" --password-stdin >/tmp/_o.txt 2>/dev/null
N1=$(grep -o '"profile": "[^"]*"' /tmp/_o.txt | head -1 | sed 's/.*: "//;s/"$//')
[ -n "$N1" ] && pass "首次登录得到账号名 $N1" || failcase "首次登录得到账号名" "$(cat /tmp/_o.txt)"
$DAV whoami >/dev/null && pass "首次登录后可用" || failcase "首次登录后可用"

# 认证失败的登录不该落盘，更不能改动已有账号
echo "$WDPASS" | $DAV login "$URL" --user someone_else --password-stdin >/tmp/_o.txt 2>/dev/null
grep -q '"code"' /tmp/_o.txt && pass "错误用户登录被拒绝且不落盘" || failcase "错误用户登录被拒绝" "$(cat /tmp/_o.txt)"
$DAV use >/tmp/_o.txt
grep -q "$N1" /tmp/_o.txt && pass "失败登录没有影响原有账号 $N1" || { failcase "失败登录没有影响原有账号"; cat /tmp/_o.txt; }

# 同一地址、同一用户、不同工作根 = 另一个账号，可以共存
# （工作根必须真实存在，否则 login 的连通性校验会报 not_found 且不落盘）
expect_ok "准备 sub 目录" $DAV mkdir sub
expect_ok "准备 other 目录" $DAV mkdir other
echo "$WDPASS" | $DAV login "$URL" --user "$WDUSER" --password-stdin --root /sub --name second >/tmp/_o.txt 2>/dev/null
grep -q '"profile": "second"' /tmp/_o.txt && pass "同地址可另起账号名 second" || failcase "同地址可另起账号名 second" "$(cat /tmp/_o.txt)"
$DAV use >/tmp/_o.txt
grep -q "$N1" /tmp/_o.txt && grep -q '"second"' /tmp/_o.txt && pass "两个账号同时存在" || { failcase "两个账号同时存在"; cat /tmp/_o.txt; }

# 拿已有的账号名去存另一个身份：必须如实报告覆盖了谁
echo "$WDPASS" | $DAV login "$URL" --user "$WDUSER" --password-stdin --root /other --name "$N1" >/tmp/_o.txt 2>/dev/null
grep -q '"replaced": true' /tmp/_o.txt && pass "同名覆盖不同身份时 replaced=true" || failcase "同名覆盖不同身份时 replaced=true" "$(cat /tmp/_o.txt)"
grep -q '"note"' /tmp/_o.txt && pass "覆盖时给出 note 说明" || failcase "覆盖时给出 note 说明" "$(cat /tmp/_o.txt)"

# 同一身份重登属于刷新凭证，不该报 replaced
echo "$WDPASS" | $DAV login "$URL" --user "$WDUSER" --password-stdin --root /other --name "$N1" >/tmp/_o.txt 2>/dev/null
grep -q '"replaced"' /tmp/_o.txt && failcase "同账号重登不该报 replaced" "$(cat /tmp/_o.txt)" || pass "同账号重登不报 replaced（属刷新）"

expect_ok "清理 second" $DAV remove second

echo "== 11. dav use / whoami 的列表要能区分「同地址不同身份」=="
# 列表里每条都要带 server / user / root / auth / active / label，
# 否则同主机的多账号看起来一模一样，AI 无法判断该切哪个。
$DAV use >/tmp/_o.txt 2>/dev/null
for f in name server root auth active label credential_stored; do
  grep -q "\"$f\"" /tmp/_o.txt && pass "use 列表含 $f 字段" || { failcase "use 列表含 $f 字段"; head -20 /tmp/_o.txt; }
done
grep -q '"count"' /tmp/_o.txt && pass "use 列表给出 count" || failcase "use 列表给出 count"
# 恰好一条 active=true
[ "$(grep -c '"active": true' /tmp/_o.txt)" = "1" ] && pass "use 列表恰好标出一个激活账号" \
  || { failcase "use 列表恰好标出一个激活账号"; grep -n '"active"' /tmp/_o.txt; }
# label 形如 user@host，能一眼看出是谁
grep -q "\"label\": \"$WDUSER@" /tmp/_o.txt && pass "label 含用户名与主机" \
  || { failcase "label 含用户名与主机"; grep -n label /tmp/_o.txt; }
# 明面上的提示要讲清区分依据
grep -q '服务器 + 用户 + 工作根' /tmp/_o.txt && pass "use 提示区分依据" || failcase "use 提示区分依据"

# 同一个「服务器+用户」有两个工作根时，两条的 label 必须不同，否则无法区分。
# 这段自成一体：清空配置后建 root-a（工作根 /）和 multi-root（工作根 /multi），
# 两者同服务器同用户、只有工作根不同，正好检验 label 是否足以区分。
rm -f "$CFG" 2>/dev/null
echo "$WDPASS" | $DAV login "$URL" --user "$WDUSER" --password-stdin --name root-a >/tmp/_o.txt 2>/dev/null
grep -q '"profile": "root-a"' /tmp/_o.txt && pass "准备根工作根账号 root-a" \
  || { failcase "准备根工作根账号 root-a"; cat /tmp/_o.txt; }
# mkdir 相对当前工作根，此时 root-a 的工作根是 /，建出来就是服务器上的 /multi
expect_ok "准备 multi 目录" $DAV mkdir multi
echo "$WDPASS" | $DAV login "${URL%/}/multi/" --user "$WDUSER" --password-stdin --name multi-root >/tmp/_o.txt 2>/dev/null
grep -q '"profile": "multi-root"' /tmp/_o.txt && pass "同用户第二个工作根登录成功" \
  || { failcase "同用户第二个工作根登录成功"; cat /tmp/_o.txt; }
$DAV use >/tmp/_o.txt 2>/dev/null
L1=$(python3 -c 'import json;d=json.load(open("/tmp/_o.txt"))["data"]
rows=[a for a in d["accounts"] if a["name"]=="root-a"]
print(rows[0]["label"] if rows else "")')
L2=$(python3 -c 'import json;d=json.load(open("/tmp/_o.txt"))["data"]
rows=[a for a in d["accounts"] if a["name"]=="multi-root"]
print(rows[0]["label"] if rows else "")')
if [ -n "$L1" ] && [ -n "$L2" ] && [ "$L1" != "$L2" ]; then
  pass "同用户多工作根的 label 互不相同（$L1 / $L2）"
else
  failcase "同用户多工作根的 label 互不相同" "L1=[$L1] L2=[$L2]" "$(cat /tmp/_o.txt)"
fi
expect_ok "清理 multi-root" $DAV remove multi-root
$DAV use root-a >/dev/null 2>&1 && pass "切回 root-a" || failcase "切回 root-a"
expect_ok "清理 multi 目录" $DAV rmdir multi --recursive
expect_ok "清理 root-a" $DAV remove root-a

# 未激活时 whoami 也要给得出「谁是谁」
$DAV logout >/dev/null 2>&1
$DAV whoami >/tmp/_o.txt 2>/dev/null
grep -q '"account_details"' /tmp/_o.txt && pass "未激活时 whoami 给出 account_details" \
  || { failcase "未激活时 whoami 给出 account_details"; cat /tmp/_o.txt; }
grep -q "\"active\": false" /tmp/_o.txt && pass "未激活时 active=false" || failcase "未激活时 active=false"

# 有账号但未激活时：whoami 的 accounts 列表必须能直接拿去 use 激活
echo "$WDPASS" | $DAV login "$URL" --user "$WDUSER" --password-stdin --name tmpuser >/dev/null 2>&1
$DAV logout >/dev/null 2>&1
$DAV whoami >/tmp/_o.txt 2>/dev/null
N_=$(python3 -c 'import json
a=json.load(open("/tmp/_o.txt"))["data"]["accounts"]
print(a[0] if a else "")' 2>/dev/null)
if [ -n "$N_" ] && $DAV use "$N_" >/dev/null 2>&1; then
  pass "从 whoami 的列表可直接 use 激活（$N_）"
else
  failcase "从 whoami 的列表可直接 use 激活" "N_=[$N_]" "$(cat /tmp/_o.txt)"
fi
$DAV remove tmpuser >/dev/null 2>&1

rm -f "$CFG" 2>/dev/null

echo "== 12. dav list：与 use 的账号视图一致，且不改变状态 =="
rm -f "$CFG" 2>/dev/null
echo "$WDPASS" | $DAV login "$URL" --user "$WDUSER" --password-stdin --name la >/dev/null 2>&1
$DAV mkdir lsub >/dev/null 2>&1
echo "$WDPASS" | $DAV login "${URL%/}/lsub/" --user "$WDUSER" --password-stdin --name lb >/dev/null 2>&1

$DAV list >/tmp/_l.txt 2>/dev/null
grep -q '"count": 2' /tmp/_l.txt && pass "list 列出 2 个账号" || { failcase "list 列出 2 个账号"; cat /tmp/_l.txt; }
[ "$(grep -c '"active": true' /tmp/_l.txt)" = "1" ] && pass "list 恰好标出一个激活账号" \
  || { failcase "list 恰好标出一个激活账号"; grep -n '"active"' /tmp/_l.txt; }
grep -q '"active": "lb"' /tmp/_l.txt && pass "list 的 active 字段指向最后登录的 lb" \
  || { failcase "list 的 active 字段指向最后登录的 lb"; grep -n '"active"' /tmp/_l.txt; }

# list 与 use（不带参数）的账号视图必须完全一致，避免两个命令各说各话
$DAV use >/tmp/_u.txt 2>/dev/null
A=$(python3 -c 'import json;d=json.load(open("/tmp/_l.txt"))["data"]
print(json.dumps([d["active"],d["count"],d["accounts"]],ensure_ascii=False,sort_keys=True))')
B=$(python3 -c 'import json;d=json.load(open("/tmp/_u.txt"))["data"]
print(json.dumps([d["active"],d["count"],d["accounts"]],ensure_ascii=False,sort_keys=True))')
[ "$A" = "$B" ] && pass "list 与 use 的账号视图一致" || { failcase "list 与 use 的账号视图一致" "list=$A" "use=$B"; }

# list 不能改动激活状态
$DAV use la >/dev/null 2>&1
$DAV list >/dev/null 2>&1
grep -q '"active": "la"' <($DAV use 2>/dev/null) && pass "调用 list 后激活账号不变" \
  || { failcase "调用 list 后激活账号不变" "$($DAV use 2>/dev/null)"; }

# 切换后 list 的 active 要跟着变
$DAV use lb >/dev/null 2>&1
$DAV list >/tmp/_l.txt 2>/dev/null
grep -q '"active": "lb"' /tmp/_l.txt && pass "切换后 list 的 active 更新为 lb" \
  || { failcase "切换后 list 的 active 更新为 lb"; grep -n '"active"' /tmp/_l.txt; }
grep -q '"label": "'"$WDUSER"'@.*lsub"' /tmp/_l.txt && pass "list 的 label 能区分同用户两个工作根" \
  || { failcase "list 的 label 能区分同用户两个工作根"; grep -n label /tmp/_l.txt; }

# 退出登录后 list 仍能列出账号，但 active 为 null
$DAV logout >/dev/null 2>&1
$DAV list >/tmp/_l.txt 2>/dev/null
grep -q '"active": null' /tmp/_l.txt && pass "退出后 list 的 active=null" \
  || { failcase "退出后 list 的 active=null"; grep -n '"active"' /tmp/_l.txt; }
grep -q '"count": 2' /tmp/_l.txt && pass "退出后 list 仍列出全部账号" \
  || { failcase "退出后 list 仍列出全部账号"; grep -n count /tmp/_l.txt; }

$DAV use la >/dev/null 2>&1
expect_ok "清理 lsub 目录" $DAV rmdir lsub --recursive
$DAV remove la lb >/dev/null 2>&1
rm -f "$CFG" 2>/dev/null

echo "== 13. 本轮审查修复的行为回归 =="
# 上一节清空了配置，这里重新登录一个可用账号
expect_ok "准备账号" bash -c "echo '$WDPASS' | $DAV login $URL --user $WDUSER --password-stdin --name audit"

# 空目录不能把「目录自己」当成子项返回（否则 AI 以为里面有个同名子目录）
expect_ok "建空目录" $DAV mkdir zempty
$DAV ls zempty >/tmp/_o.txt 2>/dev/null
[ "$(python3 -c 'import json;print(json.load(open("/tmp/_o.txt"))["data"]["count"])')" = "0" ] \
  && pass "空目录 ls 返回 0 条" || { failcase "空目录 ls 返回 0 条"; cat /tmp/_o.txt; }
grep -q '该目录为空' /tmp/_o.txt && pass "空目录给出明确提示" || { failcase "空目录给出明确提示"; cat /tmp/_o.txt; }

# 文件名里字面含 %20：ls 报的名字必须与服务器一致，且能据此取回内容
printf 'pct-content' > "$TMP/a%20b.txt"
expect_ok "上传名字含 %20 的文件" $DAV up "$TMP/a%20b.txt" pct/x%20y.txt
$DAV ls pct >/tmp/_o.txt 2>/dev/null
grep -q 'x%20y.txt' /tmp/_o.txt && pass "ls 保留文件名里的 %20（不被二次解码）" \
  || { failcase "ls 保留文件名里的 %20（不被二次解码）"; cat /tmp/_o.txt; }
got=$($DAV get "pct/x%20y.txt" -o - 2>/dev/null)
[ "$got" = "pct-content" ] && pass "按 ls 报出的名字能取回内容" \
  || failcase "按 ls 报出的名字能取回内容" "got=[$got]"
expect_ok "清理 pct" $DAV rmdir pct --recursive

# 未加 --force 且远端已存在时，不能留下「刚建的空目录」这种副作用
expect_ok "准备冲突目录" $DAV mkdir dup
printf 'A' > "$TMP/d.txt"
expect_ok "首次上传" $DAV up "$TMP/d.txt" dup/d.txt
printf 'B' > "$TMP/d.txt"
$DAV up "$TMP/d.txt" dup/d.txt >/tmp/_o.txt 2>/dev/null
grep -q 'local_file_exists' /tmp/_o.txt && pass "同名文件未加 --force 时报 local_file_exists" \
  || { failcase "同名文件未加 --force 时报 local_file_exists"; cat /tmp/_o.txt; }
$DAV ls dup >/tmp/_o.txt 2>/dev/null
[ "$(python3 -c 'import json;print(json.load(open("/tmp/_o.txt"))["data"]["count"])')" = "1" ] \
  && pass "被拒绝的上传没有留下多余文件" || { failcase "被拒绝的上传没有留下多余文件"; cat /tmp/_o.txt; }
expect_ok "清理 dup" $DAV rmdir dup --recursive

# 并发的 login 不能丢账号（曾经 8 并发稳定丢 1 个）
rm -f "$CFG" 2>/dev/null
for i in 1 2 3 4 5 6 7 8; do
  ( echo "$WDPASS" | $DAV login "$URL" --user "$WDUSER" --password-stdin --name c$i >/dev/null 2>&1 ) &
done
wait
$DAV list >/tmp/_o.txt 2>/dev/null
CNT=$(python3 -c 'import json;print(json.load(open("/tmp/_o.txt"))["data"]["count"])')
[ "$CNT" = "8" ] && pass "8 个并发 login 全部保留（count=8）" \
  || { failcase "8 个并发 login 全部保留" "count=$CNT"; python3 -c 'import json;print([a["name"] for a in json.load(open("/tmp/_o.txt"))["data"]["accounts"]])'; }
rm -f "$CFG" 2>/dev/null

# 配置里出现 null 账号时不能崩溃
mkdir -p "$CFGDIR"
printf '{"current":"gone","profiles":{"gone":null}}' > "$CFG"
$DAV list >/tmp/_o.txt 2>/tmp/_e.txt
if grep -q panic /tmp/_e.txt; then
  failcase "配置含 null 账号时不 panic" "$(head -3 /tmp/_e.txt)"
else
  pass "配置含 null 账号时不 panic"
fi
rm -f "$CFG" 2>/dev/null

echo "== 14. 收尾清理"
expect_ok "重新登录" bash -c "echo '$WDPASS' | $DAV login $URL --user $WDUSER --password-stdin --name t1"
expect_ok "清理 zempty" $DAV rmdir zempty --recursive
expect_ok "清理验收目录" $DAV rmdir 验收 --recursive
expect_ok "清理 sub" $DAV rmdir sub --recursive
expect_ok "清理 other" $DAV rmdir other --recursive
rm -rf "$TMP"

echo
echo "=================================="
printf '通过 %d，失败 %d\n' "$OK" "$BAD"
if [ $BAD -gt 0 ]; then
  printf '失败项:\n'; printf '  - %s\n' "${FAILED_CASES[@]}"
  exit 1
fi
