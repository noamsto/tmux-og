package project

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// hangRunner blocks until the context ends, then fails the way a killed ssh does.
type hangRunner struct{}

func (hangRunner) Run(ctx context.Context, argv []string) (string, string, error) {
	return hangRunner{}.RunScript(ctx, argv, "")
}

func (hangRunner) RunScript(ctx context.Context, _ []string, _ string) (string, string, error) {
	<-ctx.Done()
	return "", "", errors.New("signal: killed")
}

func TestScriptTimeoutNamesNoAnswer(t *testing.T) {
	newCtx := func() context.Context {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}
	o := &opener{r: hangRunner{}}
	for name, run := range map[string]func() error{
		"remote": func() error { _, err := o.remote(newCtx(), "lab", "true"); return err },
		"approvals": func() error {
			_, err := runApprovalScript(newCtx(), hangRunner{}, "lab", "true")
			return err
		},
		"new": func() error { _, err := o.runNewScript(newCtx(), "lab", []string{"ssh", "lab"}, "true"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			err := run()
			if err == nil || !strings.Contains(err.Error(), "no answer within") || strings.Contains(err.Error(), "signal: killed") {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestScriptErrorKeepsCauseWithoutTimeout(t *testing.T) {
	err := scriptErr(context.Background(), "ssh lab", remoteScriptTimeout, "boom\n", errors.New("exit status 1"))
	if got, want := err.Error(), "ssh lab: exit status 1: boom"; got != want {
		t.Errorf("err = %q, want %q", got, want)
	}
	if err := scriptErr(context.Background(), "ssh lab", remoteScriptTimeout, "", errors.New("x")); strings.Contains(err.Error(), "no answer") {
		t.Errorf("err = %v", err)
	}
}

func TestScriptErrorKeepsCauseOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := scriptErr(ctx, "ssh lab", remoteScriptTimeout, "", errors.New("signal: killed"))
	if strings.Contains(err.Error(), "no answer within") || !strings.Contains(err.Error(), "signal: killed") {
		t.Errorf("err = %v", err)
	}
}
