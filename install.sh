#!/bin/bash
# Installs pr-review for the current user, on macOS and Linux.
#
#   curl -fsSL https://raw.githubusercontent.com/oNguyenNgocTrung/pr-review/main/install.sh | bash
#   ./install.sh                 the same, from a clone
#   ./install.sh --from-source   build this clone with Go instead of downloading
#   ./install.sh check           say what the installed pr-review still needs
#
# pr-review update runs it too, with --replace <file>: it then replaces that file,
# prints the version of the new one alone on standard output, and ends there.
#
# It writes one file, pr-review in ~/.local/bin, and then runs pr-review doctor,
# whose exit code it ends with. It uses no sudo, installs nothing else and logs
# in to nothing. Run it again to update.
#
# Environment:
#   PR_REVIEW_VERSION        the release to install, such as v0.1.0 (default: the latest)
#   PR_REVIEW_BIN_DIR        the folder to install in (default: ~/.local/bin)
#   PR_REVIEW_DOWNLOAD_BASE  where the releases are, to download from elsewhere: it
#                            must hold latest/download/<file> and download/<version>/<file>
#
# It runs on bash 3.2. Everything is in functions, and the last line starts it,
# so a download that was cut off runs nothing.

say() { printf '%s\n' "$*"; }

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

usage() {
  cat <<'USAGE'
usage:
  ./install.sh                 install the latest release, or update to it
  ./install.sh --from-source   build this clone with Go and install that
  ./install.sh check           say what the installed pr-review still needs

environment: PR_REVIEW_VERSION (a release, such as v0.1.0), PR_REVIEW_BIN_DIR
(default ~/.local/bin), PR_REVIEW_DOWNLOAD_BASE (another address
that holds the releases)
USAGE
}

need() {
  command -v "$1" >/dev/null 2>&1 || die "$1 is needed and was not found: install it, then run this again"
}

# is_pr_review <file>: Go writes the path of the command into every binary, so
# the file is recognised without running it.
is_pr_review() {
  [ -f "$1" ] && LC_ALL=C grep -aqF $'path\tgithub.com/oNguyenNgocTrung/pr-review/cmd/pr-review' "$1"
}

# fetch <address> <file>: returns 1 when nothing is at the address. It gives up
# on a server that does not answer or stalls, not on a slow download.
fetch() {
  local status code=0
  status=$(curl -fsSL --proto-redir '=https' --connect-timeout 15 --speed-limit 100 --speed-time 30 -o "$2" -w '%{http_code}' "$1" 2>"$tmp/curl.err") || code=$?
  [ "$code" -eq 0 ] && return 0
  # 37: no such file, for a file:// address.
  if [ "$status" = 404 ] || [ "$code" -eq 37 ]; then
    return 1
  fi
  die "cannot download $1: $(cat "$tmp/curl.err")"
}

sha256() {
  local sum
  if command -v sha256sum >/dev/null 2>&1; then
    sum=$(sha256sum <"$1")
  else
    sum=$(shasum -a 256 <"$1")
  fi
  say "${sum%% *}"
}

# platform prints <os>_<arch> as the archives are named.
platform() {
  local os arch
  case $(uname -s) in
    Darwin) os=darwin ;;
    Linux) os=linux ;;
    *) die "$(uname -s) is not supported: pr-review runs on macOS and Linux (on Windows, use WSL)" ;;
  esac
  case $(uname -m) in
    x86_64 | amd64) arch=amd64 ;;
    arm64 | aarch64) arch=arm64 ;;
    *) die "$(uname -m) is not supported: there are builds for amd64 and arm64" ;;
  esac
  say "${os}_$arch"
}

