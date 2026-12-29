#!/usr/bin/env bash
# Installs the release that goes with this version of the action.
set -euo pipefail

if [[ ${RUNNER_OS:-} == Windows ]]; then
  echo "::error title=PreScale::This action runs on Linux and macOS machines, not on Windows ones. Use runs-on: ubuntu-latest."
  exit 1
fi

if [[ -z ${PRESCALE_VERSION:-} && ${ACTION_REF:-} =~ ^v[0-9]+\.[0-9]+\.[0-9]+ ]]; then
  PRESCALE_VERSION=$ACTION_REF
fi
export PRESCALE_VERSION
PRESCALE_INSTALL_DIR=$RUNNER_TEMP/prescale/bin sh "$GITHUB_ACTION_PATH/install.sh"
