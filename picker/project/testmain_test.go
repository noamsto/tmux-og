package project

import (
	"fmt"
	"os"
	"testing"
)

// TestMain points XDG_CACHE_HOME at a regular file, so the snapshot cache can
// never be created: no test reads or writes the real ~/.cache. Cache tests opt
// in with useCache.
func TestMain(m *testing.M) {
	f, err := os.CreateTemp("", "project-nocache")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = f.Close()
	_ = os.Setenv("XDG_CACHE_HOME", f.Name())
	code := m.Run()
	_ = os.Remove(f.Name())
	os.Exit(code)
}
