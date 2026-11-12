#!/usr/bin/env bash
# ============================================================================
# iCode scoop manifest tooling — scoop distribution channel.
#
# scripts/scoop/icode.json is the source copy of the icode bucket entry. This
# script is the ONLY sanctioned producer of that file, and crucially of its
# "hash" values — a checksum can never be invented, so every hash is read
# straight from the release's own checksums.txt (the same file install.sh,
# internal/update, winget and homebrew consume; see build.yml release job),
# so all channels agree on exactly one trusted digest per asset.
#
# USAGE
#   scripts/gen_scoop_manifest.sh gen <version> <checksums.txt> [outfile]
#       Render the manifest for <version> (plain, no leading v), filling every
#       architecture "hash" from checksums.txt. Aborts if an asset has no
#       entry. Default outfile: scripts/scoop/icode.json (the checked-in
#       source copy — regenerate it right after cutting a release).
#   scripts/gen_scoop_manifest.sh check <file>
#       Structural self-check: version present, urls point at the real release
#       asset names (icode-cli-windows-<arch>.exe), every hash is a real
#       64-hex digest (placeholders rejected), autoupdate carries the
#       checksums.txt hash source, bin shims are declared. Runs in CI so we
#       catch obvious errors even without a Windows box.
#   scripts/gen_scoop_manifest.sh verify <file> <checksums.txt>
#       Cross-check each architecture hash against the release checksums.txt
#       — CI's post-release guarantee that shipped hashes are real.
# ============================================================================
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
REPO="ponygates/icode"
DEFAULT_OUT="$REPO_ROOT/scripts/scoop/icode.json"

# scoop arch ↔ CLI asset (Go/GOARCH). Windows .exe assets come from the
# build-cli job (CGO_ENABLED=0, -tags nogui).
scoop_archs=(64bit arm64)
go_archs=(amd64 arm64)

die() { echo "gen_scoop_manifest: $*" >&2; exit 1; }

# sha_for_asset: echo the 64-hex digest for $1 from a checksums.txt body ($2).
sha_for_asset() {
    awk -v n="$1" '
        {
            d = $1; name = $2; sub(/^[*]/, "", name);
            if (length(d) == 64 && d ~ /^[0-9a-fA-F]+$/ && name == n) { print tolower(d); found=1; exit }
        }
        END { if (!found) exit 1 }' "$2"
}

# ── gen ─────────────────────────────────────────────────────────────────────
cmd_gen() {
    local version="${1:-}" sums="${2:-}" out="${3:-}"
    [ -n "$version" ] && [ -n "$sums" ] || die "usage: gen <version> <checksums.txt> [outfile]"
    case "$version" in v[0-9]*) die "version 不能带前导 v：收到 '$version'" ;; esac
    [ -f "$sums" ] || die "找不到 checksums.txt: $sums"
    out="${out:-$DEFAULT_OUT}"

    # Compute real hashes up front — refuse to render anything with a missing
    # or fake digest.
    local i arch goarch sha
    declare -A SHAS=()
    for i in "${!scoop_archs[@]}"; do
        arch="${scoop_archs[$i]}"; goarch="${go_archs[$i]}"
        sha="$(sha_for_asset "icode-cli-windows-$goarch.exe" "$sums")" ||
            die "checksums.txt 没有 icode-cli-windows-$goarch.exe 的 sha256，无法生成真实 hash"
        SHAS[$arch]="$sha"
        echo "hash: windows/$goarch ($arch) = $sha"
    done

    mkdir -p "$(dirname "$out")"
    # NOTE: the autoupdate hash regex uses scoop's $sha256 placeholder (it
    # expands to the 64-hex capture group); "hash.url" points at the release
    # checksums.txt so future versions self-serve trusted digests.
    cat > "$out" <<EOF
{
  "version": "$version",
  "description": "iCode — Multi-Model AI Coding Agent",
  "homepage": "https://github.com/${REPO}",
  "license": "Apache-2.0",
  "architecture": {
    "64bit": {
      "url": "https://github.com/${REPO}/releases/download/v${version}/icode-cli-windows-amd64.exe",
      "hash": "${SHAS[64bit]}",
      "bin": [["icode-cli-windows-amd64.exe", "icode"]]
    },
    "arm64": {
      "url": "https://github.com/${REPO}/releases/download/v${version}/icode-cli-windows-arm64.exe",
      "hash": "${SHAS[arm64]}",
      "bin": [["icode-cli-windows-arm64.exe", "icode"]]
    }
  },
  "checkver": {
    "github": "https://github.com/${REPO}"
  },
  "autoupdate": {
    "architecture": {
      "64bit": {
        "url": "https://github.com/${REPO}/releases/download/v\$version/icode-cli-windows-amd64.exe",
        "hash": {
          "url": "https://github.com/${REPO}/releases/download/v\$version/checksums.txt",
          "regex": "\$sha256\\\\s+icode-cli-windows-amd64\\\\.exe"
        }
      },
      "arm64": {
        "url": "https://github.com/${REPO}/releases/download/v\$version/icode-cli-windows-arm64.exe",
        "hash": {
          "url": "https://github.com/${REPO}/releases/download/v\$version/checksums.txt",
          "regex": "\$sha256\\\\s+icode-cli-windows-arm64\\\\.exe"
        }
      }
    }
  }
}
EOF
    echo "generated scoop manifest: $out"
    cmd_check "$out"
}

