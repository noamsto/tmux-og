# Darwin CI alert on main (#1512)

Darwin is no longer a required check, so a failing darwin build on main must
alert by other means.

## Mechanism

New job `darwin-alert` in `.github/workflows/ci.yml`:

- `needs: darwin` (the reusable-workflow call; its `result` aggregates all darwin shard jobs).
- `if: ${{ !cancelled() && github.event_name == 'push' && github.ref == 'refs/heads/main' }}`. Never on `pull_request`.
- `permissions: { contents: read, actions: read, issues: write }` on this job only; workflow default stays unchanged (`GITHUB_TOKEN` default).
- `concurrency: { group: darwin-ci-alert, cancel-in-progress: false }` so two main runs finishing together cannot both open an issue.
- Steps: one `gh`-based bash step, `GH_TOKEN: ${{ github.token }}`, `RESULT: ${{ needs.darwin.result }}`.
  - Find the open issue: `gh issue list --label darwin-ci --state open --json number --jq '.[0].number'`.
  - `RESULT=failure` (timeouts surface as failure): list failed jobs via `gh api repos/$REPO/actions/runs/$RUN_ID/jobs --paginate`, filtering `conclusion` in `failure|timed_out`. Open issue exists -> `gh issue comment`; else ensure label (`gh label create darwin-ci ... || true`) and `gh issue create` titled `darwin CI failing on main` with run URL, commit, failed job names.
  - `RESULT=success` and an open issue exists -> `gh issue close --comment` linking the green run.
  - `skipped` / `cancelled`: no-op (a docs-only or manually cancelled run proves nothing).
- Bodies via `--body-file` from a temp file.

## Docs

`docs/agents/ci.md` (new; add row to CLAUDE.md table): darwin advisory on PRs, alerted on main, label, dry-run notes.

## Dry run

`actionlint`; extract the script step and run it locally with `gh` stubbed on PATH for each of the open / comment / close / no-op paths.

## Acceptance

AC1 `nix build .#lint --accept-flake-config`; AC2 actionlint; AC3 `nix flake check --no-build`; AC4 PR body walkthrough.
