#!/bin/sh
# Save the licenses of every dependency of webtile-track into licenses/ so that each release archive can carry them.
#
# Some dependencies are linked on some platforms only (github.com/google/uuid on linux, github.com/mattn/go-isatty and
# github.com/ncruces/go-strftime on darwin and windows). The modules are therefore collected once for every release
# platform, and the files that an earlier pass saved are kept.
#
# Usage (from anywhere; the script changes to the repository root):
#   sh scripts/save-licenses.sh
#
# The script refuses to run when licenses/ already exists. Move that directory away and run it again. It never
# deletes anything. go-licenses is built once, at the pinned version v1.6.0, with the host toolchain, into a directory
# created with mktemp -d. The per-platform pass directories and that build directory are left in place; they are
# temporary files of this run. modernc.org/mathutil cannot be classified by go-licenses (see check-licenses in the
# Makefile), so its verbatim BSD-3-Clause LICENSE is copied from the module cache instead.
set -eu

cd -- "$(dirname -- "$0")/.." || { echo "save-licenses.sh: cannot enter the repository root" >&2; exit 1; }
if ! grep -qxF 'module github.com/webtile-oss/track' go.mod; then
  echo "save-licenses.sh: go.mod does not declare module github.com/webtile-oss/track; run it from the webtile-oss/track repository" >&2
  exit 1
fi
if [ -e licenses ]; then
  echo "licenses/ already exists; move it away and run again" >&2
  exit 1
fi

GO_LICENSES_VERSION=v1.6.0

BIN_DIR=$(mktemp -d) || { echo "save-licenses.sh: mktemp -d failed" >&2; exit 1; }
PASS_ROOT=$(mktemp -d) || { echo "save-licenses.sh: mktemp -d failed" >&2; exit 1; }

GOBIN="$BIN_DIR" go install "github.com/google/go-licenses@$GO_LICENSES_VERSION"
GO_LICENSES="$BIN_DIR/go-licenses"

# GOOS and GOARCH apply only to the go-licenses invocation: it then analyses that platform's build, and the
# go-licenses binary itself stays a host binary.
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
  goos=${target%/*}
  goarch=${target#*/}
  pass_dir="$PASS_ROOT/$goos-$goarch"
  env GOOS="$goos" GOARCH="$goarch" CGO_ENABLED=0 "$GO_LICENSES" save ./cmd/webtile-track --save_path="$pass_dir" --ignore modernc.org/mathutil

  file_list="$PASS_ROOT/files-$goos-$goarch.txt"
  find "$pass_dir" -type f > "$file_list"
  while IFS= read -r src; do
    rel=${src#"$pass_dir"/}
    dst="licenses/$rel"
    if [ ! -e "$dst" ]; then
      mkdir -p "$(dirname "$dst")"
      cp "$src" "$dst"
    fi
  done < "$file_list"
done

mathutil_dir=$(go list -m -f '{{.Dir}}' modernc.org/mathutil)
mkdir -p licenses/modernc.org/mathutil
cp "$mathutil_dir/LICENSE" licenses/modernc.org/mathutil/LICENSE

echo "save-licenses.sh: licenses saved to licenses/"
