//go:build !linux && !darwin && !freebsd

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRunRejectsUnsupportedPlatform(t *testing.T) {
	var output bytes.Buffer
	code := run(context.Background(), []string{"--repo-url=https://example.invalid/repo", "--local-path=" + t.TempDir()}, emptyEnv, &output)
	if code != 1 || !strings.Contains(output.String(), "locking unsupported") {
		t.Fatalf("unsupported platform exit=%d: %s", code, output.String())
	}
}
