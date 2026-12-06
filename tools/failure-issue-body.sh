#!/usr/bin/env bash
# The body of the issue for a failed scheduled run (_failure-issue.yml calls it; run it by hand to see what a past
# run would have reported: it only reads, it never creates or comments on an issue):
#   tools/failure-issue-body.sh <run id> <owner/repo>      e.g. 47540551124 hellwand/tasmofleet
# Lists the failed jobs, the failed tests their logs name and the commits on main since the last green scheduled
# run of the calling workflow. The workflow file, the head sha and the run URL come from the environment
# (WORKFLOW, SHA, RUN_URL, as the workflow sets them) or, by hand, from the run itself. Needs gh and jq.
set -euo pipefail

id=${1:?usage: failure-issue-body.sh <run id> <owner/repo>}
repo=${2:?usage: failure-issue-body.sh <run id> <owner/repo>}
export GH_REPO=$repo
token=${GH_TOKEN:-$(gh auth token)}

run=$(gh api "repos/$repo/actions/runs/$id")
workflow=${WORKFLOW:-$(jq -r .path <<<"$run")}
sha=${SHA:-$(jq -r .head_sha <<<"$run")}
run_url=${RUN_URL:-$(jq -r .html_url <<<"$run")}

printf 'Run: %s\n\nFailed jobs:\n\n' "$run_url"
# Per failed job: the failed tests from its log, Playwright's numbered detail blocks
# ("1) [chromium] > file > title") and Go's "--- FAIL: Test". Without them the job name stands alone.
# A job that is "cancelled" while its run was not is a job timeout: the caller reports only runs
# that nobody cancelled. It has no failed tests to read from its log, only the minutes it ran.
gh run view "$id" --json jobs | jq -r '.jobs[] | select(.conclusion == "failure" or .conclusion == "cancelled") | [.databaseId, .name, .conclusion, ((.completedAt | fromdateiso8601) - (.startedAt | fromdateiso8601) | . / 60 | floor)] | @tsv' |
	while IFS=$'\t' read -r jid name conclusion minutes; do
		if [ "$conclusion" = cancelled ]; then
			printf -- '- %s: cancelled after %s min, it hit its job timeout\n' "$name" "$minutes"
			continue
		fi
		printf -- '- %s\n' "$name"
		tests=$(curl -fsSL --max-time 60 -H "Authorization: Bearer $token" \
			"https://api.github.com/repos/$repo/actions/jobs/$jid/logs" 2>/dev/null |
			sed -E 's/\x1b\[[0-9;]*[A-Za-z]//g; s/^[^0-9]*[0-9T:.-]+Z //' |
			grep -E '^ *[0-9]+\) \[|--- FAIL:' |
			sed -E 's/^ *[0-9]+\) //; s/^ +//; s/ [─]+$//; s/ +$//' | sort -u | head -15 || true)
		if [ -n "$tests" ]; then printf '%s\n' "$tests" | sed 's/^/  - \x60/; s/$/\x60/'; fi
	done
prev=$(gh run list --workflow "$workflow" --branch main --event schedule --status success --limit 1 --json headSha | jq -r '.[0].headSha // empty')
if [ -n "$prev" ] && [ "$prev" != "$sha" ]; then
	printf '\nCommits on main since the last green scheduled run (%s):\n\n' "${prev:0:7}"
	gh api "repos/$repo/compare/$prev...$sha" | jq -r '.commits[] | "- " + .sha[0:7] + " " + (.commit.message | split("\n")[0])' | head -40 || true
fi
