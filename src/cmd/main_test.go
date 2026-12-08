package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func emptyEnv(string) string { return "" }
func TestInvalidBranchDoesNotCreateRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "must-not-be-created")
	var output bytes.Buffer
	code := run(context.Background(), []string{"--repo-url=https://example.invalid/repo", "--local-path=" + root, "--repo-branch=bad..branch"}, emptyEnv, &output)
	if code != 2 {
		t.Fatalf("invalid branch exit=%d, want 2: %s", code, output.String())
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("invalid configuration touched root: %v", err)
	}
}
func TestExitCodes(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{"--help"}, 0}, {nil, 2}, {[]string{"--unknown"}, 2},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var output bytes.Buffer
		code := run(ctx, tc.args, emptyEnv, &output)
		if code != tc.want {
			t.Fatalf("args %v code=%d, want %d: %s", tc.args, code, tc.want, output.String())
		}
	}
}
