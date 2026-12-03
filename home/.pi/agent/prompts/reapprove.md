---
description: Re-approve PRs that only changed by rebase or by applying my recommendations (dev-reapprove)
argument-hint: "[once|loop] [owner/repo|all]"
---
Use the dev-reapprove skill in ${1:-once} mode. Repository: ${2:-not specified; if this directory is an in-scope checkout, ask whether to watch only it or every repository in scope}. Show the machine profile and scope, sweep and compare first, then ask me which of the qualifying PRs to approve. In loop mode, handle monitor, hold and release requests from other sessions between sweeps.
