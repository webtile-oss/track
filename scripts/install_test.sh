#!/bin/sh
# Offline tests for scripts/install.sh (standalone) and scripts/webtile-install.sh (unified).
#
# Run: TMPDIR=<disk-backed scratch directory> sh scripts/install_test.sh
#
# No network is used: a python3 HTTP server bound to 127.0.0.1 serves stub release archives. Every file this
# script writes lives under a fresh directory created in $TMPDIR. HOME points at a scratch directory, so no
# shell profile is touched. Only the scratch directory is removed, file by file, by the EXIT trap.
set -eu

: "${TMPDIR:?set TMPDIR to a disk-backed scratch directory}"

ROOT=$(cd "$(dirname "$0")/.." && pwd)
STANDALONE="$ROOT/scripts/install.sh"
UNIFIED="$ROOT/scripts/webtile-install.sh"
VER=1.2.3

case "$(uname -s)" in
  Linux) OS=linux ;;
  Darwin) OS=darwin ;;
  *) printf 'install_test: SKIP: unsupported OS %s\n' "$(uname -s)"; exit 0 ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) ARCH=amd64 ;;
  aarch64 | arm64) ARCH=arm64 ;;
  *) printf 'install_test: SKIP: unsupported architecture %s\n' "$(uname -m)"; exit 0 ;;
esac
ASSET="webtile-track_${VER}_${OS}_${ARCH}.tar.gz"

WORK=$(mktemp -d "$TMPDIR/install-test.XXXXXX")
SERVER_PID=""
cleanup() {
  if [ -n "$SERVER_PID" ]; then
    kill "$SERVER_PID" 2>/dev/null || true
  fi
  if [ -n "$WORK" ] && [ -d "$WORK" ]; then
    find "$WORK" -depth -mindepth 1 -delete 2>/dev/null || true
    rmdir "$WORK" 2>/dev/null || true
  fi
}
trap cleanup EXIT

fail() {
  printf 'install_test: FAIL: %s\n' "$*" >&2
  if [ -s "$WORK/out.log" ]; then
    printf -- '--- last output ---\n' >&2
    cat "$WORK/out.log" >&2
  fi
  exit 1
}

pass() {
  printf 'ok: %s\n' "$*"
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{ print $1 }'
  else
    shasum -a 256 "$1" | awk '{ print $1 }'
  fi
}

# write_stub writes a stand-in webtile-track. It carries the module marker install.sh checks for, advertises
# -hooks in "setup --help", and records every real "setup" invocation (with its arguments) in $SETUP_LOG.
write_stub() {
  cat > "$1" <<'EOF'
#!/bin/sh
# github.com/webtile-oss/track install test stub
if [ "${1:-}" = setup ]; then
  if [ "${2:-}" = --help ] || [ "${2:-}" = -h ]; then
    printf 'Usage:\n  webtile-track setup [flags]\n\nFlags:\n  -hooks string\n\twire silent hooks\n'
    exit 0
  fi
  printf 'setup' >> "$SETUP_LOG"
  for stub_arg in "$@"; do
    if [ "$stub_arg" != setup ]; then
      printf ' %s' "$stub_arg" >> "$SETUP_LOG"
    fi
  done
  printf '\n' >> "$SETUP_LOG"
fi
printf 'webtile-track %s\n' "$VERSION_TAG"
EOF
  chmod 755 "$1"
}

# write_scrape_stub writes a stand-in webtile-scrape that does NOT advertise -hooks in "setup --help",
# verifying that unified --hooks forwarding skips products without hook support.
write_scrape_stub() {
  cat > "$1" <<'EOF'
#!/bin/sh
# github.com/webtile-oss/scrape install test stub
if [ "${1:-}" = setup ]; then
  if [ "${2:-}" = --help ] || [ "${2:-}" = -h ]; then
    printf 'Usage:\n  webtile-scrape setup [flags]\n\nFlags:\n  -yes\n\tapply without prompting\n'
    exit 0
  fi
  printf 'scrape-setup' >> "$SETUP_LOG"
  for stub_arg in "$@"; do
    if [ "$stub_arg" != setup ]; then
      printf ' %s' "$stub_arg" >> "$SETUP_LOG"
    fi
  done
  printf '\n' >> "$SETUP_LOG"
fi
printf 'webtile-scrape %s\n' "$VERSION_TAG"
EOF
  chmod 755 "$1"
}

