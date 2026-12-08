// Package config owns the CLI/environment boundary.
package config

import (
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"git-sync/internal/mirror"
	"github.com/go-git/go-git/v5/plumbing"
)

type Config struct {
	Repository   mirror.Config
	Interval     time.Duration
	Timeout      time.Duration
	HTTPAddr     string
	HTTPUsername string
	HTTPPassword string
	HTTPToken    string
}

// Parse applies CLI > environment > defaults, including duration overrides.
func Parse(args []string, env func(string) string, out io.Writer) (Config, error) {
	var c Config
	get := func(key, def string) string {
		if v := env(key); v != "" {
			return v
		}
		return def
	}
	fs := flag.NewFlagSet("git-sync", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.StringVar(&c.Repository.URL, "repo-url", "", "Repository URL or absolute local repository path")
	fs.StringVar(&c.Repository.Branch, "repo-branch", get("GITSYNC_REPOSITORY_BRANCH", "main"), "Branch to synchronize")
	fs.StringVar(&c.Repository.Root, "local-path", get("GITSYNC_LOCAL_PATH", ""), "Owned mirror root; consumers read the data subdirectory")
	fs.StringVar(&c.Repository.Username, "repo-user", get("GITSYNC_REPOSITORY_USER", ""), "HTTPS Basic or SSH username")
	// Secret defaults are deliberately blank in help; env is applied after parsing.
	fs.StringVar(&c.Repository.Token, "repo-token", "", "Repository credential (prefer GITSYNC_REPOSITORY_TOKEN)")
	fs.StringVar(&c.Repository.AuthMode, "repo-auth-mode", get("GITSYNC_REPOSITORY_AUTH_MODE", "basic"), "basic or bearer")
	fs.StringVar(&c.Repository.SSHKeyFile, "repo-ssh-key-file", get("GITSYNC_REPOSITORY_SSH_KEY_FILE", ""), "Mounted SSH private key")
	fs.StringVar(&c.Repository.SSHKnownHostsFile, "repo-ssh-known-hosts-file", get("GITSYNC_REPOSITORY_SSH_KNOWN_HOSTS_FILE", ""), "Pinned SSH server keys in known_hosts format")
	fs.StringVar(&c.Repository.SSHKeyPassphrase, "repo-ssh-key-passphrase", "", "SSH key passphrase (prefer a mounted secret)")

	interval := fs.String("sync-interval", get("GITSYNC_INTERVAL", "30s"), "Normal sync interval and minimum retry delay")
	timeout := fs.String("sync-timeout", get("GITSYNC_TIMEOUT", "2m"), "Cancellation deadline per fetch or local reconciliation")
	fs.StringVar(&c.HTTPAddr, "http-server-addr", get("GITSYNC_HTTP_SERVER_ADDR", ""), "HTTP bind address; empty disables HTTP")
	fs.StringVar(&c.HTTPUsername, "http-auth-username", get("GITSYNC_HTTP_AUTH_USERNAME", ""), "HTTP Basic username")
	fs.StringVar(&c.HTTPPassword, "http-auth-password", "", "HTTP Basic password (prefer environment)")
	fs.StringVar(&c.HTTPToken, "http-auth-token", "", "HTTP Bearer token (prefer environment)")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() != 0 {
		return c, fmt.Errorf("unexpected positional arguments")
	}
	explicit := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	if !explicit["repo-url"] {
		c.Repository.URL = env("GITSYNC_REPOSITORY_URL")
	}
	for _, secret := range []struct {
		flag, key string
		value     *string
	}{
		{"repo-token", "GITSYNC_REPOSITORY_TOKEN", &c.Repository.Token},
		{"repo-ssh-key-passphrase", "GITSYNC_REPOSITORY_SSH_KEY_PASSPHRASE", &c.Repository.SSHKeyPassphrase},
		{"http-auth-password", "GITSYNC_HTTP_AUTH_PASSWORD", &c.HTTPPassword},
		{"http-auth-token", "GITSYNC_HTTP_AUTH_TOKEN", &c.HTTPToken},
	} {
		if !explicit[secret.flag] {
			value, err := readSecret(secret.key, env)
			if err != nil {
				return c, err
			}
			*secret.value = value
		}
	}
	var err error
	c.Interval, err = time.ParseDuration(*interval)
	if err != nil || c.Interval <= 0 {
		return c, fmt.Errorf("sync-interval must be a positive duration")
	}
	c.Timeout, err = time.ParseDuration(*timeout)
	if err != nil || c.Timeout <= 0 {
		return c, fmt.Errorf("sync-timeout must be a positive duration")
	}
	if c.Repository.URL == "" || c.Repository.Root == "" || c.Repository.Branch == "" {
		return c, fmt.Errorf("repo-url, repo-branch and local-path are required")
	}
	if err := plumbing.NewBranchReferenceName(c.Repository.Branch).Validate(); err != nil {
		return c, fmt.Errorf("invalid repo-branch: %w", err)
	}
	if err := mirror.ValidateRepositoryConfig(c.Repository); err != nil {
		return c, err
	}
	if c.HTTPAddr != "" {
		_, port, err := net.SplitHostPort(c.HTTPAddr)
		if err != nil {
			return c, fmt.Errorf("http-server-addr must be host:port")
		}
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return c, fmt.Errorf("invalid HTTP port")
		}
	}
	if (c.HTTPUsername == "") != (c.HTTPPassword == "") {
		return c, fmt.Errorf("both HTTP Basic username and password are required")
	}
	if c.HTTPUsername != "" && c.HTTPToken != "" {
		return c, fmt.Errorf("choose HTTP Basic or Bearer authentication")
	}
	if c.HTTPAddr != "" && c.HTTPToken == "" && c.HTTPUsername == "" {
		return c, fmt.Errorf("HTTP listener requires HTTP Basic or Bearer authentication")
	}
	return c, nil
}

// Secret files support mounted runtime secrets without putting values in argv or
// environment. Read once on startup; rotation requires a restart.
func readSecret(key string, env func(string) string) (string, error) {
	value, path := env(key), env(key+"_FILE")
	if path == "" {
		return value, nil
	}
	if value != "" {
		return "", fmt.Errorf("set only one of %s and %s_FILE", key, key)
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s_FILE must identify a readable regular file", key)
	}
	// #nosec G304 -- Operator-configured secret mount, validated regular above; read is bounded below.
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("cannot read %s_FILE", key)
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s_FILE must be a regular file", key)
	}
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return "", fmt.Errorf("cannot read %s_FILE or secret exceeds 64 KiB", key)
	}
	value = strings.TrimRight(string(data), "\r\n")
	if value == "" || strings.ContainsAny(value, "\r\n\x00") {
		return "", fmt.Errorf("%s_FILE must contain one nonempty line", key)
	}
	return value, nil
}
