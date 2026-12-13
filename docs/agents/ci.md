# CI notes

Workflow layout: `ci.yml` (lint, per-system `build-shards.yml` calls, gate jobs), see CLAUDE.md "Build and Test".

## Darwin is advisory on PRs, alerted on main

- `build (aarch64-darwin, macos-15)` is not a required check: it ran 16-25 min per PR and held PR chains open. It still runs on PRs and on every push to main; a PR's darwin failure is visible on the PR only.
- The `darwin-alert` job in `ci.yml` runs only on `push` to main (`needs: darwin`, so it sees the aggregate result of the darwin shard jobs):
  - `failure` (a shard timeout counts): comment on the open `darwin-ci` issue, or create one titled `darwin CI failing on main` (run URL, commit, failed darwin jobs). The label is created on demand by the job.
  - `success`: close the open `darwin-ci` issue with a comment linking the green run.
  - `skipped` / `cancelled`: no change.
- Only this job holds `issues: write`; it uses `GITHUB_TOKEN`, no extra secret.
- The job is serialised (`concurrency: darwin-ci-alert`) so two failures cannot open duplicate issues. Known gaps: GitHub keeps one pending run per group, so a middle run's alert can be dropped, and an older run finishing after a newer green one can comment on or reopen the alert. A failure only alerts, never blocks.
