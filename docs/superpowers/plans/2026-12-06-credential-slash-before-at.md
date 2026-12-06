# Plan: refuse an unencoded `/` before `@` in a declared https remote (#1263)

## Violated invariant

`credentialBearing` (Go, `picker/project/registry.go`) and its Nix twin
(`modules/project-credentials.nix`) must refuse every declared remote whose text
before an `@` could be a credential. `https://TOKEN/x@h/o/r` (a token containing
an unencoded `/`) is accepted today by the "`@` in a URL path after a non-empty
authority" exception (`authority, _, inPath := strings.Cut(rest, "/")` →
`authority == "" || strings.Contains(rest, ":")` = false).

## Rule (decided)

The path-`@` exception exists only for a ref suffix on a repo path:
`https://github.com/o/r@v1`. Tighten it to an allowlist of that shape. In the
in-path branch (`rest` = text between `://` and the first `@` contains `/`),
accept only when ALL hold; otherwise refuse:

1. authority (text of `rest` before its first `/`) is non-empty — unchanged;
2. `rest` holds no `:` — unchanged;
3. NEW: the path in `rest` after the authority has at least two segments, each
   non-empty (`o/r`) — i.e. matches `^[^/]+/[^/]+(/[^/]+)*$` on `rest` minus
   authority with ≥1 `/`; concretely: split path on `/`, length ≥ 2, no empty
   element;
4. NEW: the text after the `@` (`after`, everything after the first `@`) is a
   bare ref: matches `^[A-Za-z0-9._-]+$` (the existing `plainUserinfo`
   regex/function). This refuses anything after the `@` containing `/`, `:` or
   another `@`.

Why this separates the shapes: a real credential URL always continues with a
host *and a repo path* after the `@` (`@h/o/r`), so rule 4 refuses every
working credential remote whatever the token contains. Rule 3 additionally
refuses a single-segment token prefix (`https://TOKEN/x@h`) — fail closed on
the ambiguous host-only shape. Residual accepted shape: `https://A/b/c@ref`
where `ref` is bare — indistinguishable from a legit ref suffix and not a
functional credential remote (no repo path after the host); documented in the
PR as the remaining accepted case.

All currently-accepted pinned cases still pass: `https://github.com/o/r@v1`
(path `o/r`, after `v1`). Cases with no `@` in the path branch are untouched.
Previously refused cases stay refused because the new rules only add refusal
conditions inside the accept branch.

Error path: `declaredKey` unchanged — it never echoes the raw value.

## File list

- `picker/project/testdata/credential-cases.json` — add refused cases (and one
  accepted sibling to pin the allowlist).
- `picker/project/registry.go` — tighten `credentialBearing` in-path branch;
  update its doc comment.
- `modules/project-credentials.nix` — mirror the same two new conditions;
  update its comment.
- `docs/agents/projects.md` — the "One rule, in Go and Nix" sentence about the
  path-`@` exception (line ~27) states the new allowlist.

## Steps

- [ ] **Step 1: add red cases to `credential-cases.json`.** Append refused
  entries:
  - `https://TOKEN/x@h/o/r` (task's case)
  - `http://TOKEN/x@h/o/r`
  - `https://ab+c/d=@github.com/o/r` (base64-style chars)
  - `https://TOK/a/b@h/o/r` (two slashes in token)
  - `https://TOKEN/x@h` (host-only, single path segment)
  - `https://TOKEN/x@h:o/r` (scp-ish tail)
  - `https://github.com/o/r@v1@x` (second `@`)
  - `https://github.com/r@v1` (single-segment repo path — fail closed)
  and accepted entries:
  - `https://github.com/o/r@v1.2.3`
  - `https://gitlab.example/g/sub/r@main`
  Prove red: `cd picker && go test -race ./project/ -run TestCredentialBearingCases`
  → FAIL naming the new refused cases (want true, got false).
  Nix red: `nix build .#checks.x86_64-linux.project-credential-assertions` →
  fails with "cases … disagree". (Record both outputs for the PR `## Testing`.)
- [ ] **Step 2: tighten Go `credentialBearing`.** In the in-path branch replace
  `return authority == "" || strings.Contains(rest, ":")` with:
  ```go
  if authority, path, inPath := strings.Cut(rest, "/"); inPath {
      return authority == "" || strings.Contains(rest, ":") ||
          !repoPath(path) || !plainUserinfo.MatchString(after)
  }
  ```
  where `repoPath(p)` reports `len(segs) >= 2 && no seg == ""` for
  `strings.Split(p, "/")` (small unexported helper or inline `slices.Contains`).
  Update the doc comment: "An `@` in a URL path is accepted only as a bare ref
  suffix on an owner/repo path after a non-empty authority
  (`https://host/o/r@v1`)."
  Prove green: `cd picker && go test -race ./project/...` → ok.
- [ ] **Step 3: mirror in Nix.** In `modules/project-credentials.nix`:
  ```nix
  path = lib.concatStringsSep "/" (builtins.tail (lib.splitString "/" rest));
  pathSegs = lib.splitString "/" path;
  repoPath = builtins.length pathSegs >= 2 && !(builtins.elem "" pathSegs);
  after = lib.concatStringsSep "@" (builtins.tail parts);
  ...
  else if lib.hasInfix "/" rest
  then authority == "" || lib.hasInfix ":" rest || !repoPath || !(plainUserinfo after)
  ```
  Update the comment. Prove green:
  `nix build .#checks.x86_64-linux.project-credential-assertions` → builds.
- [ ] **Step 4: docs.** Edit `docs/agents/projects.md` line ~27: replace "The one
  exception is an `@` in a URL path after a non-empty authority
  (`https://host/o/r@v1`), accepted only when no colon precedes it." with the
  new allowlist (owner/repo path, no colon before the `@`, bare
  `[A-Za-z0-9._-]+` ref after it; a token with an unencoded `/`,
  `https://TOKEN/x@h/o/r`, is refused).
- [ ] **Step 5: full gate.** `nix build .#default`, `nix flake check`,
  `nix build .#lint` → all pass.

## Acceptance mapping

- New refused cases fail on origin/main, pass on branch (Go + Nix) → Step 1 red
  outputs vs Step 2/3 green outputs.
- Existing cases keep results → same `TestCredentialBearingCases` /
  `project-credential-assertions` runs (table unchanged except appends).
- `cd picker && go test -race ./project/...` → Step 2.
- `nix build .#default` / `nix flake check` / `nix build .#lint` → Step 5.

## Amendment after code review

Review found `https://ab/cd/ef@github.com` (a token with two or more `/`, no
repo path after the host) still fit the allowlist, the host landing in the ref
slot. Two more refusal conditions in the path-`@` branch of both twins close it:
the authority must contain a `.` (a host has one, a base64 token does not), and
the ref must not look like a hostname (`\.[A-Za-z][A-Za-z0-9-]*$`). Rows 53–58
pin it.
