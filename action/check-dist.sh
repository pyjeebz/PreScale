#!/usr/bin/env bash
# Checks the archives that goreleaser left in dist, and installs one of them the way
# people do, from a web server on this machine. CI runs it before every release.
set -euo pipefail
cd "$(dirname "$0")/.."

tmp=$(mktemp -d)
server=
trap 'rm -rf "$tmp"; [[ -z $server ]] || kill "$server"' EXIT

for target in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64 windows_arm64; do
  mkdir "$tmp/$target"
  program=prescale
  if [[ $target == windows_* ]]; then
    program=prescale.exe
    unzip -q "dist/prescale_$target.zip" -d "$tmp/$target"
  else
    tar -xzf "dist/prescale_$target.tar.gz" -C "$tmp/$target"
  fi
  for file in "$program" LICENSE THIRD_PARTY_NOTICES.md README.md; do
    [[ -s $tmp/$target/$file ]] || { echo "$target has no $file"; exit 1; }
  done
  size=$(wc -c <"$tmp/$target/$program")
  echo "$target: $((size / 1000000)) MB"
  ((size < 25000000)) || { echo "the limit is 25 MB"; exit 1; }
done

mkdir -p "$tmp/web/latest"
cp -r dist "$tmp/web/latest/download"
port=${PORT:-23080}
python3 -m http.server "$port" --bind 127.0.0.1 --directory "$tmp/web" >/dev/null 2>&1 &
server=$!
curl --retry 20 --retry-delay 1 --retry-connrefused -fsS -o /dev/null "http://127.0.0.1:$port/"
PRESCALE_RELEASES_URL=http://127.0.0.1:$port PRESCALE_INSTALL_DIR=$tmp/bin sh <install.sh

start=$(date +%s%N)
"$tmp/bin/prescale" version
echo "started in $((($(date +%s%N) - start) / 1000000)) ms"