SETUP_LOG="$WORK/setup.log"
export SETUP_LOG
VERSION_TAG="$VER"
export VERSION_TAG

# Release layout: the archive and checksums.txt sit at the root of SERVE, as a BASE_URL release would.
SERVE="$WORK/serve"
SCRAPE_ASSET="webtile-scrape_${VER}_${OS}_${ARCH}.tar.gz"
mkdir -p "$SERVE" "$WORK/stage"
write_stub "$WORK/stage/webtile-track"
write_scrape_stub "$WORK/stage/webtile-scrape"
tar -czf "$SERVE/$ASSET" -C "$WORK/stage" webtile-track
tar -czf "$SERVE/$SCRAPE_ASSET" -C "$WORK/stage" webtile-scrape
{
  printf '%s  %s\n' "$(sha256_file "$SERVE/$ASSET")" "$ASSET"
  printf '%s  %s\n' "$(sha256_file "$SERVE/$SCRAPE_ASSET")" "$SCRAPE_ASSET"
} > "$SERVE/checksums.txt"

# A second release directory whose checksum is wrong, to exercise the mismatch refusal.
BAD="$WORK/bad"
mkdir -p "$BAD"
cp "$SERVE/$ASSET" "$BAD/$ASSET"
printf '%s  %s\n' "0000000000000000000000000000000000000000000000000000000000000000" "$ASSET" > "$BAD/checksums.txt"

cat > "$WORK/serve.py" <<'PY'
import functools
import http.server
import sys

root, portfile = sys.argv[1], sys.argv[2]
handler = functools.partial(http.server.SimpleHTTPRequestHandler, directory=root)
server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
with open(portfile, "w", encoding="utf-8") as fh:
    fh.write(str(server.server_address[1]))
server.serve_forever()
PY

python3 "$WORK/serve.py" "$WORK" "$WORK/port" > "$WORK/http.log" 2>&1 &
SERVER_PID=$!
tries=0
while [ ! -s "$WORK/port" ]; do
  tries=$((tries + 1))
  [ "$tries" -le 100 ] || fail "loopback HTTP server did not start"
  sleep 0.1
done
BASE="http://127.0.0.1:$(cat "$WORK/port")"

export HOME="$WORK/home"
mkdir -p "$HOME"

# ---------------------------------------------------------------------------
# Syntax checks
# ---------------------------------------------------------------------------
for script in "$STANDALONE" "$UNIFIED" "$ROOT/scripts/install_test.sh"; do
  sh -n "$script" || fail "sh -n rejected $script"
done
pass "shell syntax of install.sh, webtile-install.sh, install_test.sh"

# ---------------------------------------------------------------------------
# Standalone installer: scripts/install.sh
# ---------------------------------------------------------------------------
env NO_SETUP=1 VERSION="$VER" BASE_URL="$BASE/serve" INSTALL_DIR="$WORK/bin-standalone" \
  sh "$STANDALONE" --no-modify-path > "$WORK/out.log" 2>&1 || fail "standalone install failed"
[ -x "$WORK/bin-standalone/webtile-track" ] || fail "standalone install left no executable webtile-track"
grep -qF "installed webtile-track $VER" "$WORK/out.log" || fail "standalone install did not report the version"
pass "standalone install verifies the checksum and installs the binary"

env NO_SETUP=1 VERSION="$VER" BASE_URL="$BASE/bad" INSTALL_DIR="$WORK/bin-badsum" \
  sh "$STANDALONE" --no-modify-path > "$WORK/out.log" 2>&1 && fail "standalone accepted a checksum mismatch"
grep -qF 'SHA-256 mismatch' "$WORK/out.log" || fail "standalone mismatch message missing"
[ ! -e "$WORK/bin-badsum/webtile-track" ] || fail "standalone installed a binary after a checksum mismatch"
pass "standalone refuses a checksum mismatch and installs nothing"

: > "$SETUP_LOG"
env VERSION="$VER" BASE_URL="$BASE/serve" INSTALL_DIR="$WORK/bin-setup" \
  sh "$STANDALONE" --no-modify-path --yes --harness claude > "$WORK/out.log" 2>&1 || fail "standalone install with setup failed"