# download leaves the released binary in $tmp/pr-review, once its archive has
# the published checksum.
download() {
  local base version from archive want="" sum name
  # On its own line: the exit of a failed $(...) must end the script.
  archive=$(platform)
  archive=pr-review_$archive.tar.gz
  need curl
  need tar
  command -v sha256sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1 ||
    die "sha256sum or shasum is needed to check the download, and neither was found"

  base=${PR_REVIEW_DOWNLOAD_BASE:-https://github.com/oNguyenNgocTrung/pr-review/releases}
  base=${base%/}
  version=${PR_REVIEW_VERSION:-}
  case $version in
    "") from=$base/latest/download ;;
    v[0-9]*) from=$base/download/$version ;;
    *) die "PR_REVIEW_VERSION must be the tag of a release, such as v0.1.0, not \"$version\"" ;;
  esac
  case $version in
    *[!A-Za-z0-9.+-]*) die "PR_REVIEW_VERSION must be the tag of a release, such as v0.1.0, not \"$version\"" ;;
  esac

  say "Downloading $from/$archive"
  if ! fetch "$from/checksums.txt" "$tmp/checksums.txt"; then
    [ -z "$version" ] || die "there is no release $version at $base"
    die "no release yet at $base"
  fi
  while read -r sum name; do
    if [ "${name#\*}" = "$archive" ]; then want=$sum; fi
  done <"$tmp/checksums.txt"
  [ -n "$want" ] || die "the release has no $archive"
  fetch "$from/$archive" "$tmp/$archive" || die "the release has no $archive"
  sum=$(sha256 "$tmp/$archive")
  [ "$sum" = "$want" ] ||
    die "$archive does not have the published checksum: nothing was installed. Run this again; if it fails again, do not use the file"
  tar -xzf "$tmp/$archive" -C "$tmp" pr-review
}

# build leaves the binary of this clone in $tmp/pr-review.
build() {
  local src=${BASH_SOURCE[0]:-} key wanted="" have
  [ -n "$src" ] && [ -f "$src" ] || die "--from-source works in a clone only: git clone it, then run ./install.sh --from-source there"
  src=$(cd "$(dirname "$src")" && pwd)
  [ -f "$src/go.mod" ] && [ -d "$src/cmd/pr-review" ] || die "--from-source works in a clone only, and $src is not one"
  while read -r key have; do
    if [ "$key" = go ]; then wanted=$have; fi
  done <"$src/go.mod"
  command -v go >/dev/null 2>&1 || die "Go $wanted or later is needed to build: install it (https://go.dev/dl/), or run this without --from-source"
  # The Go that is installed, not one it would download for this go.mod.
  have=$(cd / && GOTOOLCHAIN=local go env GOVERSION)
  new_enough "${have#go}" "$wanted" ||
    die "Go $wanted or later is needed to build, and this is ${have#go}: update it (https://go.dev/dl/), or run this without --from-source"
  say "Building $src"
  (cd "$src" && GOTOOLCHAIN=local go build -o "$tmp/pr-review" ./cmd/pr-review)
}

# new_enough <version> <wanted> compares the first two numbers.
new_enough() {
  local major=${1%%.*} minor=${1#*.} want_major=${2%%.*} want_minor=${2#*.}
  minor=${minor%%[!0-9]*} want_minor=${want_minor%%[!0-9]*}
  case $major in "" | *[!0-9]*) return 0 ;; esac # a development version of Go
  [ "$major" -gt "$want_major" ] || { [ "$major" -eq "$want_major" ] && [ "${minor:-0}" -ge "$want_minor" ]; }
}

# refuse_foreign <target> stops before a file that is not pr-review is lost.
refuse_foreign() {
  if [ -e "$1" ] || [ -L "$1" ]; then
    is_pr_review "$1" || die "$1 is there and is not pr-review: move it away, or choose another folder with PR_REVIEW_BIN_DIR"
  fi
}

