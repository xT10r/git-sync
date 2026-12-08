package mirror

import (
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/transport"
	gitSSH "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"golang.org/x/crypto/ssh"
)

// ValidateRepositoryConfig is shared by CLI validation and the provider boundary.
// Endpoint parsing supports ssh:// and Git's user@host:path notation.
func ValidateRepositoryConfig(cfg Config) error {
	endpoint, err := transport.NewEndpoint(cfg.URL)
	if err != nil {
		return errors.New("invalid repository URL")
	}
	if cfg.AuthMode != "" && cfg.AuthMode != "basic" && cfg.AuthMode != "bearer" {
		return errors.New("repo-auth-mode must be basic or bearer")
	}
	switch endpoint.Protocol {
	case "http", "https":
		u, err := url.Parse(cfg.URL)
		if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("invalid HTTP repository URL")
		}
		if u.User != nil {
			return errors.New("credentials in repository URL are forbidden")
		}
		if endpoint.Protocol != "https" && (cfg.Token != "" || cfg.Username != "") {
			return errors.New("repository credentials require HTTPS")
		}
		if cfg.Username != "" && cfg.Token == "" {
			return errors.New("repo-user requires repo-token for HTTPS")
		}
	case "ssh":
		if endpoint.Host == "" || endpoint.Path == "" || endpoint.Password != "" {
			return errors.New("invalid SSH repository URL; inline passwords are forbidden")
		}
		if strings.Contains(cfg.URL, "://") {
			u, err := url.Parse(cfg.URL)
			if err != nil || u.RawQuery != "" || u.Fragment != "" {
				return errors.New("invalid SSH repository URL")
			}
			if u.User != nil {
				if _, has := u.User.Password(); has {
					return errors.New("SSH URL passwords are forbidden")
				}
			}
		}
		if cfg.Token != "" || cfg.AuthMode == "bearer" {
			return errors.New("SSH requires a private key, not an HTTP token")
		}
		if cfg.SSHKeyFile == "" || cfg.SSHKnownHostsFile == "" {
			return errors.New("SSH requires repo-ssh-key-file and repo-ssh-known-hosts-file")
		}
		if cfg.Username != "" && endpoint.User != "" && cfg.Username != endpoint.User {
			return errors.New("SSH username conflicts with repository URL")
		}
	case "file":
		if !filepath.IsAbs(cfg.URL) {
			u, err := url.Parse(cfg.URL)
			if err != nil || u.Scheme != "file" || u.Host != "" || !filepath.IsAbs(u.Path) || u.RawQuery != "" || u.Fragment != "" {
				return errors.New("local repository must be an absolute path or local file URL")
			}
		}
		if cfg.Token != "" || cfg.Username != "" {
			return errors.New("local repository does not use remote credentials")
		}
	default:
		return errors.New("unsupported repository transport; use HTTPS, SSH or an absolute local path")
	}
	if endpoint.Protocol != "ssh" && (cfg.SSHKeyFile != "" || cfg.SSHKnownHostsFile != "" || cfg.SSHKeyPassphrase != "") {
		return errors.New("SSH credentials require an SSH repository URL")
	}
	return nil
}

func sshAuthentication(cfg Config) (transport.AuthMethod, error) {
	endpoint, err := transport.NewEndpoint(cfg.URL)
	if err != nil {
		return nil, errors.New("invalid repository URL")
	}
	if endpoint.Protocol != "ssh" {
		return nil, nil
	}
	key, err := readSSHFile(cfg.SSHKeyFile)
	if err != nil {
		return nil, errors.New("cannot read SSH private key; require a regular file up to 64 KiB")
	}
	user := endpoint.User
	if cfg.Username != "" {
		user = cfg.Username
	}
	if user == "" {
		user = "git"
	}
	auth, err := gitSSH.NewPublicKeys(user, key, cfg.SSHKeyPassphrase)
	if err != nil {
		return nil, errors.New("cannot parse SSH private key; verify key and passphrase")
	}
	// Validate the configured mount before the library parses it.
	if _, err := readSSHFile(cfg.SSHKnownHostsFile); err != nil {
		return nil, errors.New("cannot read SSH known_hosts; require a regular file up to 64 KiB")
	}
	hosts, err := gitSSH.NewKnownHostsDb(cfg.SSHKnownHostsFile)
	if err != nil {
		return nil, errors.New("cannot parse SSH known_hosts")
	}
	auth.HostKeyCallback = hosts.HostKeyCallback()
	// With a custom callback go-git does not infer host-key algorithms. Limit
	// negotiation to this host's reviewed keys, without enabling SHA-1 algorithms.
	port := endpoint.Port
	if port <= 0 {
		port = gitSSH.DefaultPort
	}
	supported := ssh.SupportedAlgorithms().HostKeys
	for _, algorithm := range hosts.HostKeyAlgorithms(net.JoinHostPort(endpoint.Host, strconv.Itoa(port))) {
		if slices.Contains(supported, algorithm) {
			auth.HostKeyAlgorithms = append(auth.HostKeyAlgorithms, algorithm)
		}
	}
	if len(auth.HostKeyAlgorithms) == 0 {
		return nil, errors.New("no supported pinned SSH host key for repository")
	}
	return auth, nil
}

func readSSHFile(name string) ([]byte, error) {
	st, err := os.Stat(name)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	// #nosec G304 -- Operator-configured credential mount; regular-file validation and bounded read.
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err = f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if err != nil {
		return nil, err
	}
	if len(b) == 0 || len(b) > 64<<10 {
		return nil, errors.New("invalid SSH credential size")
	}
	return b, nil
}
