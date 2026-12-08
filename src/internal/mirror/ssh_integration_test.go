//go:build linux || darwin || freebsd

package mirror

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"git-sync/internal/testutil"
	"golang.org/x/crypto/ssh"
)

func sshGitServer(t *testing.T, repo string, host, client ssh.Signer, additionalHosts ...ssh.Signer) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if meta.User() != "git" || !bytes.Equal(key.Marshal(), client.PublicKey().Marshal()) {
			return nil, errors.New("unauthorized fixture key")
		}
		return nil, nil
	}}
	cfg.AddHostKey(host)
	for _, signer := range additionalHosts {
		cfg.AddHostKey(signer)
	}
	var mu sync.Mutex
	connections := make(map[net.Conn]bool)
	var workers sync.WaitGroup
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			connections[conn] = true
			mu.Unlock()
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer conn.Close()
				defer func() { mu.Lock(); delete(connections, conn); mu.Unlock() }()
				server, channels, requests, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for request := range channels {
					if request.ChannelType() != "session" {
						_ = request.Reject(ssh.UnknownChannelType, "session required")
						continue
					}
					channel, requests, err := request.Accept()
					if err != nil {
						return
					}
					for req := range requests {
						if req.Type != "exec" {
							_ = req.Reply(false, nil)
							continue
						}
						var payload struct{ Command string }
						if ssh.Unmarshal(req.Payload, &payload) != nil || !strings.HasPrefix(payload.Command, "git-upload-pack ") {
							_ = req.Reply(false, nil)
							break
						}
						_ = req.Reply(true, nil)
						// The fixture path is fixed by the test, never parsed from the SSH command.
						command := exec.CommandContext(ctx, "git", "upload-pack", "--strict", filepath.Join(repo, ".git"))
						input, err := command.StdinPipe()
						if err != nil {
							_ = channel.Close()
							break
						}
						command.Stdout = channel
						command.Stderr = channel.Stderr()
						if err := command.Start(); err != nil {
							_ = input.Close()
							_ = channel.Close()
							break
						}
						// Own the SSH input copier explicitly. Cmd.Wait must not
						// wait for SSH EOF before we can send the exit status.
						inputDone := make(chan struct{})
						go func() { _, _ = io.Copy(input, channel); _ = input.Close(); close(inputDone) }()
						status := uint32(0)
						if command.Wait() != nil {
							status = 1
						}
						_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
						_ = channel.Close()
						<-inputDone
						break
					}
					_ = channel.Close()
				}
			}()
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		<-accepted
		mu.Lock()
		for conn := range connections {
			_ = conn.Close()
		}
		mu.Unlock()
		workers.Wait()
	})
	return listener.Addr().String()
}

func TestSSHMirrorLifecycleAndHostVerification(t *testing.T) {
	remote := testutil.NewRemote(t)
	remote.Commit("config", "one")
	host, _ := sshTestKey(t, "")
	client, key := sshTestKey(t, "")
	address := sshGitServer(t, remote.Path, host, client)
	hosts := sshTestKnownHosts(t, address, host.PublicKey())
	cfg := Config{URL: "ssh://git@" + address + "/repo.git", Branch: "master", Root: filepath.Join(t.TempDir(), "root"),
		SSHKeyFile: key, SSHKnownHostsFile: hosts}
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := p.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(cfg.Root, "data", "config")
	if read(t, file) != "one" {
		t.Fatal("SSH initial content")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if result, err := p.Sync(ctx); err != nil || !result.Applied || read(t, file) != "one" {
		t.Fatalf("SSH repair: %+v %v", result, err)
	}
	remote.Commit("config", "two")
	if _, err := p.Sync(ctx); err != nil || read(t, file) != "two" {
		t.Fatalf("SSH update: %v", err)
	}
	if result, err := p.Sync(ctx); err != nil || result.Applied {
		t.Fatalf("SSH unchanged: %+v %v", result, err)
	}

	wrongHost, _ := sshTestKey(t, "")
	cfg.Root = filepath.Join(t.TempDir(), "wrong-host")
	cfg.SSHKnownHostsFile = sshTestKnownHosts(t, address, wrongHost.PublicKey())
	rejected, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer rejected.Close()
	if _, err := rejected.Sync(ctx); err == nil || rejected.Ready() {
		t.Fatal("wrong SSH host key was trusted")
	}

	_, wrongKey := sshTestKey(t, "")
	cfg.Root = filepath.Join(t.TempDir(), "wrong-client")
	cfg.SSHKnownHostsFile = hosts
	cfg.SSHKeyFile = wrongKey
	rejectedClient, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer rejectedClient.Close()
	if _, err := rejectedClient.Sync(ctx); err == nil || rejectedClient.Ready() {
		t.Fatal("wrong SSH client key was accepted")
	}
}

// A server can offer several host-key algorithms while the operator pins only
// one. Negotiate the pinned algorithm instead of selecting an unpinned key.
func TestSSHNegotiatesPinnedHostKeyAmongMultipleServerKeys(t *testing.T) {
	remote := testutil.NewRemote(t)
	remote.Commit("config", "one")
	pinned, _ := sshTestKey(t, "")
	client, key := sshTestKey(t, "")
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	other, err := ssh.NewSignerFromKey(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	address := sshGitServer(t, remote.Path, pinned, client, other)
	hosts := sshTestKnownHosts(t, address, pinned.PublicKey())
	p, err := New(Config{URL: "ssh://git@" + address + "/repo.git", Branch: "master", Root: filepath.Join(t.TempDir(), "root"), SSHKeyFile: key, SSHKnownHostsFile: hosts})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := p.Sync(ctx); err != nil {
		t.Fatalf("pinned ED25519 should negotiate despite server RSA key: %v", err)
	}
	if !p.Ready() {
		t.Fatal("successful pinned SSH fetch not ready")
	}
}
