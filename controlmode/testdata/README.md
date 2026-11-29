# controlmode testdata

`streams/<name>.stream` is raw control-mode bytes fed to `NewReader`.
`streams/<name>.golden.json` is the expected sequence of `Line`s from calling
`rd.Next()` until it returns false. Each entry is
`{kind, pane, args, data, flags, err}`; `kind` is the `Kind` constant name.

An optional empty `streams/<name>.lift` file runs that stream with
`SetLiftInBlock(true)`; without it the Reader keeps in-block notifications as
reply body (the default).

`TestCorpus` replays every stream and compares against its golden.

## Recording a new stream

Record against a scratch server on its own socket and its own `TMUX_TMPDIR`,
never the live server:

```fish
set d (mktemp -d)
TMUX_TMPDIR=$d tmux -L rec new-session -d -s rec
TMUX_TMPDIR=$d tmux -L rec -C attach -t rec | tee $d/out.stream
# in another shell, drive it: TMUX_TMPDIR=$d tmux -L rec split-window -t rec
TMUX_TMPDIR=$d tmux -L rec kill-server
```

(`script -qc 'tmux -C ...' out.stream` also works if tmux needs a tty.)

1. Scrub hostnames, usernames, paths, tokens and any pane content that is not
   protocol. Keep the `%begin`/`%end` framing intact.
2. Strip a leading `\033P1000p` introducer unless the stream exists to cover it.
3. Save as `streams/<name>.stream`.
4. `go test ./... -run Corpus -update` writes the golden.
5. Review the golden by hand against the tmux control-mode protocol. `-update`
   records what the parser does, not what it should do; a wrong golden is a
   locked-in bug.

## Provenance

- `reader-*` and `parse-*` come from the cases in `reader_test.go`,
  `reader_bounds_test.go` and `parse_test.go` (the multi-megabyte generated
  bodies are not included; the bounds tests cover those).
- `houston-*` mirror the line-per-case table in `tmux/control_test.go` of
  `noamsto/houston`, one single-line stream per case. Only the protocol lines
  were copied, as data; no houston code. Their goldens record this package's
  semantics, which differ from houston's (see the table in `doc.go`):
  houston-begin and friends are a block opener or stray guard here, and pane ids
  are not validated. `houston-extended-output` has no houston table row; it was
  added for the `%extended-output` fold.
