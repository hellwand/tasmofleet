# Pull requests, the protected main, branches and worktrees

Part of the working guide: start at [CLAUDE.md](../../CLAUDE.md).

## Pull requests and the protected main

`main` is protected on GitHub by two rulesets. The ruleset `main: CI must be green (no bypass)`
(#709, #787) has no bypass actors, so it binds everyone, the maintainer and repository admins
included: the status check `required` from `pr.yml` (strict), signed commits, linear history, no
force pushes, no deletion. The ruleset `main` repeats those rules and adds the PR rule; repository
admins bypass it, and that bypass is used only for the PR rule, so the maintainer can land a PR
by pushing its head (the other rules still hold through the first ruleset). Every change,
docs-only ones included, goes through a pull request: branch, push, open a PR against `main`,
wait until CI is green on the PR, then the maintainer merges it **fast-forward only** by
pushing the PR head to `main`, so the commits keep their own signatures:

```sh
git fetch origin && git rebase origin/main   # if main moved: rebase, re-sign, push, wait for CI again
git push origin <branch>:main                # ff push of the green PR head; GitHub marks the PR merged
```

Only repository admins may push to `main` (bypass of the PR rule in the ruleset `main`), and only a
signed, fast-forward commit whose `required` check is green: the no-bypass ruleset makes GitHub
refuse the push (`GH013`) otherwise, until `required` has passed on exactly the pushed commit. In a merge train
that is the train's tip, the PR head that ran CI ([Merge train](#merge-train)). If `main` moved, the branch is rebased (and re-signed), pushed and must be green
again before the fast-forward push; there is no other merge path.

**Emergency repair** (a force push, an unsigned fix, or a fix that cannot get a green `required` first):
only a repository admin (the maintainer) can do it, by setting the ruleset `main: CI must be green (no bypass)`
to disabled deliberately (Settings, Rules, Rulesets, or
`gh api -X PUT repos/hellwand/tasmofleet/rulesets/27149159 -f enforcement=disabled`). That switches off all five of its rules at once (CI gate, signatures, linear history, no force push, no deletion), and the admin bypasses `main`, so nothing guards `main` until it is back on. Make the one repair, then switch it back on right away with
`gh api -X PUT repos/hellwand/tasmofleet/rulesets/27149159 -f enforcement=active`; then
`gh api repos/hellwand/tasmofleet/rules/branches/main` must list all five rules from it again. The ruleset `main`
stays on throughout: its other rules do not bind the admin anyway. Never merge through the GitHub
button: the only method enabled there is rebase, and GitHub's rebase commits are unsigned, so
the ruleset rejects them.
`pr.yml` runs the FAST tier on every PR: a `changes` job detects docs-only PRs (heavy jobs
skipped), PRs that touch a `SAFETY` package (race and diff coverage added) or Go code (revert check added), and the final `required`
job passes only when every job that had to run passed; a skip counts only when the PR did
not ask for that job; the link check, the migration guard, the release section guard and the changelog fragment check must always succeed, and so must the image build check when the PR touches what the image reads (Dockerfile, module files, the HA app folder); the HA app image is built next to it (`_ha-app.yml`) and never gates the merge. No approvals are required (single maintainer). Release tags are still pushed
directly, on a green commit of `main`; once pushed, a `v*` tag cannot be moved or deleted (see
[releasing](releasing.md)).

**Waiting for CI:** `tools/ci-wait.sh <pr> [max-minutes]` (#774). Never `gh pr checks --required --watch`: it ends at
once, and reads like success, while the job `required` is not registered yet. The script first waits until checks are
registered, then polls in slices of at most 9 minutes (default limit: 9, one slice, which fits one tool call (run it with the tool timeout at 10 minutes, or in the background); a longer
limit belongs in a background run) and prints one line on stdout, `required=<success|failure|pending|none> sha=<head>`.
Exit 0 means only: `required` of `pr.yml` is green on that head. Failure exits 1; `pending` or `none` at the limit exit 8:
run it again. It re-reads the head of the PR around every reading, so a push during the wait is not mistaken for the
result of the old head; compare `sha=` with the commit you meant to check.

## Merge train

A merge train lands several PRs with one `required` run and one fast-forward push.

- **Building it:** the members are combined in order on one branch, each member's commits rebased or cherry-picked on top of
  the previous one (a PR stacked on the previous member's branch already has that shape). The head of that branch is the
  train's tip, and the PR of the tip is the one whose CI counts.
- **Green:** every member is green and reviewed on its own before it joins. After the train is built, `required` must be green
  on the tip; that run is what the ruleset checks when the maintainer pushes the tip to `main`.
- **Closing the members:** after the push GitHub marks as merged every PR whose head commit is now in `main` (stacked members
  and the tip). A member whose commits were cherry-picked got new commit ids and stays open: the maintainer closes it with a
  link to the tip PR and deletes its branch on origin (GitHub deletes only the branches of merged PRs), and `tools/wt.sh done` still recognises its branch by patch (see below).
- **The release commit** is not a member: it goes into its own release PR after the train has landed ([releasing](releasing.md)).

## Security alerts and advisories

Every open code-scanning alert (Security, Code scanning) and every advisory report in triage or draft (Security,
Advisories) is triaged as soon as it appears, not at release time. A real finding gets an issue (labels `bug` +
`security` + area; credentials or secrets go into the current milestone) or a fix. A false positive is dismissed on
GitHub with a concrete reason, plus a cleanup issue when a small code change would avoid it. A red CodeQL check on a
PR is triaged before the PR lands, not waved through. An outside report sent as a private advisory is accepted by
moving it from triage to draft, fixed in a patch release and published after the fixed image is out. The release gate
is in [releasing](releasing.md).

## Branches and worktrees

### Names

A branch name says what the branch is for, and its worktree has the same name: `.claude/worktrees/<branch>`.

| Branch | For | Example |
| --- | --- | --- |
| `<type>-<issue>-<slug>` | a change; type is `feat`, `fix`, `docs`, `ci`, `chore`, `refactor` or `test`. Without an issue the number is left out | `feat-1732-group-by-location`, `fix-nightly-0620` |
| `train-<NNNN>` | the merge train of a version, digits without dots | `train-0660` for 0.66.0 |
| `release-<NNNN>` | the release PR of a version | `release-0660` |
| `renovate/<group>` | made by Renovate, name left as it is | `renovate/go-modules` |
| `claude/<name>` | made by the Claude app for a session, name left as it is. A session that starts a change of its own makes a branch with `tools/wt.sh new` | `claude/project-thread-3hmxpr` |

Lower case letters, digits and hyphens; no slash, no dot. `tools/wt.sh new` refuses any other name for a new branch.
Outside contributors name the branches of their forks as they like. Tags stay `v<version>`.

### Cleaning up

After a pull request is merged into `main`, its branch is deleted on origin and the
local worktree and branch are removed. Before deleting, check containment:
`git cherry origin/main <branch>` shows only `-` lines, or the branch's diff against
`main` is empty (rebased or squashed work). Branches with uncontained changes are never
deleted silently.

**The script:** `tools/wt.sh` (#775) does this, so it is not retyped in every brief. `tools/wt.sh new <topic> [base]` fetches and creates
`.claude/worktrees/<topic>` (inside the main clone, git-ignored) on a new branch `<topic>` from `origin/main` (or `base`), without upstream, and takes only a name of the scheme above; `tools/wt.sh list` shows every worktree with
branch, head and whether its branch is contained in `origin/main`; `tools/wt.sh done <topic>` removes the worktree and the local branch only when
the tree is clean (untracked files count) and every commit of the branch has its patch on `origin/main` (`git cherry`, so a rebase or a
cherry-picked merge train counts although the commit ids differ, where `git branch -d` refuses). Otherwise it lists what is missing and removes
nothing; if `git cherry` itself fails, containment is unknown and it removes nothing. A merge commit that `origin/main` does not contain counts as
missing (`git cherry` compares only non-merge commits, so a conflict resolution inside a merge would otherwise go unseen). The branch is deleted only
at the tip that was checked. Ignored files in the worktree (`data/`, `.notes/`, `*.db`, `.env`) are deleted with it; one that contains another worktree is refused.
Run it from the main clone or any worktree, but not from inside the worktree being removed. It never touches the working tree of the main
checkout and never deletes a remote branch (that stays with the maintainer's merge). A squash merge whose result is not a patch of the branch is
not recognised: check it by hand (the diff of the branch against `origin/main` is empty).
