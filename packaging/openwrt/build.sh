#!/bin/sh
# 交叉编译 OpenWrt 目标平台的静态二进制，并放入打包 files 目录。
# 用法：./packaging/openwrt/build.sh [GOARCH]   （默认 arm64）
set -eu

ARCH="${1:-arm64}"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
OUT_DIR="$ROOT/packaging/openwrt/files/usr/bin"

mkdir -p "$OUT_DIR"
cd "$ROOT"

CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" \
	go build -trimpath -ldflags "-s -w" -o "$OUT_DIR/wg-node" ./cmd/wg-node

printf 'built: %s\n' "$OUT_DIR/wg-node"
ls -l "$OUT_DIR/wg-node"
