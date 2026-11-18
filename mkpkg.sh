#!/usr/bin/env bash
# 构建两个平台的发布包：linux-x64 与 windows-x64，各含二进制/SKILL.md/README/安装脚本
set -euo pipefail

cd "$(dirname "$0")"
VER=$(grep -o 'const version = "[^"]*"' cli.go | head -1 | sed 's/.*"\(.*\)"/\1/')
GO=${GO:-go}
OUT=dist
rm -rf "$OUT/pkg"
rm -f "$OUT"/*.tar.gz "$OUT"/*.zip
mkdir -p "$OUT/pkg"

build() {
  local os=$1 arch=$2 ext=$3
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch "$GO" build -trimpath -ldflags="-s -w" \
    -o "$OUT/pkg/dav-$os-$arch$ext" .
}

build linux amd64 ""
build windows amd64 ".exe"

# ---- Linux 包 ----
LINUX_NAME="dav-linux-x64-$VER"
L="$OUT/pkg/$LINUX_NAME"
mkdir -p "$L"
install -m 0755 "$OUT/pkg/dav-linux-amd64" "$L/dav"
install -m 0644 skill/SKILL.md "$L/SKILL.md"
install -m 0644 packaging/README.md "$L/README.md"
install -m 0755 packaging/install.sh "$L/install.sh"
(cd "$OUT/pkg" && tar -czf "../$LINUX_NAME.tar.gz" "$LINUX_NAME")

# ---- Windows 包 ----
WIN_NAME="dav-windows-x64-$VER"
W="$OUT/pkg/$WIN_NAME"
mkdir -p "$W"
cp "$OUT/pkg/dav-windows-amd64.exe" "$W/dav.exe"
cp skill/SKILL.md "$W/SKILL.md"
cp packaging/README.md "$W/README.md"
cp packaging/install.ps1 "$W/install.ps1"
# UTF-8 BOM + CRLF：让 Windows 上较老的 PowerShell 5.1 正确识别中文，
# 同时避免 LF 在记事本/部分旧工具里整段连成一行
printf '\xEF\xBB\xBF' > "$W/install.ps1"
sed 's/$/\r/' packaging/install.ps1 >> "$W/install.ps1"
# 若源文件本身带 CRLF，避免出现 \r\r\n
perl -0pi -e 's/\r\r\n/\r\n/g' "$W/install.ps1" 2>/dev/null || true
(cd "$OUT/pkg" && zip -qr "../$WIN_NAME.zip" "$WIN_NAME")

cp "$OUT/pkg/dav-linux-amd64" "$OUT/dav-linux-amd64"
cp "$OUT/pkg/dav-windows-amd64.exe" "$OUT/dav-windows-amd64.exe"

echo "构建完成："
ls -lh "$OUT"/*.tar.gz "$OUT"/*.zip
