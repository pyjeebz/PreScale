#!/usr/bin/env bash
# Builds PreScale for the playground. It needs Go. Run it once before "npm run dev", and
# again after a change to the scheduler or the rules. site/deploy.sh runs it too.
set -euo pipefail
cd "$(dirname "$0")/../.."
to=landing-page/public/engine
GOOS=js GOARCH=wasm go build -trimpath -ldflags '-s -w' -o "$to/prescale.wasm" ./cmd/playground
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" "$to/"
