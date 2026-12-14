package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/noamsto/tmux-og/picker/project"
)

// refreshTimeout only guards against a hung probe; each probe carries its own deadline.
const refreshTimeout = 45 * time.Second

func refresh(args []string, _ options, stdout, stderr io.Writer) int {
	var opt project.RefreshOptions
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--help" || a == "-h":
			_, _ = fmt.Fprint(stdout, project.Usage)
			return 0
		case a == "--tick":
			opt.Tick = true
		case a == "--host" && i+1 < len(args):
			i++
			opt.Host = args[i]
		case strings.HasPrefix(a, "--host="):
			opt.Host = strings.TrimPrefix(a, "--host=")
		default:
			_, _ = fmt.Fprint(stderr, project.Usage)
			return 2
		}
	}
	cfg, err := project.LoadConfig()
	if err != nil {
		if opt.Tick {
			return 0
		}
		_, _ = fmt.Fprintf(stderr, "og project: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), refreshTimeout)
	defer cancel()
	code := project.Refresh(ctx, stdout, stderr, cfg, project.ExecRunner{}, opt)
	if opt.Tick && len(cfg.Projects) > 0 {
		// A tick never prints; a failed stamp is retried by the next one.
		_ = project.StampBars(ctx, project.ExecRunner{}, cfg)
	}
	return code
}
