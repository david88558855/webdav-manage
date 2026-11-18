#!/bin/sh
# dav 安装脚本（Linux x64）
#
# 实际安装逻辑在二进制里（dav install），本脚本只负责找到它并转交参数。
# 这样「二进制 + SKILL.md 同目录、同版本」由同一份代码保证，不会出现
# 脚本与二进制各自实现一套、升级后不一致的问题。
#
# 用法：
#   ./install.sh --skill-dir <目录>       安装到指定技能目录（可用 DAV_SKILL_DIR 代替）
#   ./install.sh --skill-dir <目录> -n    不建命令入口、不碰 PATH
#   ./install.sh --skill-dir <目录> -d    只看会做什么
#   ./install.sh -u --skill-dir <目录>    卸载（保留账号配置）
#
# 不绑定任何 agent 软件：装到哪里由调用方指定，脚本本身不做任何猜测。
set -eu

# 兼容被 sh 直接调用的情形（此时没有 BASH_SOURCE）
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

bin="$here/dav"
if [ ! -f "$bin" ]; then
  echo "错误：安装包内找不到 dav 二进制。请在解压后的目录里运行本脚本。" >&2
  echo "      当前目录：$here" >&2
  exit 1
fi

# 解压后可能丢失可执行位（Windows 上解压再拷进来尤其常见）
if [ ! -x "$bin" ]; then
  chmod +x "$bin" 2>/dev/null || {
    echo "错误：$bin 没有可执行权限，且无法自动修复。" >&2
    echo "      请执行：chmod +x $bin" >&2
    exit 1
  }
fi

# 先确认能跑起来，避免把架构不匹配的二进制装进去
if ! "$bin" --version >/dev/null 2>&1; then
  echo "错误：$bin 无法在此系统运行（架构不匹配或文件损坏）。" >&2
  echo "      Linux x64 版需要 x86_64 架构；ARM 设备请自行从源码编译。" >&2
  exit 1
fi

# 本脚本自己的文档里写了 -n / -d / -u 这些短选项，但二进制只认长选项；
# 不翻译的话照着用法敲就是 usage_error。这里逐项改写，
# 用「shift 一个、按需追加到尾部」的方式处理，路径含空格也不会被拆开。
uninstall=0
n=$#
i=0
while [ "$i" -lt "$n" ]; do
  a=$1
  shift
  case "$a" in
    -u | --uninstall) uninstall=1 ;;
    -n) set -- "$@" --no-path ;;
    -d) set -- "$@" --dry-run ;;
    -h) set -- "$@" --help ;;
    *) set -- "$@" "$a" ;;
  esac
  i=$((i + 1))
done

if [ "$uninstall" = "1" ]; then
  exec "$bin" uninstall "$@"
fi
exec "$bin" install "$@"
