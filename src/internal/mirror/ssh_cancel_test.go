//go:build linux || darwin || freebsd

package mirror

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestSecuritySSHHandshakeCancellation(t *testing.T) {
	for _, timeout := range []bool{true, false} {
		name := "cancel"
		if timeout {
			name = "deadline"
		}
		t.Run(name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			accepted := make(chan net.Conn, 1)
			go func() {
				conn, err := listener.Accept()
				if err == nil {
					accepted <- conn
				}
			}()
			host, _ := sshTestKey(t, "")
			_, key := sshTestKey(t, "")
			cfg := Config{URL: "ssh://git@" + listener.Addr().String() + "/repo.git", Root: filepath.Join(t.TempDir(), "root"), Branch: "main", SSHKeyFile: key, SSHKnownHostsFile: sshTestKnownHosts(t, listener.Addr().String(), host.PublicKey())}
			p, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			var ctx context.Context
			var cancel context.CancelFunc
			want := context.Canceled
			if timeout {
				ctx, cancel = context.WithTimeout(context.Background(), 250*time.Millisecond)
				want = context.DeadlineExceeded
			} else {
				ctx, cancel = context.WithCancel(context.Background())
			}
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := p.Fetch(ctx); done <- err }()
			var peer net.Conn
			select {
			case peer = <-accepted:
			case <-time.After(2 * time.Second):
				cancel()
				t.Fatal("SSH fixture never accepted a connection")
			}
			defer peer.Close()
			if !timeout {
				cancel()
			}
			select {
			case err := <-done:
				if !errors.Is(err, want) {
					t.Fatalf("fetch returned %v, expected %v", err, want)
				}
			case <-time.After(time.Second):
				// Release the deliberately silent peer before failing; leave no blocked worker.
				peer.Close()
				<-done
				t.Fatal("silent SSH peer retained fetch after cancellation")
			}
		})
	}
}
