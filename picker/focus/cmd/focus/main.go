// Command og-focus-bin is the engine behind `og focus` and the worktrunk hook's placement step.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/noamsto/tmux-og/picker/focus"
	"github.com/noamsto/tmux-og/picker/project"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, focus.ExecDeps())
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, d focus.Deps) int {
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
		_, _ = fmt.Fprint(stdout, focus.Usage)
		return 0
	}
	if len(args) > 1 && args[0] == "place" && strings.HasPrefix(args[1], "--") {
		return place(ctx, args[1:], stdout, stderr, d)
	}
	if len(args) < 1 || len(args) > 2 {
		_, _ = fmt.Fprint(stderr, focus.Usage)
		return 2
	}
	ref := ""
	if len(args) == 2 {
		ref = args[1]
	}
	hc, haveSnap := project.ReadCache(project.LocalHost)
	checkout, err := focus.ResolveRepo(args[0], hc.Snapshots, haveSnap, gitDot)
	if err == nil {
		err = focus.Focus(ctx, d, checkout, ref)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func place(ctx context.Context, args []string, stdout, stderr io.Writer, d focus.Deps) int {
	fs := flag.NewFlagSet("place", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", "", "main checkout")
	worktree := fs.String("worktree", "", "new worktree")
	pane := fs.String("pane", "", "pane id the hook runs in")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *repo == "" || *worktree == "" || *pane == "" {
		_, _ = fmt.Fprint(stderr, focus.Usage)
		return 2
	}
	res, err := focus.Place(ctx, d, *repo, *worktree, *pane)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, res)
	return 0
}

func gitDot(p string) (exists, isDir bool) {
	fi, err := os.Stat(p + "/.git")
	if err != nil {
		return false, false
	}
	return true, fi.IsDir()
}
