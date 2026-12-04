#!/bin/sh
set -eu

# 先进入脚本所在的目录，从别处运行时也能找到项目文件。
cd "$(dirname "$0")"
mkdir -p bin
go build -o bin/immkv_anno ./cmd/immkv_anno