# ── check (structural self-validation) ──────────────────────────────────────
cmd_check() {
    local file="${1:-}"
    [ -n "$file" ] && [ -f "$file" ] || die "usage: check <scoop-manifest.json>"
    local fail=0

    grep -qE '"version": "[0-9]+\.[0-9]+\.[0-9]+"' "$file" || { echo "FAIL: 缺 version 字段" >&2; fail=1; }

    local i arch goarch
    for i in "${!scoop_archs[@]}"; do
        arch="${scoop_archs[$i]}"; goarch="${go_archs[$i]}"
        # 1) per-arch url must point at the REAL release asset name.
        grep -q "\"url\": \"https://github.com/${REPO}/releases/download/v[0-9][0-9.]*/icode-cli-windows-${goarch}.exe\"" "$file" ||
            { echo "FAIL: $arch 的 url 未指向 icode-cli-windows-${goarch}.exe 资产" >&2; fail=1; }
        # 2) per-arch hash must be exactly 64 hex, never a placeholder.
        #    (The autoupdate "hash": { objects are objects, not string hashes,
        #    and are excluded by the trailing-quote pattern.)
        local hashes h bad=0
        while IFS= read -r h; do
            h="${h#*\"hash\": \"}"; h="${h%%\"*}"
            if ! printf '%s' "$h" | grep -qE '^[0-9a-fA-F]{64}$'; then
                echo "FAIL: $arch hash 非 64 位十六进制: '$h'" >&2; bad=1
            elif printf '%s' "$h" | grep -qE '^(0{64}|REPLACE.*)$'; then
                echo "FAIL: $arch hash 是占位符，必须来自 checksums.txt" >&2; bad=1
            fi
        done < <(grep -A2 "\"$arch\":" "$file" | grep '"hash": "')
        [ "$bad" -eq 0 ] || fail=1
        # 3) bin shim must map the downloaded asset name to `icode`.
        grep -q "\"bin\": \[\[\"icode-cli-windows-${goarch}.exe\", \"icode\"\]\]" "$file" ||
            { echo "FAIL: $arch 缺 bin 映射 icode-cli-windows-${goarch}.exe → icode" >&2; fail=1; }
        # 4) autoupdate must self-serve hashes from the release checksums.txt.
        grep -q "\"url\": \"https://github.com/${REPO}/releases/download/v\\\$version/checksums.txt\"" "$file" ||
            { echo "FAIL: autoupdate 缺 checksums.txt hash 来源" >&2; fail=1; }
    done

    grep -q '"regex": "\$sha256' "$file" || { echo "FAIL: autoupdate hash regex 缺 \$sha256 捕获组" >&2; fail=1; }
    grep -q '"checkver"' "$file" || { echo "FAIL: 缺 checkver 段" >&2; fail=1; }

    # Well-formed JSON (node is available in the packaging-lint job; the
    # path is passed via argv so it works with POSIX paths under git-bash).
    if command -v node >/dev/null 2>&1; then
        node -e "JSON.parse(require('fs').readFileSync(process.argv[1],'utf8'))" "$file" ||
            { echo "FAIL: manifest 不是合法 JSON" >&2; fail=1; }
    fi

    [ "$fail" -eq 0 ] || { echo "check: FAILED" >&2; return 1; }
    echo "check: OK — scoop manifest 结构完整，hash 均为真实 64-hex"
}

# ── verify (manifest hashes must match the release checksums.txt) ───────────
cmd_verify() {
    local file="${1:-}" sums="${2:-}"
    [ -n "$file" ] && [ -f "$file" ] && [ -n "$sums" ] && [ -f "$sums" ] ||
        die "usage: verify <scoop-manifest.json> <checksums.txt>"
    local fail=0 i goarch want have
    # Top-level per-arch hashes appear first in file order (64bit then arm64);
    # the autoupdate "hash": { objects never match the 64-hex pattern.
    local hashes
    mapfile -t hashes < <(grep -oE '"hash": "[0-9a-f]{64}"' "$file")
    [ "${#hashes[@]}" -ge "${#go_archs[@]}" ] || { echo "FAIL: manifest 中 64-hex hash 数量不足" >&2; return 1; }
    for i in "${!go_archs[@]}"; do
        goarch="${go_archs[$i]}"
        want="$(sha_for_asset "icode-cli-windows-$goarch.exe" "$sums")" || { echo "FAIL: checksums 缺 windows/$goarch" >&2; fail=1; continue; }
        have="${hashes[$i]}"
        have="${have##*: }"          # '"hash": "<hex>'  →  '"<hex>'
        have="${have//\"/}"          # 去掉引号
        if [ "${have,,}" = "${want,,}" ]; then
            echo "verify: windows/$goarch scoop hash matches checksums.txt"
        else
            echo "FAIL: windows/$goarch scoop hash '$have' != checksums '$want'" >&2; fail=1
        fi
    done
    [ "$fail" -eq 0 ] || return 1
    echo "verify: OK — scoop manifest 与发布 checksums 完全一致"
}

case "${1:-}" in
    gen)    shift; cmd_gen "$@" ;;
    check)  shift; cmd_check "$@" ;;
    verify) shift; cmd_verify "$@" ;;
    *) sed -n '2,28p' "$0"; exit 1 ;;
esac
