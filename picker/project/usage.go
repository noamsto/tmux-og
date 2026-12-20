package project

// Usage is og-project-bin's usage text; og prints it for `og project --help` because og intercepts a sole --help.
const Usage = `Usage: og project <subcommand>

Subcommands:
  status [<project>]   Per host: reachable, checkout path, worktree count and
                       default-branch drift, for every project or one.
  refresh [--host H] [--tick]
                       Re-probe hosts and rewrite the snapshot cache; --host
                       limits it to one host, --tick is the quiet periodic form.
  open [--project <p>] [--host <h>] <branch>
                       Open <branch> of a project as a window, routed to the
                       host that has it (or --host), mirrored into the hub.
  new [--project <p>] [--host <h>] [--force] [--offline] <branch>
                       Create <branch>'s worktree on a host from the fresh
                       origin/<default> and open it; refuses a branch already
                       checked out elsewhere unless --force. --offline skips
                       the fetch and branches from the host's last-fetched
                       origin/<default>, printing its short sha first.
  attach <project> <host>
                       Pick up the project's existing leaf session on <host>
                       as a mirror, without creating a window or session.
  detach <project> <host>
                       Stop mirroring <host>'s leaf for the project; it also
                       stops mirrors of that host placed into the hub by hand.
  view [toggle|only|all|cycle|sync|bar|<index>]
                       Hide or show a host's mirrored windows in the project hub;
                       sync moves any stragglers to match the shown hosts;
                       bar re-stamps every hub's host bar.

<project> is a project key (github.com/<owner>/<repo>), a name declared in
programs.tmux-og.projects, or any origin URL of the project.
`
