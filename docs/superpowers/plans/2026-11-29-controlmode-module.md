# Extract `controlmode` into a stdlib-only module (#1294)

## Decisions

- **Layout.** New module `controlmode/` at the repo root, `github.com/noamsto/tmux-og/controlmode`, moved with `git mv` from the old `picker/remotebridge/…/controlmode` dir (parse, encode, layout, rebalance, their tests, `parse_bench_test.go`, reader tests). Package name unchanged.
- **Build wiring: `replace` + `proxyVendor`.** `picker/go.mod` gains `require github.com/noamsto/tmux-og/controlmode v0.0.0` and `replace … => ../controlmode`. `picker/default.nix` builds from a source tree holding both `picker/` and `controlmode/` (`modRoot = "picker"`). `proxyVendor = true` so `go mod download` fetches only external modules and the replaced sibling is read from the source tree: `vendorHash` then does not change on every `controlmode` edit (a vendored copy would). The picker `vendorHash` changes once (vendor mode → proxy mode); recompute it. `generator/` does not import controlmode (verified by grep) and is untouched.
- **New flake checks.** `controlmode-go-tests` (own `buildGoModule`, `vendorHash = null`, no external deps, `-race`) and `controlmode-go-lint` via `goLintGate`. `pickerChecked` keeps testing picker only.
- **Stdlib-only enforcement.** A test in `controlmode/` (`stdlib_test.go`) runs `go list -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}' .` (non-test) and fails on any package other than the module's own. Chosen over `depguard`: the repo's single root `.golangci.yml` is shared by both modules and `goLintGate` copies it, so a per-module rule would need a second config.
- **Event model.** Keep `Line`/`Kind` as the public API (richer: guard flags, `Reader` block framing, in-block lifting, caps; houston's `ControlEvent` has none of that). The package doc comment carries the 14-row houston→`Line` mapping table, including the behavioural differences (houston validates `%pause`/`%continue` pane ids at parse time; here the consumer's `ctlSafe` does; `%sessions-changed`, `%pane-mode-changed` have no `Kind` and arrive as `Other`; `%extended-output` folds into `Output`; houston's `EventData` is `Other` at top level / body inside a `Reader` block). Behaviour is not changed to match houston.
- **Corpus.** `controlmode/testdata/streams/*.stream` (raw bytes fed to `NewReader`) each with `*.golden.json` (expected `Line` sequence: kind name, pane, args, data, flags). `corpus_test.go` is a table test over the directory, with a `-update` flag to regenerate goldens and a review rule that goldens are hand-checked. Sources: tmux-og's reader/parse test inputs (reader_test, reader_bounds_test, parse_test) as streams, plus houston's `tmux/control_test.go` cases (one-line streams) and the `%begin`/`%output` sequences in `control_integration_test.go`. houston has no recorded-stream testdata under `tmux/`; only data and expectations are copied, no houston code. `testdata/README.md` documents recording (`tmux -C attach`, capture stdout with `script`/`tee`, scrub, name, `go test -run Corpus -update`).
- **Tag plan.** `controlmode/vN` submodule tag, first `controlmode/v0.1.0` after merge, pushed by the owner (not by this worker). picker keeps `v0.0.0` + `replace` until the tag exists.

## Steps

1. `git mv` the package to `controlmode/`, add `go.mod` (`go 1.26.x` matching picker), fix package-internal paths. Update all importers (the old-path grep): import path only. Gate: `cd controlmode && go test ./...`, `cd picker && go build ./... && go vet ./...`.
2. Nix wiring: `picker/go.mod` require+replace, `picker/default.nix` (combined src, `modRoot`, `proxyVendor`, new `vendorHash`), `flake.nix` new `controlmode-go-tests` / `controlmode-go-lint` checks, comment fix at flake.nix:107. Gate: `nix build .#go-tools`, `nix build .#checks.<sys>.{picker-go-tests,picker-go-lint,controlmode-go-tests,controlmode-go-lint}`.
3. `stdlib_test.go`. Gate: passes; add a temporary non-stdlib import to see it fail, then remove.
4. Corpus + `corpus_test.go` + `testdata/README.md`; package doc comment with mapping table (`doc.go`).
5. Docs: `docs/agents/bridge-daemon.md` / `scripts.md` path mentions of the package, CLAUDE.md-adjacent docs table if a row names the path.
6. Full gate: `nix build .#lint --accept-flake-config`, `nix flake check --no-build`, CI build-step packages (`default`, `go-tools`, `tmux-remux`), `go test -bench . -run '^$' ./...`, `go list -deps` check, the old-path grep empty (plan files under `docs/superpowers/plans/` that quote the old path are historical: rewrite their path or exempt; the acceptance grep must return nothing, so rewrite).

## Risks

- `proxyVendor` + local `replace` inside the nix sandbox: verify early in step 2; fallback is plain vendoring with `controlmode` edits requiring a `vendorHash` bump.
- `-race` and timing tests in the Reader tests moving into a smaller derivation: should be faster, not slower.
- A behaviour change in daemon tests from the move: none expected (path-only).
