package project

import (
	"context"
	"slices"
	"testing"
)

func TestRunScriptFeedsStdin(t *testing.T) {
	stdout, _, err := ExecRunner{}.RunScript(context.Background(), []string{"sh", "-s"}, "echo hi\n")
	if err != nil {
		t.Fatalf("RunScript: %v", err)
	}
	if stdout != "hi\n" {
		t.Errorf("stdout = %q, want %q", stdout, "hi\n")
	}
}

func TestRemoteScriptArgv(t *testing.T) {
	got := remoteScriptArgv("lab")
	want := []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=2", "-T", "lab", "--", "sh -s"}
	if !slices.Equal(got, want) {
		t.Errorf("remoteScriptArgv = %q, want %q", got, want)
	}
}
