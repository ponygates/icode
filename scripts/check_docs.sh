#!/usr/bin/env bash
# check_docs.sh — documentation version-truth gate (CI).
#
# version.go is the single source of truth for the release version. The
# README badges (EN + zh) and ICODE.md's "当前版本" line must agree with it —
# a stale badge is user-visible misinformation (see docs/项目审查_2026-11-10.md,
# item A1). This script is run by the lint job in .github/workflows/build.yml
# and can be run locally: bash scripts/check_docs.sh
#
# Exit 0 when all docs match version.go, 1 otherwise (each mismatch printed).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# Single source of truth: the Version var's default in version.go
# (release builds may override it via ldflags; docs track the repo default).
VERSION="$(sed -n 's/^[[:space:]]*Version[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' version.go)"
if [[ -z "$VERSION" ]]; then
  echo "check_docs: cannot parse Version from version.go" >&2
  exit 1
fi

# Escape dots so the version is matched literally in ERE patterns.
ESC_VERSION="${VERSION//./\\.}"

fail=0

check() {
  local file="$1" pattern="$2" desc="$3"
  if [[ ! -f "$file" ]]; then
    echo "check_docs: $file is missing (expected $desc for v$VERSION)" >&2
    fail=1
    return
  fi
  if ! grep -qE "$pattern" "$file"; then
    echo "check_docs: $file — $desc does not match version.go (v$VERSION)" >&2
    fail=1
  fi
}

# README badges: https://img.shields.io/badge/version-<X.Y.Z>-blue
check README.md    "img\.shields\.io/badge/version-${ESC_VERSION}-" "version badge"
check README_zh.md "img\.shields\.io/badge/version-${ESC_VERSION}-" "version badge"
# ICODE.md header line: **当前版本 v<X.Y.Z>**
check ICODE.md "当前版本 v${ESC_VERSION}" "当前版本 line"

# CHANGELOG head must reference the current version — a stale CHANGELOG means
# shipped work is invisible to users and contributors (audit 2026-12-02, P2-1).
if [[ -f CHANGELOG.md ]]; then
  CHANGELOG_VER="$(grep -m1 -oE '^## v[0-9]+\.[0-9]+\.[0-9]+' CHANGELOG.md | sed 's/^## v//')"
  if [[ "$CHANGELOG_VER" != "$VERSION" ]]; then
    echo "check_docs: CHANGELOG.md head is v${CHANGELOG_VER:-<none>} but version.go is v$VERSION — record the release in CHANGELOG.md (or bump version.go)." >&2
    fail=1
  fi
else
  echo "check_docs: CHANGELOG.md is missing" >&2
  fail=1
fi

if [[ "$fail" -ne 0 ]]; then
  echo "check_docs: FAILED — update the docs above (or version.go) so they agree." >&2
  exit 1
fi
echo "check_docs: OK — README.md / README_zh.md / ICODE.md all match version.go (v$VERSION)"