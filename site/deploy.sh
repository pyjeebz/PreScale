#!/usr/bin/env bash
# Publishes prescale.dev, which also serves the installers.
#
#   site/deploy.sh          a preview, to look at first
#   site/deploy.sh --prod   the real site, and then checks that it serves this version
#   site/deploy.sh --check  only the check
#
# Run it after changing install.sh, install.ps1, docs/llms.txt, landing-page or site, or the
# scheduler or the rules, which the playground runs. The Vercel project isn't connected to
# GitHub, so nothing else publishes them. It needs Go and Node.
set -euo pipefail
cd "$(dirname "$0")/.."

out=$(mktemp -d)
build=$(mktemp -d)
trap 'rm -rf "$out" "$build"' EXIT

# These live in one place, so they are copied only now.
cp install.sh "$out/install"
cp install.ps1 docs/llms.txt "$out"
pages=(install install.ps1 llms.txt)

case ${1:-} in
  --check) ;;
  --prod | "")
    landing-page/scripts/engine.sh
    # The page is built from a copy, because a build would break a dev server that is running.
    tar -C landing-page --exclude=./node_modules --exclude=./.next --exclude=./out -cf - . | tar -C "$build" -xf -
    (cd "$build" && npm ci --no-audit --no-fund --loglevel=error && NEXT_TELEMETRY_DISABLED=1 npm run build) >&2
    cp -r "$build/out/." "$out"
    cp site/{404.html,robots.txt,sitemap.xml,vercel.json} site/google*.html "$out"
    # These differ in each build or need one, so --check can't compare them.
    pages+=(index.html engine/worker.js engine/wasm_exec.js engine/prescale.wasm)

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
for page in "${pages[@]}"; do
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
