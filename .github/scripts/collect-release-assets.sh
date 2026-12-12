#!/usr/bin/env bash
# Copies what GoReleaser would upload to a release into one flat directory,
# under the names a user downloads, and checks those names and the checksum
# file. "format: binary" archives stay in their build directories under dist/,
# so artifacts.json is the map from upload name to file.
#
#   collect-release-assets.sh <dist> <out>
set -euo pipefail

dist=${1:?usage: collect-release-assets.sh <dist> <out>}
out=${2:?usage: collect-release-assets.sh <dist> <out>}
dist=$(cd "$dist" && pwd)
mkdir -p "$out"

jq -r '.[] | select((.type == "Binary" and (.name | startswith("gatehaul_"))) or .type == "SBOM" or .type == "Checksum" or .type == "Signature") | [.name, .path] | @tsv' \
  "$dist/artifacts.json" |
  while IFS=$'\t' read -r name path; do
    cp "$path" "$out/$name"
  done

cd "$out"
tag=$(jq -r '.tag' "$dist/metadata.json")
want=0
for t in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64.exe windows_arm64.exe; do
  f="gatehaul_${tag}_${t}"
  [ -f "$f" ] || { echo "::error::missing asset $f"; ls; exit 1; }
  grep -q "  ${f}\$" SHA256SUMS || { echo "::error::$f is not in SHA256SUMS"; exit 1; }
  want=$((want + 1))
done
sha256sum --check --strict SHA256SUMS
echo "$want binaries, all listed in SHA256SUMS:"
ls
