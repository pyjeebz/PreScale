#!/usr/bin/env bash
# Runs PreScale and writes the job summary. It always succeeds, so that the pull request
# can be commented on first. finish.sh passes or fails the check.
set -euo pipefail

work=$RUNNER_TEMP/prescale
mkdir -p "$work"
result=$work/result.json
comment=$work/comment.md

# Reads as "could not run" on the pull request, like PreScale's own errors.
refuse() {
  printf '{"schema_version":"1","status":"error","exit_code":2,"error":"%s"}\n' "$1" >"$result"
  code=2
}

prescale=${PRESCALE_BINARY:-$work/bin/prescale}
if ! prescale=$(command -v "$prescale"); then
  echo "::error title=PreScale::There is no program at the path given as binary."
  exit 1
fi
[[ $prescale == /* ]] || prescale=$PWD/$prescale

read -r -a args <<<"$(tr '\n' ' ' <<<"$PRESCALE_ARGS")"
code=0
case ${args[0]:-} in
  amplify | replay)
    if [[ -d $PRESCALE_FOLDER ]]; then
      (cd "$PRESCALE_FOLDER" && exec "$prescale" "${args[@]}" --json) >"$result" || code=$?
    else
      refuse "The folder given as working-directory doesn't exist."
    fi
    ;;
  *) refuse "The args of the action have to start with amplify or replay." ;;
esac

echo "::group::Result as JSON"
cat "$result"
echo "::endgroup::"

# A workflow can check several things. Each one keeps a comment of its own.
id=$(printf '%s\n' "$GITHUB_WORKFLOW" "$GITHUB_JOB" "$MATRIX" "$PRESCALE_FOLDER" "${args[*]:-}" | cksum | cut -d ' ' -f 1)
if ! "$prescale" comment --id "$id" <"$result" >"$comment"; then
  # It was killed, or it isn't PreScale. Never let that look like a pass.
  [[ $code != 0 ]] || code=3
  printf '<!-- prescale-comment:%s -->\n## PreScale could not run: it stopped without a result\n\nNothing was tested. The log of the check may say why.\n' "$id" >"$comment"
fi
cat "$comment" >>"$GITHUB_STEP_SUMMARY"

case $code in
  0) status=pass ;;
  1) status=fail ;;
  4) status=inconclusive ;;
  *) status=error ;;
esac
{
  echo "status=$status"
  echo "seed=$(sed -n 's/^  "seed": \([0-9]*\),*$/\1/p' "$result")"
  echo "exit-code=$code"
} >>"$GITHUB_OUTPUT"
