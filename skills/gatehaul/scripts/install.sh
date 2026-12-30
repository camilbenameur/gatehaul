#!/usr/bin/env bash
# Installs the gatehaul CLI from a GitHub release. The file is checked against
# the release's SHA256SUMS, and its build provenance is verified with
# "gh attestation verify": it must come from the release workflow of this
# repository, at the tag that is installed, or nothing is installed. The
# checksum is the only check, and the script says so, when this gh has no
# "attestation" command and for the releases made before attestations existed
# (v0.1.0-alpha.1 to v0.1.0-alpha.4), which must be asked for by name.
# Needs gh (logged in) and sha256sum or shasum.
#
#   install.sh             the newest release, pre-releases included
#   install.sh v0.1.0      a given release
#
# GATEHAUL_BIN_DIR sets where it goes (default: ~/.local/bin).
# GATEHAUL_REQUIRE_ATTESTATION=1 never falls back to the checksum alone;
# GATEHAUL_REQUIRE_ATTESTATION=0 always does when the verification fails: that
# is a person's decision, not an agent's.
set -euo pipefail

REPO=camilbenameur/gatehaul
BIN_DIR=${GATEHAUL_BIN_DIR:-$HOME/.local/bin}

fail() {
  printf 'install.sh: %s\n' "$1" >&2
  if [ -n "${2:-}" ]; then
    printf 'Fix: %s\n' "$2" >&2
  fi
  exit 1
}

command -v gh >/dev/null 2>&1 || fail "gh is not installed" "install it from https://cli.github.com, then run gh auth login"

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  MINGW* | MSYS* | CYGWIN*) os=windows ;;
  *) fail "unsupported system $(uname -s)" "build from source: go install github.com/$REPO/cmd/gatehaul@latest" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) fail "unsupported architecture $(uname -m)" "build from source: go install github.com/$REPO/cmd/gatehaul@latest" ;;
esac
ext=''
if [ "$os" = windows ]; then
  ext='.exe'
fi

tag=${1:-}
if [ -z "$tag" ]; then
  # gh release download without a tag skips pre-releases: take the newest release of any kind.
  tag=$(gh release list -R "$REPO" --limit 1 --json tagName --jq '.[0].tagName') || fail "cannot list the releases of $REPO" "gh auth status"
fi
[ -n "$tag" ] || fail "no release found in $REPO" "build from source: go install github.com/$REPO/cmd/gatehaul@latest"

asset="gatehaul_${tag}_${os}_${arch}${ext}"
tmp=$(mktemp -d)
stage=''
trap 'rm -rf -- "$tmp" ${stage:+"$stage"}' EXIT

gh release download "$tag" -R "$REPO" -D "$tmp" -p "$asset" -p SHA256SUMS || fail "cannot download $asset from release $tag" "gh release view $tag -R $REPO"

want=$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1 }' "$tmp/SHA256SUMS")
[ -n "$want" ] || fail "$asset is not listed in SHA256SUMS" "report it at https://github.com/$REPO/issues"
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$tmp/$asset" | awk '{ print $1 }')
else
  got=$(shasum -a 256 "$tmp/$asset" | awk '{ print $1 }')
fi
[ "$got" = "$want" ] || fail "checksum mismatch for $asset (got $got, want $want)" "do not use this file; report it at https://github.com/$REPO/issues"

# Provenance: was this file built from this repository, by its release workflow,
# for this tag? Only a release named on the command line may be one of the four
# without an attestation: "the newest" must not lead back to them.
require=${GATEHAUL_REQUIRE_ATTESTATION:-}
case "${require:-unset}:${1:-}" in
  unset:v0.1.0-alpha.[1-4]) require=0 ;;
esac
provenance="not verified (checksum only)"
if gh attestation verify --help >/dev/null 2>&1; then
  if gh attestation verify "$tmp/$asset" --repo "$REPO" --signer-workflow "$REPO/.github/workflows/release.yml" --source-ref "refs/tags/$tag" >"$tmp/attestation.log" 2>&1; then
    provenance="verified (gh attestation verify)"
  elif [ "$require" = 0 ]; then
    printf 'note: the provenance of %s is not verified; relying on the checksum\n' "$asset" >&2
  else
    cat "$tmp/attestation.log" >&2
    fail "the provenance of $asset could not be verified: nothing was installed" "update gh (https://cli.github.com) and run this again, for v0.1.0-alpha.5 or later; if it still fails, do not use the file and report it: https://github.com/$REPO/blob/main/SECURITY.md"
  fi
elif [ "$require" = 1 ]; then
  fail "this gh has no 'attestation' command" "update gh: https://cli.github.com"
else
  printf "note: this gh has no 'attestation' command; relying on the checksum\n" >&2
fi

mkdir -p "$BIN_DIR"
dest="$BIN_DIR/gatehaul$ext"
# A private directory beside the destination: the final mv is one rename, and
# two installers that run at the same time never share a file.
stage=$(mktemp -d "$BIN_DIR/.gatehaul.XXXXXX") || fail "cannot write to $BIN_DIR" "set GATEHAUL_BIN_DIR to a directory you can write to, and run this again"
cp "$tmp/$asset" "$stage/gatehaul$ext"
chmod +x "$stage/gatehaul$ext"
mv -f "$stage/gatehaul$ext" "$dest"

printf 'installed %s (%s, sha256 %s, provenance %s) to %s\n' "$tag" "$os/$arch" "$got" "$provenance" "$dest"
case ":$PATH:" in
  *":$BIN_DIR:"*) ;;
  *) printf 'note: %s is not on PATH; call %s directly, or add the directory to PATH\n' "$BIN_DIR" "$dest" ;;
esac
"$dest" version
