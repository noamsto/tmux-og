# True when a declared project remote may embed a secret. The Nix twin of
# credentialBearing in picker/project/registry.go; the two are pinned by
# picker/project/testdata/credential-cases.json.
{lib}: value: let
  plainUserinfo = u: builtins.match "[A-Za-z0-9._-]+" u != null;

  # Mirrors credentialBearing: an `@` is allowed only after a bare username or an
  # ssh/git scheme and bare username, and a `@` in a URL path is accepted only as a bare
  # ref suffix on an owner/repo path after a dotted authority, and the ref must not look
  # like a hostname.
  parts = lib.splitString "@" value;
  hasAt = builtins.length parts > 1;
  before = builtins.head parts;
  urlParts = lib.splitString "://" before;
  hasScheme = builtins.length urlParts > 1;
  scheme = lib.toLower (builtins.head urlParts);
  rest = lib.concatStringsSep "://" (builtins.tail urlParts);
  authority = builtins.head (lib.splitString "/" rest);
  pathSegs = lib.splitString "/" (lib.concatStringsSep "/" (builtins.tail (lib.splitString "/" rest)));
  after = lib.concatStringsSep "@" (builtins.tail parts);
  schemeMayCarryUser = builtins.elem scheme ["ssh" "git" "git+ssh" "ssh+git"];
  refused =
    if !hasAt
    then false
    else if plainUserinfo before
    then builtins.length parts > 2
    else if !hasScheme
    then true
    else if lib.hasInfix "/" rest
    then
      !(lib.hasInfix "." authority)
      || lib.hasInfix ":" rest
      || builtins.length pathSegs < 2
      || builtins.elem "" pathSegs
      || !(plainUserinfo after)
      || builtins.match ".*\\.[A-Za-z][A-Za-z0-9-]*\\.?" after != null
    else !(schemeMayCarryUser && plainUserinfo rest) || builtins.length parts > 2;
in
  lib.hasInfix "?" value
  || lib.hasInfix "#" value
  || refused
