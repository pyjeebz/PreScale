#!/usr/bin/env bash
# Publishes prescale.dev, which also serves the installers.
#
#   site/deploy.sh          a preview, to look at first
#   site/deploy.sh --prod   the real site, and then checks that it serves this version
#   site/deploy.sh --check  only the check
#
# Run it after changing install.sh, install.ps1, docs/llms.txt or anything in site. The
# Vercel project isn't connected to GitHub, so nothing else publishes them.
set -euo pipefail
cd "$(dirname "$0")/.."

# The installers live in one place, so they are copied only now.
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
cp site/{index.html,404.html,favicon.svg,robots.txt,sitemap.xml,vercel.json} site/google*.html "$out"
cp install.sh "$out/install"
cp install.ps1 "$out"
blob=https://github.com/pyjeebz/PreScale/blob/main
sed "s|](../README.md)|]($blob/README.md)|; s|](reference.md)|]($blob/docs/reference.md)|" docs/llms.txt >"$out/llms.txt"

case ${1:-} in
  --check) ;;
  --prod | "")
    vercel link --yes --project prescale --scope pyjeebzs-projects --cwd "$out" >/dev/null 2>&1
    vercel deploy --yes --scope pyjeebzs-projects --cwd "$out" "$@"
    [[ ${1:-} == --prod ]] || exit 0
    ;;
  *)
    echo "usage: site/deploy.sh [--prod | --check]" >&2
    exit 2
    ;;
esac

# It takes a while until all of Vercel serves the new version.
for page in install install.ps1 llms.txt index.html; do
  for try in {1..12}; do
    if curl -fsSL "https://prescale.dev/${page#index.html}" | cmp -s - "$out/$page"; then
      continue 2
    fi
    ((try == 12)) || sleep 5
  done
  echo "prescale.dev/${page#index.html} isn't this version" >&2
  exit 1
done
echo "prescale.dev serves this version"
