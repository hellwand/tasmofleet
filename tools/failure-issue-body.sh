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
# Per failed job: the steps that failed (a job is often one long step, so the step says where), then from its log
# the failed tests, Playwright's numbered detail blocks ("1) [chromium] > file > title") and Go's "--- FAIL: Test",
# and the line "ha-app-devcontainer-test: FAILED in phase <name>" of the Home Assistant app job (#465). Without
# them the job name stands alone. A job that is "cancelled" while its run was not hit its job timeout: the caller
# reports only runs that nobody cancelled. It is listed with the minutes it ran and the step that the timeout
# stopped, and its log is read too: the phase line is written even when the script is stopped.
# The issue job has five minutes in all, so the logs get a budget: once it is spent, later jobs are listed without
# their log and say so (the job names and steps are still there).
budget=${LOG_BUDGET_SECONDS:-150}
gh run view "$id" --json jobs | jq -r '.jobs[] | select(.conclusion == "failure" or .conclusion == "cancelled") | .conclusion as $c | [.databaseId, .name, .conclusion, ((.completedAt | fromdateiso8601) - (.startedAt | fromdateiso8601) | . / 60 | floor), ([.steps[]? | select(.conclusion == "failure" or ($c == "cancelled" and .conclusion == "cancelled")) | "`" + .name + "`"] | join(", "))] | @tsv' |
	while IFS=$'\t' read -r jid name conclusion minutes steps; do
		if [ "$conclusion" = cancelled ]; then
			printf -- '- %s: cancelled after %s min, it hit its job timeout' "$name" "$minutes"
			if [ -n "$steps" ]; then printf ', stopped in step %s' "$steps"; fi
		else
			printf -- '- %s' "$name"
			if [ -n "$steps" ]; then printf ': failed in step %s' "$steps"; fi
		fi
		printf '\n'
		if [ "$SECONDS" -ge "$budget" ]; then
			printf '  - (log not read: the time for the logs was used up)\n'
			continue
		fi
		tests=$(curl -fsSL --max-time 60 -H "Authorization: Bearer $token" \
			"https://api.github.com/repos/$repo/actions/jobs/$jid/logs" 2>/dev/null |
			sed -E 's/\x1b\[[0-9;]*[A-Za-z]//g; s/^[^0-9]*[0-9T:.-]+Z //' |
			grep -E '^ *[0-9]+\) \[|--- FAIL:|^ha-app-devcontainer-test: FAILED in phase [A-Za-z ]+$' |
			sed -E 's/^ *[0-9]+\) //; s/^ +//; s/ [─]+$//; s/ +$//' | sort -u | head -15 || true)
		if [ -n "$tests" ]; then printf '%s\n' "$tests" | sed 's/^/  - \x60/; s/$/\x60/'; fi
	done
prev=$(gh run list --workflow "$workflow" --branch main --event schedule --status success --limit 1 --json headSha | jq -r '.[0].headSha // empty')
if [ -n "$prev" ] && [ "$prev" != "$sha" ]; then
	printf '\nCommits on main since the last green scheduled run (%s):\n\n' "${prev:0:7}"
	gh api "repos/$repo/compare/$prev...$sha" | jq -r '.commits[] | "- " + .sha[0:7] + " " + (.commit.message | split("\n")[0])' | head -40 || true
fi