grep -qFx 'setup --yes --harness claude' "$SETUP_LOG" || fail "standalone did not forward setup flags: $(cat "$SETUP_LOG")"
pass "standalone forwards setup flags to webtile-track setup"

mkdir -p "$WORK/fakeid"
printf '#!/bin/sh\necho 0\n' > "$WORK/fakeid/id"
chmod 755 "$WORK/fakeid/id"
if env PATH="$WORK/fakeid:$PATH" NO_SETUP=1 VERSION="$VER" BASE_URL="$BASE/serve" INSTALL_DIR="$WORK/bin-root" \
  sh "$STANDALONE" --no-modify-path > "$WORK/out.log" 2>&1; then
  fail "standalone ran as root without ALLOW_ROOT"
fi
grep -qF 'refusing to run as root' "$WORK/out.log" || fail "root refusal message missing"
pass "standalone refuses to run as root"

mkdir -p "$WORK/bin-foreign"
printf '#!/bin/sh\necho not ours\n' > "$WORK/bin-foreign/webtile-track"
chmod 755 "$WORK/bin-foreign/webtile-track"
if env NO_SETUP=1 VERSION="$VER" BASE_URL="$BASE/serve" INSTALL_DIR="$WORK/bin-foreign" \
  sh "$STANDALONE" --no-modify-path > "$WORK/out.log" 2>&1; then
  fail "standalone overwrote a foreign file without FORCE"
fi
grep -qF 'does not appear to be webtile-track' "$WORK/out.log" || fail "foreign-file refusal message missing"
env NO_SETUP=1 FORCE=1 VERSION="$VER" BASE_URL="$BASE/serve" INSTALL_DIR="$WORK/bin-foreign" \
  sh "$STANDALONE" --no-modify-path > "$WORK/out.log" 2>&1 || fail "FORCE=1 did not overwrite the foreign file"
grep -qF 'install test stub' "$WORK/bin-foreign/webtile-track" || fail "FORCE=1 left the foreign file in place"
pass "standalone refuses a foreign file unless FORCE=1"

if env NO_SETUP=1 VERSION="$VER" BASE_URL="$BASE/serve" INSTALL_DIR="$WORK/go/bin" \
  sh "$STANDALONE" --no-modify-path > "$WORK/out.log" 2>&1; then
  fail "standalone wrote into a package-manager path without FORCE"
fi
grep -qF 'package-manager path' "$WORK/out.log" || fail "package-manager refusal message missing"
pass "standalone refuses a package-manager install path"

if sh "$STANDALONE" --add-to-path --no-modify-path > "$WORK/out.log" 2>&1; then
  fail "standalone accepted --add-to-path with --no-modify-path"
fi
pass "standalone rejects contradictory PATH flags"

# ---------------------------------------------------------------------------
# Unified installer: scripts/webtile-install.sh
# ---------------------------------------------------------------------------
sh "$UNIFIED" --list > "$WORK/out.log" 2>&1 || fail "--list failed"
for product in scrape focus search track; do
  grep -qE "^  $product +" "$WORK/out.log" || fail "--list omits the $product product"
done
grep -qF 'webtile-track' "$WORK/out.log" || fail "--list omits the webtile-track binary"
pass "--list shows all four catalog products"

if sh "$UNIFIED" --products bogus --dry-run > "$WORK/out.log" 2>&1; then
  fail "unified accepted an unknown product"
fi
grep -qF 'unknown product: bogus' "$WORK/out.log" || fail "unknown-product message missing"
pass "unified rejects an unknown product"

env VERSION_TRACK="$VER" BASE_URL_TRACK="$BASE/serve" HOME="$WORK/home" \
  sh "$UNIFIED" --products track --dir "$WORK/bin-u-dry" --dry-run > "$WORK/out.log" 2>&1 || fail "unified --dry-run failed"
grep -qF 'would install webtile-track' "$WORK/out.log" || fail "--dry-run did not preview webtile-track"
[ ! -e "$WORK/bin-u-dry/webtile-track" ] || fail "--dry-run wrote a binary"
pass "--dry-run previews the track install and writes nothing"