# path_help <folder> says how to add the folder to PATH, when it is not there.
path_help() {
  local dir=$1 file entry rest=$PATH:
  while [ -n "$rest" ]; do
    entry=${rest%%:*} rest=${rest#*:}
    # -ef: the same folder, also when it is written with a slash at its end.
    if [ -n "$entry" ] && [ "$entry" -ef "$dir" ]; then return 0; fi
  done
  # The variable is for the shell that reads the line, not for this one.
  # shellcheck disable=SC2016
  case $dir in "$HOME"/*) dir='$HOME'${dir#"$HOME"} ;; esac
  say ""
  say "$1 is not on your PATH, so your shell will not find pr-review."
  case ${SHELL:-} in
    */fish)
      say "Run this once, then open a new terminal:"
      say "  fish_add_path \"$dir\""
      return 0
      ;;
    */zsh) file=" (~/.zshrc)" ;;
    */bash) if [ "$(uname -s)" = Darwin ]; then file=" (~/.bash_profile)"; else file=" (~/.bashrc)"; fi ;;
    *) file="" ;;
  esac
  say "Add this line to the startup file of your shell$file, then open a new terminal:"
  say "  export PATH=\"$dir:\$PATH\""
}

# put <target> moves $tmp/pr-review to the target, once it has shown that it runs
# and is pr-review, and sets version, a variable of main, to what it printed.
put() {
  local target=$1 dir
  dir=$(dirname "$target")
  # Next to the target first: a rename replaces a binary that is running.
  staged=$dir/.pr-review.$$
  cp "$tmp/pr-review" "$staged"
  chmod 755 "$staged"
  version=$("$staged" version </dev/null) || die "the new pr-review does not run on this machine: $dir was left as it is"
  is_pr_review "$staged" || die "the new file is not pr-review: $dir was left as it is"
  mv -f "$staged" "$target"
  say "Installed pr-review $version in $dir"
}

# doctor <binary> ends the script with the code of its doctor.
doctor() {
  local code=0
  "$1" doctor </dev/null || code=$?
  exit "$code"
}

check() {
  local found
  if is_pr_review "$1"; then doctor "$1"; fi
  found=$(command -v pr-review 2>/dev/null) || found=""
  if [ -n "$found" ] && is_pr_review "$found"; then doctor "$found"; fi
  die "pr-review is not installed: run ./install.sh"
}

main() {
  # Another sh, such as the dash of Ubuntu, reads the script this far.
  if [ -z "${BASH_VERSION:-}" ]; then
    say "error: this script needs bash, and was started by another shell. Run one of:" >&2
    say "  curl -fsSL https://raw.githubusercontent.com/oNguyenNgocTrung/pr-review/main/install.sh | bash" >&2
    say "  ./install.sh" >&2
    exit 1
  fi
  set -euo pipefail
  local mode=${1:-} dir target version=""
  if [ "$#" -gt 1 ] && [ "$mode" != --replace ]; then
    usage >&2
    exit 1
  fi
  case $mode in
    --replace) case ${2:-} in /*) ;; *) die "--replace needs the full path of a file" ;; esac ;;
    "" | --from-source | check) ;;
    -h | --help)
      usage
      exit 0
      ;;
    *)
      usage >&2
      exit 1
      ;;
  esac
  # With --replace the target is given, and dir is not used.
  [ "$mode" = --replace ] || [ -n "${HOME:-}" ] || die "HOME is not set"
  dir=${PR_REVIEW_BIN_DIR:-${HOME:-}/.local/bin}
  case $dir in /*) ;; *) dir=$PWD/$dir ;; esac
  [ "$dir" = / ] || dir=${dir%/}
  if [ "$mode" = check ]; then check "$dir/pr-review"; fi
  target=$dir/pr-review
  if [ "$mode" = --replace ]; then
    target=$2
    exec 3>&1 1>&2 # what is said goes to standard error
  fi

  refuse_foreign "$target"
  tmp=$(mktemp -d)
  staged=""
  trap 'rm -rf "$tmp"; [ -z "$staged" ] || rm -f "$staged"' EXIT
  if [ "$mode" = --from-source ]; then build; else download; fi
  if [ "$mode" = --replace ]; then
    put "$target"
    say "$version" >&3
    exit 0
  fi
  mkdir -p "$dir"
  put "$target"
  path_help "$dir"
  say ""
  say "What a Round needs, as pr-review doctor sees it:"
  doctor "$target"
}

main "$@"
