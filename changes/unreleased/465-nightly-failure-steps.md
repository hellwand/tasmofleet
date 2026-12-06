---
section: Changed
---
CI: the issue that a failed nightly or weekly run opens now names the step that failed in each failed job, and for a job that hit its timeout the step it was stopped in. The Home Assistant app job also prints the phase it stopped in (devcontainer start, Supervisor ready, install, readyz, backup, restore and so on), so the issue says where, not only that it failed. The body is built by `tools/failure-issue-body.sh`, which prints it for any past run without creating an issue (#465)
