package config

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	base := []string{"--repo-url=https://example.invalid/repo.git", "--local-path=/tmp/mirror"}
	for _, tc := range []struct {
		name      string
		args      []string
		env       map[string]string
		wantError bool
	}{
		{name: "valid"},
		{name: "SSH mounted credentials", args: []string{"--repo-url=git@example.invalid:team/repo.git", "--repo-ssh-key-file=/run/secrets/key", "--repo-ssh-known-hosts-file=/run/secrets/known_hosts"}},
		{name: "SSH URL mounted credentials", args: []string{"--repo-url=ssh://git@example.invalid:2222/team/repo.git", "--repo-ssh-key-file=/run/secrets/key", "--repo-ssh-known-hosts-file=/run/secrets/known_hosts"}},

		{name: "nested branch", args: []string{"--repo-branch=release/config"}},
		{name: "invalid branch", args: []string{"--repo-branch=bad..branch"}, wantError: true},
		{name: "invalid env branch", env: map[string]string{"GITSYNC_REPOSITORY_BRANCH": "bad..branch"}, wantError: true},
		{name: "CLI overrides invalid env branch", args: []string{"--repo-branch=main"}, env: map[string]string{"GITSYNC_REPOSITORY_BRANCH": "bad..branch"}},
		{name: "IPv6", args: []string{"--http-server-addr=[::1]:8080", "--http-auth-token=secret"}},
		{name: "HTTP listener without auth", args: []string{"--http-server-addr=127.0.0.1:8080"}, wantError: true},
		{name: "HTTP repository with credentials", args: []string{"--repo-url=http://example.invalid/repo", "--repo-token=secret"}, wantError: true},
		{name: "bad env duration", env: map[string]string{"GITSYNC_INTERVAL": "oops"}, wantError: true},
		{name: "CLI overrides bad env duration", args: []string{"--sync-interval=5s"}, env: map[string]string{"GITSYNC_INTERVAL": "oops"}},
		{name: "zero timeout", args: []string{"--sync-timeout=0s"}, wantError: true},
		{name: "partial Basic", args: []string{"--http-auth-username=user"}, wantError: true},
		{name: "conflicting auth", args: []string{"--http-auth-username=user", "--http-auth-password=pass", "--http-auth-token=secret"}, wantError: true},
		{name: "SSH requires key and known hosts", args: []string{"--repo-url=ssh://example.invalid/repo"}, wantError: true},
		{name: "URL secrets", args: []string{"--repo-url=https://user:secret@example.invalid/repo"}, wantError: true},
		{name: "positional arg", args: []string{"extra"}, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			cfg, err := Parse(append(append([]string{}, base...), tc.args...), func(k string) string { return tc.env[k] }, &out)
			if (err != nil) != tc.wantError {
				t.Fatalf("error=%v, wantError=%v", err, tc.wantError)
			}
			if err == nil && cfg.Interval <= 0 {
				t.Fatal("invalid interval")
			}
		})
	}
}

func TestSecretFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("mounted-secret\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	base := []string{"--repo-url=https://example.invalid/repo.git", "--local-path=/tmp/mirror"}
	for _, key := range []string{"GITSYNC_REPOSITORY_TOKEN", "GITSYNC_HTTP_AUTH_TOKEN", "GITSYNC_HTTP_AUTH_PASSWORD"} {
		t.Run(key, func(t *testing.T) {
			env := map[string]string{key + "_FILE": path}
			value, err := readSecret(key, func(k string) string { return env[k] })
			if err != nil || value != "mounted-secret" {
				t.Fatalf("mounted secret not loaded: %v", err)
			}
			env[key] = "ambiguous-secret"
			if _, err := readSecret(key, func(k string) string { return env[k] }); err == nil {
				t.Fatal("ambiguous secret configuration accepted")
			}
		})
	}
	for _, tc := range []struct{ name, content string }{
		{"empty", ""}, {"multiline", "one\ntwo"}, {"oversize", strings.Repeat("x", 65537)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := Parse(base, func(k string) string {
				if k == "GITSYNC_REPOSITORY_TOKEN_FILE" {
					return path
				}
				return ""
			}, &bytes.Buffer{})
			if err == nil {
				t.Fatal("invalid secret file accepted")
			}
		})
	}
	env := map[string]string{"GITSYNC_REPOSITORY_TOKEN_FILE": "missing-secret-file", "GITSYNC_REPOSITORY_TOKEN": "ignored"}
	cfg, err := Parse(append(base, "--repo-token=override"), func(k string) string { return env[k] }, &bytes.Buffer{})
	if err != nil || cfg.Repository.Token != "override" {
		t.Fatalf("CLI did not override file: %v", err)
	}
	_, err = Parse(base, func(k string) string {
		if k == "GITSYNC_REPOSITORY_TOKEN_FILE" {
			return "missing-secret-file"
		}
		return ""
	}, &bytes.Buffer{})
	if err == nil || strings.Contains(err.Error(), "missing-secret-file") {
		t.Fatal("file failure missing or leaks path")
	}
}
func TestSecretsAndPrecedence(t *testing.T) {
	values := map[string]string{"GITSYNC_REPOSITORY_TOKEN": "do-not-print", "GITSYNC_REPOSITORY_URL": "https://user:hidden@example.invalid/repo", "GITSYNC_HTTP_AUTH_PASSWORD": "hidden", "GITSYNC_INTERVAL": "2s"}
	var out bytes.Buffer
	_, err := Parse([]string{"--help"}, func(k string) string { return values[k] }, &out)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "do-not-print") || strings.Contains(out.String(), "hidden") {
		t.Fatal("help leaks secret")
	}
	cfg, err := Parse([]string{"--repo-url=https://example.invalid/r", "--local-path=/tmp/root", "--repo-token=override", "--http-auth-password=", "--sync-interval=3s"}, func(k string) string { return values[k] }, &out)
	if err != nil || cfg.Repository.Token != "override" || cfg.HTTPPassword != "" || cfg.Interval != 3*time.Second {
		t.Fatalf("config=%+v err=%v", cfg, err)
	}
}
