#!/usr/bin/env bash
# Puts the result on the pull request. A later run of the same check updates the comment.
# Not being able to comment never fails the check.
set -uo pipefail

comment=$RUNNER_TEMP/prescale/comment.md
api=repos/$GITHUB_REPOSITORY/issues

give_up() {
  echo "::notice title=PreScale::Couldn't comment on the pull request. That is normal when it comes from a fork. Otherwise, give the job the permission 'pull-requests: write'. The result is in the job summary."
  exit 0
}

if ! command -v gh >/dev/null; then
  echo "::notice title=PreScale::Couldn't comment on the pull request, because this machine doesn't have GitHub's gh program. The result is in the job summary."
  exit 0
fi

# Look for the comment from last time. Anybody can write a comment that starts the same
# way, so it also has to be ours.
MARKER=$(head -n 1 "$comment")
export MARKER
# shellcheck disable=SC2016 # the dollar signs belong to GraphQL
query='query($owner: String!, $name: String!, $number: Int!, $endCursor: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      comments(first: 100, after: $endCursor) {
        pageInfo { hasNextPage endCursor }
        nodes { fullDatabaseId viewerDidAuthor author { __typename } body }
      }
    }
  }
}'
old=$(gh api graphql --paginate -f query="$query" \
  -f owner="${GITHUB_REPOSITORY%%/*}" -f name="${GITHUB_REPOSITORY#*/}" -F number="$PULL_REQUEST" \
  --jq '.data.repository.pullRequest.comments.nodes[]
    | select(.viewerDidAuthor or .author.__typename == "Bot")
    | select(.body | startswith(env.MARKER)) | .fullDatabaseId') || give_up
old=${old%%$'\n'*}

if [[ -n $old ]]; then
  gh api -X PATCH "$api/comments/$old" -F body=@"$comment" --jq '"updated " + .html_url' || give_up
elif [[ $STATUS == pass ]]; then
  echo "Everything passed, so there is nothing to say on the pull request."
else
  gh api -X POST "$api/$PULL_REQUEST/comments" -F body=@"$comment" --jq '"commented: " + .html_url' || give_up
fi
