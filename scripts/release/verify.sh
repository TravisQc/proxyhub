#!/usr/bin/env bash
#
# verify.sh — verify release assets against SHA256SUMS and its minisign
# signature (the trust anchor, ADR 0036).
#
# Usage:
#   scripts/release/verify.sh dist/release                 # complete release directory
#   REQUIRE_SIGNATURE=1 scripts/release/verify.sh dist/release/proxyhub-linux-amd64 [more assets ...]
#
# Environment knobs:
#   MINISIGN_PUBKEY_B64  base64 minisign public key overriding the embedded
#                        release key (used by local rehearsals with a
#                        throwaway key pair).
#   REQUIRE_SIGNATURE=1  reject a missing SHA256SUMS.minisig (CI and downloads).
#   MINISIGN_KEY_FILE    requesting signing also makes the signature mandatory.
#
set -Eeuo pipefail

LOG_PREFIX="[proxyhub-release]"

log()  { printf '%s %s\n' "$LOG_PREFIX" "$*"; }
fail() { printf '%s ERROR: %s\n' "$LOG_PREFIX" "$*" >&2; exit 1; }

# verify_minisig (openssl-based, no minisign dependency) lives in the shared
# install library next to the embedded release public key.
repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=../install/lib.sh
# shellcheck disable=SC1090,SC1091
source "$repo_root/scripts/install/lib.sh"

sha256() { # file
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum <"$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 <"$1" | awk '{print $1}'
  else
    return 1
  fi
}

expected_for() { # sums_file asset_name
  awk -v name="$2" '$2 == name {print $1; found=1} END {exit !found}' "$1"
}

verify_one() { # asset expected_hash
  local asset="$1" expected="$2" actual
  [[ -f "$asset" ]] || fail "missing asset: $asset"
  actual="$(sha256 "$asset")" || fail "could not hash $asset"
  [[ "$actual" == "$expected" ]] || fail "MISMATCH $asset (expected $expected, actual $actual)"
  log "OK ${asset##*/}"
}

# Check the trust anchor before reading any asset names. A standalone binary
# download need not have a tarball (or any other matrix target) alongside it.
verify_manifest() {
  local dir="$1"
  local sums="$dir/SHA256SUMS" minisig="$dir/SHA256SUMS.minisig"
  [[ -f "$sums" ]] || fail "no SHA256SUMS in $dir"
  if [[ -f "$minisig" ]]; then
    # Empty third arg falls back to the embedded key inside verify_minisig.
    verify_minisig "$sums" "$minisig" "${MINISIGN_PUBKEY_B64:-}" || fail "signature verification failed in $dir"
    log "OK SHA256SUMS.minisig (minisign signature over SHA256SUMS)"
  elif [[ "${REQUIRE_SIGNATURE:-0}" == 1 || -n "${MINISIGN_KEY_FILE:-}" ]]; then
    fail "SHA256SUMS.minisig missing in $dir but a signature is required"
  else
    log "WARN: no SHA256SUMS.minisig in $dir - skipping signature check (unsigned local rehearsal)"
  fi

  # Reject duplicate entries, unsafe paths and malformed lines, including in
  # unsigned local manifests. Only package.sh's asset basenames are allowed.
  LC_ALL=C awk '
    NF != 2 || length($1) != 64 || $1 !~ /^[0-9a-f]+$/ || seen[$2]++ { exit 1 }
    $2 !~ /^proxyhub_[0-9A-Za-z._-]+\.tar\.gz$/ && $2 !~ /^proxyhub-linux-(amd64|arm64)$/ { exit 1 }
    END { if (!NR) exit 1 }
  ' "$sums" || fail "invalid or empty manifest: $sums"
}

main() {
  (($# >= 1)) || fail "usage: verify.sh <dir-with-SHA256SUMS | asset [...]>"

  local dir sums asset expected
  if [[ -d "$1" ]]; then
    (($# == 1)) || fail "specify a single directory or one or more asset files"
    dir="$1"
    sums="$dir/SHA256SUMS"
    verify_manifest "$dir"
    # Do not let a release upload glob pick up assets absent from the manifest.
    for asset in "$dir"/*.tar.gz "$dir"/proxyhub-linux-*; do
      [[ -f "$asset" ]] || continue
      expected_for "$sums" "${asset##*/}" >/dev/null || fail "unlisted asset: $asset"
    done
    local count=0
    while read -r expected asset || [[ -n "$asset" ]]; do
      verify_one "$dir/$asset" "$expected"
      count=$((count + 1))
    done <"$sums"
    ((count > 0)) || fail "$sums lists no assets"
    log "all $count asset(s) verified against $sums"
    return 0
  fi

  local -A seen_dirs=()
  for asset in "$@"; do
    dir="$(dirname "$asset")"
    if [[ -z "${seen_dirs[$dir]:-}" ]]; then
      verify_manifest "$dir"
      seen_dirs[$dir]=1
    fi
    expected="$(expected_for "$dir/SHA256SUMS" "$(basename "$asset")")" || fail "no entry for $asset in $dir/SHA256SUMS"
    verify_one "$asset" "$expected"
  done
  log "all requested asset(s) verified"
}

main "$@"
