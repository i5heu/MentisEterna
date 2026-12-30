package main

import (
	"context"
	"strings"
	"testing"
)

func TestRunRestoreContextHonorsCancellation(t *testing.T) {
	env := covrsNewEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// A canceled CLI run must stop before downloading or creating temp files,
	// rather than iterating through every configured endpoint.
	if code := runRestoreContext(ctx, []string{"remote-key", "out.db"}, env.deps); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if len(env.store.gets) != 0 {
		t.Errorf("canceled restore performed downloads: %v", env.store.gets)
	}
	if !strings.Contains(env.stderr.String(), "Error: restore canceled:") {
		t.Errorf("missing cancellation error: %q", env.stderr.String())
	}
}
