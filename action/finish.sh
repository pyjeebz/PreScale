#!/usr/bin/env bash
# Ends the check with PreScale's own exit code.
set -euo pipefail

# The second line of the comment is its heading, which PreScale writes itself.
heading=$(sed -n '2s/^## //p' "$RUNNER_TEMP/prescale/comment.md")

if [[ $EXIT_CODE == 0 ]]; then
  echo "$heading"
elif [[ $EXIT_CODE == 4 && $ALLOW_INCONCLUSIVE == true ]]; then
  echo "::warning title=PreScale::$heading. The check passes because allow-inconclusive is set."
else
  echo "::error title=PreScale::$heading. The job summary has the details."
  exit "$EXIT_CODE"
fi
