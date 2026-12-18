#!/usr/bin/env bash
set -euo pipefail

case "$(uname -s)" in
    Darwin) os=darwin ;;
    Linux) os=linux ;;
    *) echo '请在 Windows 上使用 install.ps1。' >&2; exit 1 ;;
esac
case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    arm64|aarch64) arch=arm64 ;;
    *) echo '支持 amd64 和 arm64。' >&2; exit 1 ;;
esac

asset="maid-svn-$os-$arch"
base='https://github.com/ParadiseWitch/maid-svn/releases/latest/download'
target="${MAID_SVN_INSTALL_DIR:-$HOME/.local/bin}"
temp="$(mktemp -d)"
trap 'rm -f -- "$temp/$asset" "$temp/checksums.txt"; rmdir -- "$temp"' EXIT
curl -fsSL "$base/$asset" -o "$temp/$asset"
curl -fsSL "$base/checksums.txt" -o "$temp/checksums.txt"
expected="$(awk -v asset="$asset" '$2 == asset {print $1; exit}' "$temp/checksums.txt")"
if command -v sha256sum >/dev/null 2>&1; then
    actual="$(sha256sum "$temp/$asset" | awk '{print $1}')"
else
    actual="$(shasum -a 256 "$temp/$asset" | awk '{print $1}')"
fi
[[ "$expected" =~ ^[a-fA-F0-9]{64}$ && "$actual" == "$expected" ]] || { echo '下载文件的 SHA-256 校验失败。' >&2; exit 1; }
mkdir -p "$target"
install -m 0755 "$temp/$asset" "$target/maid-svn"
"$target/maid-svn" version
case ":$PATH:" in
    *":$target:"*) ;;
    *) printf '请将 %s 加入 PATH。\n' "$target" ;;
esac
