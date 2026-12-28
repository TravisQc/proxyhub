#!/usr/bin/env bash
# Offline packaging and verification. Use the real archiver and verifier, but
# replace server builds with small, distinct fixtures in a throwaway tree.
set -Eeuo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
mkdir -p .test
tmp=$(mktemp -d "$PWD/.test/release.XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
export TMPDIR="$tmp" SKIP_FRONTEND=1 OUTPUT_DIR="$tmp/release"
unset TARGETS MINISIGN_KEY_FILE MINISIGN_PUBKEY_B64 REQUIRE_SIGNATURE
mkdir -p "$tmp/scripts/release" "$tmp/cmd/server/web"
cp scripts/release/{package.sh,archive.go} "$tmp/scripts/release/"
printf '0.0.0\n' >"$tmp/VERSION"
touch "$tmp/README.md" "$tmp/config.example.yaml" "$tmp/cmd/server/web/index.html"

go() {
  if [[ "${!#}" == ./scripts/release/archive.go ]]; then
    GOWORK=off GO111MODULE=off GOPROXY=off GOTOOLCHAIN=local command go "$@"
    return
  fi
  [[ $1 == build && "${!#}" == ./cmd/server ]] || return 1
  while [[ $# -gt 1 && $1 != -o ]]; do shift; done
  [[ $1 == -o ]] || return 1
  printf '#!/bin/sh\n# fixture %s/%s\r\n\x00\x1a' "$GOOS" "$GOARCH" >"$2"
}
export -f go

verify() { bash scripts/release/verify.sh "$@"; }
reject() {
  local reason=$1; shift
  if verify "$@" >"$tmp/result" 2>&1 || ! grep -Fq "$reason" "$tmp/result"; then
    printf 'expected rejection (%s) for %s\n' "$reason" "$*" >&2
    cat "$tmp/result" >&2
    exit 1
  fi
}

bash "$tmp/scripts/release/package.sh"
out=$OUTPUT_DIR
verify "$out"
[[ $(wc -l <"$out/SHA256SUMS") -eq 7 ]]
awk '{print $2}' "$out/SHA256SUMS" | LC_ALL=C sort -c
if command -v sha256sum >/dev/null; then
  (cd "$out" && sha256sum -c SHA256SUMS)
else
  (cd "$out" && shasum -a 256 -c SHA256SUMS)
fi
for target in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64; do
  [[ -f "$out/proxyhub_0.0.0_$target.tar.gz" ]]
done
for arch in amd64 arm64; do
  raw="$out/proxyhub-linux-$arch"
  archive="$out/proxyhub_0.0.0_linux_$arch.tar.gz"
  [[ -x "$raw" ]]
  tar -xOzf "$archive" proxyhub | cmp - "$raw"
  tar -tvzf "$archive" proxyhub | grep -E '^-rwxr-xr-x ' >/dev/null
done

# A single asset can be checked against the full signed matrix without its
# siblings. Produce a legacy minisign-format fixture with a throwaway key.
raw=proxyhub-linux-amd64
cp "$out/$raw" "$out/SHA256SUMS" "$tmp/"
REQUIRE_SIGNATURE=1 reject 'minisig missing' "$tmp/$raw"
MINISIGN_KEY_FILE=required reject 'minisig missing' "$tmp/$raw"
openssl genpkey -algorithm ed25519 -out "$tmp/key.pem"
openssl pkey -in "$tmp/key.pem" -pubout -outform DER -out "$tmp/key.der"
MINISIGN_PUBKEY_B64=$({ printf 'Ed00000000'; tail -c 32 "$tmp/key.der"; } | base64 | tr -d '\n')
export MINISIGN_PUBKEY_B64
openssl pkeyutl -sign -inkey "$tmp/key.pem" -rawin -in "$tmp/SHA256SUMS" -out "$tmp/sig"
{
  printf 'untrusted comment: test fixture\n'
  { printf 'Ed00000000'; cat "$tmp/sig"; } | base64 | tr -d '\n'
  printf '\n'
} >"$tmp/SHA256SUMS.minisig"
REQUIRE_SIGNATURE=1 verify "$tmp/$raw"
reject 'missing asset' "$tmp"
# The existing installer must still select only its tarball from the signed
# seven-entry manifest. Replace transport, not the signature/checksum checks.
(
  export PROXYHUB_ROOT="$tmp" PROXYHUB_MINISIGN_PUBKEY="$MINISIGN_PUBKEY_B64"
  source scripts/install/lib.sh
  _fetch() {
    case "$1" in
      */SHA256SUMS.minisig) cp "$tmp/SHA256SUMS.minisig" "$2" ;;
      *) cp "$out/${1##*/}" "$2" ;;
    esac
  }
  for arch in amd64 arm64; do
    mkdir "$tmp/$arch"
    fetch_release_and_verify "$tmp/$arch" https://example.com v0.0.0 "proxyhub_0.0.0_linux_$arch.tar.gz"
    cmp "$tmp/$arch/extract/proxyhub" "$out/proxyhub-linux-$arch"
  done
)
printf '\n' >>"$tmp/SHA256SUMS"
reject 'signature verification failed' "$tmp/$raw"

verify "$out/$raw" "$out/proxyhub_0.0.0_linux_amd64.tar.gz"
printf 'corrupt' >>"$out/$raw"
reject 'MISMATCH' "$out"
grep -v "$raw" "$out/SHA256SUMS" >"$tmp/partial"
cp "$tmp/partial" "$out/SHA256SUMS"
reject 'unlisted asset' "$out"
reject 'no entry' "$out/$raw"
cat "$tmp/partial" >>"$out/SHA256SUMS"
reject 'invalid or empty manifest' "$out"

# A subsequent non-Linux rehearsal must not leak previous standalone files.
TARGETS=darwin/arm64 bash "$tmp/scripts/release/package.sh"
verify "$out"
[[ ! -e "$out/$raw" && ! -e "$out/proxyhub-linux-arm64" ]]
echo 'release tests passed'