env VERSION="$VER" BASE_URL="$BASE/serve" HOME="$WORK/home" \
  sh "$UNIFIED" --products track --dir "$WORK/bin-u" --no-setup --no-modify-path > "$WORK/out.log" 2>&1 \
  || fail "unified --products track --no-setup failed"
[ -x "$WORK/bin-u/webtile-track" ] || fail "unified install left no executable webtile-track"
pass "unified installs track with --no-setup"

: > "$SETUP_LOG"
env VERSION="$VER" BASE_URL="$BASE/serve" HOME="$WORK/home" \
  sh "$UNIFIED" --products track --dir "$WORK/bin-u-setup" --no-modify-path --yes --update-check=on --harness claude \
  > "$WORK/out.log" 2>&1 || fail "unified install with setup failed"
grep -qFx 'setup --yes --update-check=on --harness claude' "$SETUP_LOG" \
  || fail "unified did not apply setup with the explicit update-check: $(cat "$SETUP_LOG")"
pass "unified applies setup with the explicit --update-check=on"

: > "$SETUP_LOG"
env VERSION="$VER" BASE_URL="$BASE/serve" HOME="$WORK/home" \
  sh "$UNIFIED" --products track --dir "$WORK/bin-u-d6" --no-modify-path --yes > "$WORK/out.log" 2>&1 \
  || fail "unified --yes install failed"
grep -qFx 'setup --yes --update-check=off' "$SETUP_LOG" \
  || fail "D6 violated: --yes without --update-check must leave the daily check off: $(cat "$SETUP_LOG")"
pass "D6: --yes without --update-check leaves the daily release check off"

env VERSION="$VER" BASE_URL="$BASE/serve" HOME="$WORK/home" \
  sh "$UNIFIED" --products track --dir "$WORK/bin-u-rm" --no-setup --no-modify-path > "$WORK/out.log" 2>&1 \
  || fail "unified install for the uninstall case failed"
[ -x "$WORK/bin-u-rm/webtile-track" ] || fail "uninstall case has no binary to remove"
: > "$SETUP_LOG"
env HOME="$WORK/home" sh "$UNIFIED" --uninstall track --dir "$WORK/bin-u-rm" --dry-run > "$WORK/out.log" 2>&1 \
  || fail "unified --uninstall --dry-run failed"
[ -x "$WORK/bin-u-rm/webtile-track" ] || fail "--uninstall --dry-run removed the binary"
env HOME="$WORK/home" sh "$UNIFIED" --uninstall track --dir "$WORK/bin-u-rm" --yes > "$WORK/out.log" 2>&1 \
  || fail "unified --uninstall track failed"
[ ! -e "$WORK/bin-u-rm/webtile-track" ] || fail "--uninstall track left the binary"
grep -qFx 'setup --undo --yes' "$SETUP_LOG" || fail "--uninstall did not run setup --undo: $(cat "$SETUP_LOG")"
pass "--uninstall track runs setup --undo and removes the binary"

if sh "$UNIFIED" --products track --yes --hooks bogus --dry-run > "$WORK/out.log" 2>&1; then
  fail "unified accepted an invalid --hooks value"
fi
grep -qF -- '--hooks must be on or off' "$WORK/out.log" || fail "invalid --hooks message missing"
pass "unified rejects an invalid --hooks value"

: > "$SETUP_LOG"
env VERSION="$VER" BASE_URL="$BASE/serve" HOME="$WORK/home" \
  sh "$UNIFIED" --products scrape,track --dir "$WORK/bin-u-multi" --no-modify-path --yes --hooks on --harness grok \
  > "$WORK/out.log" 2>&1 || fail "unified multi-product scrape,track --hooks on failed"
grep -qFx 'scrape-setup --yes --harness grok --update-check=off' "$SETUP_LOG" \
  || fail "scrape should not receive --hooks: $(cat "$SETUP_LOG")"
grep -qFx 'setup --yes --harness grok --update-check=off --hooks=on' "$SETUP_LOG" \
  || fail "track should receive --hooks=on and D6 --update-check=off: $(cat "$SETUP_LOG")"
pass "multi-product --hooks on forwards --hooks=on only to products that support it"

printf 'install_test: all checks passed\n'
