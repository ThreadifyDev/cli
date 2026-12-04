#!/bin/sh
# Download a verified Threadify CLI release. Requires curl, tar/unzip and a SHA-256 tool.
set -eu

fail() { printf 'Error: %s\n' "$*" >&2; exit 1; }
usage() {
  cat <<'EOF'
Install the Threadify CLI (threadify).

Usage: sh install.sh [--version VERSION] [--bin-dir DIR]

  --version VERSION  Stable release (e.g. v0.1.0 or 0.1.0); default: latest
  --bin-dir DIR      Binary directory; default: $HOME/.local/bin
  --help             Show this help

Supports Apple Silicon macOS, x86-64 Linux and x86-64 Windows (Git Bash).
Does not start services or edit shell profiles.
EOF
}

version=latest
bin_dir=${HOME:?HOME is required}/.local/bin
while [ "$#" -gt 0 ]; do
  case "$1" in
    --version|--bin-dir)
      [ "$#" -ge 2 ] && [ -n "$2" ] || fail "$1 requires a value"
      case "$1" in
        --version) version=$2 ;;
        --bin-dir) bin_dir=$2 ;;
      esac
      shift 2 ;;
    --help|-h) usage; exit 0 ;;
    *) fail "Unknown option: $1 (use --help)" ;;
  esac
done

command -v curl >/dev/null 2>&1 || fail 'curl is required'
os=$(uname -s)
arch=$(uname -m)
case "$os:$arch" in
  Darwin:arm64) target=darwin_arm64; extension=tar.gz; binary=threadify ;;
  Linux:x86_64|Linux:amd64) target=linux_amd64; extension=tar.gz; binary=threadify ;;
  MINGW*:x86_64|MSYS*:x86_64|CYGWIN*:x86_64) target=windows_amd64; extension=zip; binary=threadify.exe ;;
  *) fail "No release binary for $os/$arch. Available: macOS arm64, Linux amd64, Windows amd64." ;;
esac
if [ "$extension" = zip ]; then
  command -v unzip >/dev/null 2>&1 || fail 'unzip is required on Windows (Git Bash)'
else
  command -v tar >/dev/null 2>&1 || fail 'tar is required'
fi
if command -v sha256sum >/dev/null 2>&1; then
  hash_tool=sha256sum
elif command -v shasum >/dev/null 2>&1; then
  hash_tool=shasum
else
  fail 'sha256sum or shasum is required to verify the download'
fi

release_root=https://github.com/ThreadifyDev/cli/releases
if [ "$version" = latest ]; then
  # Follow GitHub's canonical release redirect; no JSON parser or GitHub token is needed.
  resolved=$(curl --proto '=https' --proto-redir '=https' --tlsv1.2 --fail --silent --show-error --location --retry 3 --connect-timeout 15 --max-time 120 --output /dev/null --write-out '%{url_effective}' "$release_root/latest") || fail 'Could not resolve the latest release'
  case "$resolved" in
    "$release_root"/tag/v*) version=${resolved##*/} ;;
    *) fail 'The latest release did not resolve to a CLI version; use --version' ;;
  esac
fi
version=${version#v}
printf '%s\n' "$version" | grep -Eq '^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$' || fail 'Version must be a stable release such as v0.1.0'
archive=threadify-cli_${version}_${target}.${extension}
download_root=$release_root/download/v$version

work=$(mktemp -d "${TMPDIR:-/tmp}/threadify-cli-install.XXXXXX") || fail 'Cannot create temporary directory'
staged=
cleanup() {
  if [ -n "$staged" ]; then rm -f "$staged"; fi
  rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
download() {
  curl --proto '=https' --proto-redir '=https' --tlsv1.2 --fail --silent --show-error --location --retry 3 --connect-timeout 15 --max-time 600 --output "$2" "$1" || fail "Download failed: $1"
}

printf 'Downloading Threadify CLI v%s (%s)…\n' "$version" "$target"
download "$download_root/$archive" "$work/$archive"
download "$download_root/checksums.txt" "$work/checksums.txt"
expected=$(awk -v name="$archive" '$2 == name || $2 == "*" name {print $1}' "$work/checksums.txt")
printf '%s\n' "$expected" | grep -Eq '^[0-9a-fA-F]{64}$' || fail 'Missing or ambiguous archive checksum'
[ "$(printf '%s\n' "$expected" | wc -l | tr -d ' ')" = 1 ] || fail 'Duplicate archive checksum'
if [ "$hash_tool" = sha256sum ]; then
  actual=$(sha256sum "$work/$archive" | awk '{print $1}')
else
  actual=$(shasum -a 256 "$work/$archive" | awk '{print $1}')
fi
[ "$actual" = "$(printf '%s' "$expected" | tr 'A-F' 'a-f')" ] || fail 'Checksum verification failed; nothing was installed'

mkdir "$work/extracted"
# Extract only the expected executable, never arbitrary archive paths.
if [ "$extension" = zip ]; then
  unzip -q "$work/$archive" "$binary" -d "$work/extracted" || fail 'Could not extract the CLI binary'
else
  tar -xzf "$work/$archive" -C "$work/extracted" "$binary" || fail 'Could not extract the CLI binary'
fi
[ -f "$work/extracted/$binary" ] && [ ! -L "$work/extracted/$binary" ] || fail "Invalid release file: $binary"

# Stage the binary on the destination filesystem so replacement is atomic.
mkdir -p "$bin_dir" || fail 'Cannot create the binary directory; choose a writable --bin-dir'
bin_dir=$(cd "$bin_dir" && pwd)
[ ! -d "$bin_dir/$binary" ] || fail "Binary destination is a directory: $bin_dir/$binary"
staged=$(mktemp "$bin_dir/.threadify-cli-install.XXXXXX") || fail 'Cannot stage the binary'
cp "$work/extracted/$binary" "$staged"
chmod 755 "$staged"
mv -f "$staged" "$bin_dir/$binary" || fail 'Cannot replace the binary; stop a running threadify before upgrading'
staged=
printf '\nInstalled Threadify CLI v%s at %s\n' "$version" "$bin_dir/$binary"
case :${PATH:-}: in
  *:"$bin_dir":*) ;;
  *) printf 'Add %s to PATH to run threadify from any directory.\n' "$bin_dir" ;;
esac
