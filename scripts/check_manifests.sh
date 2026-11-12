#!/usr/bin/env bash
# ============================================================================
# iCode packaging manifest consistency gate — scoop + homebrew channels.
#
# Validates the CHECKED-IN source copies (scripts/scoop/icode.json,
# scripts/homebrew/icode.rb) against the single source of truth for versions
# (version.go) and against the REAL release asset names produced by the
# build-cli job (icode-cli-<goos>-<goarch>[.exe]; see build.yml). Runs in the
# packaging-lint CI job on every push/PR so a manifest pointing at a stale
# tag (the v0.3.4/v0.1.0 rot this gate was introduced for) or at a renamed
# asset can never reach a release again.
#
# Hash policy: a checked-in copy may carry either a real 64-hex digest or the
# explicit REPLACE_WITH_SHA256_FROM_RELEASE placeholder — the placeholder is
# expected while a version is unreleased and is refreshed by
# scripts/gen_scoop_manifest.sh / scripts/gen_homebrew_formula.sh, which read
# the digests from the release checksums.txt and enforce 64-hex themselves.
#
# USAGE
#   scripts/check_manifests.sh
# ============================================================================
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
REPO="ponygates/icode"
SCOOP_MANIFEST="$REPO_ROOT/scripts/scoop/icode.json"
BREW_FORMULA="$REPO_ROOT/scripts/homebrew/icode.rb"
VERSION_GO="$REPO_ROOT/version.go"

PLACEHOLDER='REPLACE_WITH_SHA256_FROM_RELEASE'

die() { echo "check_manifests: $*" >&2; exit 1; }

# ── 0. the one true version ─────────────────────────────────────────────────
[ -f "$VERSION_GO" ] || die "找不到 version.go"
VERSION="$(sed -n 's/^[[:space:]]*Version[[:space:]]*=[[:space:]]*"\([^"]*\)".*$/\1/p' "$VERSION_GO" | head -1)"
case "$VERSION" in
    ''|*[!0-9.]*) die "version.go 解析出的版本号异常: '$VERSION'" ;;
esac
echo "version.go → v$VERSION"

fail=0
ok_or_fail() { # <message>
    if [ "$1" -eq 0 ]; then echo "  ok: $2"; else echo "  FAIL: $2" >&2; fail=1; fi
}

# A checked-in hash may be a real digest or the sanctioned placeholder.
hash_is_acceptable() { # <hash-string>
    printf '%s' "$1" | grep -qE '^[0-9a-fA-F]{64}$' && return 0
    [ "$1" = "$PLACEHOLDER" ] && return 0
    return 1
}

# ── 1. scoop manifest ───────────────────────────────────────────────────────
echo "scripts/scoop/icode.json:"
[ -f "$SCOOP_MANIFEST" ] || die "缺少 $SCOOP_MANIFEST"

# 1a. version must match version.go exactly.
grep -q "\"version\": \"$VERSION\"" "$SCOOP_MANIFEST"
ok_or_fail $? "version 字段与 version.go 一致 ($VERSION)"

# 1b. urls must point at the real release asset names under the same tag.
for goarch in amd64 arm64; do
    grep -q "\"url\": \"https://github.com/${REPO}/releases/download/v${VERSION}/icode-cli-windows-${goarch}.exe\"" "$SCOOP_MANIFEST"
    ok_or_fail $? "windows/$goarch url 指向 v${VERSION}/icode-cli-windows-${goarch}.exe"
done

# 1c. every hash is a real digest or the sanctioned placeholder.
while IFS= read -r h; do
    h="${h#*\"hash\": \"}"; h="${h%%\"*}"
    hash_is_acceptable "$h"
    ok_or_fail $? "scoop hash 合法 (${h:0:12}…)"
done < <(grep '"hash": "' "$SCOOP_MANIFEST")

# 1d. autoupdate must self-serve hashes from the release checksums.txt.
grep -q '"url": "https://github.com/ponygates/icode/releases/download/v$version/checksums.txt"' "$SCOOP_MANIFEST"
ok_or_fail $? "autoupdate hash 来源指向 checksums.txt"

# 1e. well-formed JSON (node is available in the packaging-lint job).
if command -v node >/dev/null 2>&1; then
    node -e "JSON.parse(require('fs').readFileSync(process.argv[1],'utf8'))" "$SCOOP_MANIFEST" 2>/dev/null
    ok_or_fail $? "manifest 是合法 JSON"
fi

# ── 2. homebrew formula ─────────────────────────────────────────────────────
echo "scripts/homebrew/icode.rb:"
[ -f "$BREW_FORMULA" ] || die "缺少 $BREW_FORMULA"

# 2a. prebuilt binary formula (no `depends_on "go" => :build` source build).
! grep -q 'depends_on "go"' "$BREW_FORMULA"
ok_or_fail $? "formula 是预编译二进制（不依赖 go 从源码构建）"

# 2b. both darwin blocks present with real asset names under the same tag.
grep -q 'if Hardware::CPU.intel?' "$BREW_FORMULA"
ok_or_fail $? "存在 on_intel 块"
grep -q 'if Hardware::CPU.arm?' "$BREW_FORMULA"
ok_or_fail $? "存在 on_arm 块"
for goarch in amd64 arm64; do
    grep -q "url \"https://github.com/${REPO}/releases/download/v${VERSION}/icode-cli-darwin-${goarch}\"" "$BREW_FORMULA"
    ok_or_fail $? "darwin/$goarch url 指向 v${VERSION}/icode-cli-darwin-${goarch}"
done

# 2c. every sha256 is a real digest or the sanctioned placeholder.
while IFS= read -r s; do
    s="${s#*sha256 \"}"; s="${s%%\"*}"
    hash_is_acceptable "$s"
    ok_or_fail $? "formula sha256 合法 (${s:0:12}…)"
done < <(grep 'sha256 "' "$BREW_FORMULA")

# 2d. installs the downloaded binary as `icode`.
grep -q 'bin.install binary => "icode"' "$BREW_FORMULA"
ok_or_fail $? "bin.install 映射到 icode"

# ── verdict ─────────────────────────────────────────────────────────────────
if [ "$fail" -ne 0 ]; then
    echo "check_manifests: FAILED — 清单与 version.go / 发布资产名不一致" >&2
    exit 1
fi
echo "check_manifests: OK — scoop/homebrew 清单版本一致、资产名正确、hash 策略合规"
