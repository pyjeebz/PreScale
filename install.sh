#!/bin/sh
# Installs PreScale for the current user. It never uses sudo.
#
#   curl -fsSL https://prescale.dev/install | sh
#
# Settings, all optional:
#   PRESCALE_VERSION       the release to install, such as v0.1.0 (default: the newest)
#   PRESCALE_INSTALL_DIR   where to put it (default: ~/.local/bin)
#   PRESCALE_RELEASES_URL  where releases are, for a mirror or a test
set -eu

fail() {
  echo "prescale: $1" >&2
  exit 1
}

has() { command -v "$1" >/dev/null 2>&1; }

# download <url> <file>
download() {
  if has curl; then
    curl -fsSL --retry 2 -o "$2" "$1"
  else
    wget -q -O "$2" "$1"
  fi
}

sha256() {
  if has sha256sum; then
    sha256sum "$1"
  else
    shasum -a 256 "$1"
  fi | cut -d ' ' -f 1
}

main() {
  case $(uname -s) in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    MINGW* | MSYS* | CYGWIN* | Windows*) fail "on Windows, run this in PowerShell instead: irm https://prescale.dev/install.ps1 | iex" ;;
    *) fail "there is no build for $(uname -s). PreScale runs on Linux, macOS and Windows" ;;
  esac
  case $(uname -m) in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) fail "there is no build for $(uname -m) processors, only for amd64 and arm64" ;;
  esac
  has curl || has wget || fail "this needs curl or wget"
  has sha256sum || has shasum || fail "this needs sha256sum or shasum, to check the download"

  dir=${PRESCALE_INSTALL_DIR:-}
  if [ -z "$dir" ]; then
    [ -n "${HOME:-}" ] || fail "HOME isn't set. Say where to install with PRESCALE_INSTALL_DIR"
    dir=$HOME/.local/bin
  fi

  releases=${PRESCALE_RELEASES_URL:-https://github.com/pyjeebz/PreScale/releases}
  version=${PRESCALE_VERSION:-}
  if [ -z "$version" ]; then
    url=$releases/latest/download
    missing="Can this machine reach GitHub? See $releases"
  else
    version=v${version#v}
    url=$releases/download/$version
    missing="Is there a release called $version? See $releases"
  fi
  file=prescale_${os}_$arch.tar.gz

  tmp=$(mktemp -d)
  new=
  trap 'rm -rf "$tmp" ${new:+"$new"}' EXIT
  trap 'exit 1' HUP INT TERM

  echo "downloading PreScale ${version:-(newest release)} for $os/$arch"
  download "$url/checksums.txt" "$tmp/checksums.txt" || fail "couldn't download $url/checksums.txt. $missing"
  download "$url/$file" "$tmp/$file" || fail "couldn't download $url/$file. $missing"

  want=$(awk -v file="$file" '$2 == file { print $1 }' "$tmp/checksums.txt")
  got=$(sha256 "$tmp/$file")
  [ -n "$want" ] || fail "checksums.txt doesn't list $file, so the download can't be checked. Nothing was installed"
  [ "$want" = "$got" ] || fail "the checksum of $file is wrong. Nothing was installed
  want $want
  got  $got"

  tar -xzf "$tmp/$file" -C "$tmp" prescale || fail "$file doesn't hold the prescale program. Nothing was installed"
  "$tmp/prescale" version >/dev/null || fail "the downloaded program doesn't run. Either it isn't for this machine, or programs in $tmp aren't allowed to run; then set TMPDIR to another folder. Nothing was installed"

  # Swap the program in one step. A coding agent may be running the old one.
  mkdir -p "$dir" || fail "couldn't make the folder $dir"
  new=$dir/.prescale.$$
  { cp "$tmp/prescale" "$new" && chmod 755 "$new" && mv -f "$new" "$dir/prescale"; } || fail "couldn't write to $dir. Choose another folder with PRESCALE_INSTALL_DIR"

  echo "installed $("$dir/prescale" version) in $dir"
  found=$(command -v prescale || true)
  case :$PATH: in
    *:"$dir":*)
      [ "$found" = "$dir/prescale" ] || echo "note: another prescale comes first on your PATH: $found"
      ;;
    *)
      echo "note: $dir isn't on your PATH. Add this line to your shell's settings:"
      echo "  export PATH=\"$dir:\$PATH\""
      ;;
  esac
}

# Everything is in main, so that a download cut off half way does nothing.
main
