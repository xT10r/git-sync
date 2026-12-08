package mirror

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitSSH "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func sshTestKey(t *testing.T, passphrase string) (ssh.Signer, string) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	var block *pem.Block
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(key, "fixture")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(key, "fixture", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0600); err != nil {
		t.Fatal(err)
	}
	return signer, path
}

func sshTestKnownHosts(t *testing.T, address string, key ssh.PublicKey) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(name, []byte(knownhosts.Line([]string{knownhosts.Normalize(address)}, key)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestSSHKeyAndHostConfiguration(t *testing.T) {
	host, _ := sshTestKey(t, "")
	_, encrypted := sshTestKey(t, "fixture-passphrase")
	hosts := sshTestKnownHosts(t, "example.invalid:2222", host.PublicKey())
	cfg := Config{URL: "ssh://git@example.invalid:2222/team/repo.git", Branch: "main",
		SSHKeyFile: encrypted, SSHKeyPassphrase: "fixture-passphrase", SSHKnownHostsFile: hosts}
	if err := ValidateRepositoryConfig(cfg); err != nil {
		t.Fatal(err)
	}
	method, err := sshAuthentication(cfg)
	if err != nil {
		t.Fatal(err)
	}
	auth, ok := method.(*gitSSH.PublicKeys)
	if !ok || auth.User != "git" || auth.HostKeyCallback == nil || len(auth.HostKeyAlgorithms) != 1 || auth.HostKeyAlgorithms[0] != ssh.KeyAlgoED25519 {
		t.Fatal("SSH key or host callback not installed")
	}
	cfg.SSHKeyPassphrase = "incorrect-private-passphrase"
	if _, err := sshAuthentication(cfg); err == nil || strings.Contains(err.Error(), cfg.SSHKeyPassphrase) {
		t.Fatal("wrong passphrase accepted or disclosed")
	}
	cfg.SSHKeyPassphrase = "fixture-passphrase"
	cfg.SSHKnownHostsFile = filepath.Join(t.TempDir(), "missing")
	if _, err := sshAuthentication(cfg); err == nil || strings.Contains(err.Error(), cfg.SSHKnownHostsFile) {
		t.Fatal("missing known_hosts accepted or disclosed")
	}
}

func TestRepositoryTransportValidation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     Config
		invalid bool
	}{
		{"HTTPS token", Config{URL: "https://example.invalid/repo.git", Token: "fixture"}, false},
		{"SSH URL", Config{URL: "ssh://git@example.invalid:2222/repo.git", SSHKeyFile: "key", SSHKnownHostsFile: "hosts"}, false},
		{"SCP SSH", Config{URL: "git@example.invalid:team/repo.git", SSHKeyFile: "key", SSHKnownHostsFile: "hosts"}, false},
		{"SSH no key", Config{URL: "git@example.invalid:team/repo.git", SSHKnownHostsFile: "hosts"}, true},
		{"SSH no host pin", Config{URL: "ssh://git@example.invalid/repo.git", SSHKeyFile: "key"}, true},
		{"SSH inline password", Config{URL: "ssh://git:hidden@example.invalid/repo.git", SSHKeyFile: "key", SSHKnownHostsFile: "hosts"}, true},
		{"SSH token", Config{URL: "ssh://git@example.invalid/repo.git", Token: "fixture", SSHKeyFile: "key", SSHKnownHostsFile: "hosts"}, true},
		{"HTTP key", Config{URL: "https://example.invalid/repo.git", SSHKeyFile: "key"}, true},
		{"Plaintext token", Config{URL: "http://example.invalid/repo.git", Token: "fixture"}, true},
		{"SSH query", Config{URL: "ssh://git@example.invalid/repo.git?token=hidden", SSHKeyFile: "key", SSHKnownHostsFile: "hosts"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRepositoryConfig(tc.cfg)
			if (err != nil) != tc.invalid {
				t.Fatalf("invalid=%t error=%v", tc.invalid, err)
			}
			if err != nil && strings.Contains(err.Error(), "hidden") {
				t.Fatal("credential in error")
			}
		})
	}
}
