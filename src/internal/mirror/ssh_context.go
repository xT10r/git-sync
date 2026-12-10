package mirror

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/go-git/go-git/v5/plumbing/transport"
	"golang.org/x/net/proxy"
)

var sshOperations sync.Map
var sshOperationID atomic.Uint64

// go-git establishes SSH before entering its context-aware pack session. Its
// proxy extension lets us bind the actual socket to the fetch context without
// replacing SSH, host verification or the Git protocol implementation. Register
// once before workers start; the operation registry itself is concurrency-safe.
func init() {
	proxy.RegisterDialerType("gitsync-context", func(u *url.URL, _ proxy.Dialer) (proxy.Dialer, error) {
		operation, ok := sshOperations.Load(u.Host)
		if !ok {
			return nil, errors.New("SSH operation is no longer active")
		}
		return operation.(*sshOperationDialer), nil
	})
}

func sshContextProxy(parent context.Context) (transport.ProxyOptions, func()) {
	ctx, cancel := context.WithCancel(parent)
	id := strconv.FormatUint(sshOperationID.Add(1), 10)
	// Preserve the existing SSH ALL_PROXY/NO_PROXY behavior. Resolve the dialer
	// before publishing this operation so its internal identifier is never egress.
	sshOperations.Store(id, &sshOperationDialer{ctx: ctx, forward: proxy.FromEnvironment()})
	return transport.ProxyOptions{URL: "gitsync-context://" + id}, func() {
		cancel()
		sshOperations.Delete(id)
	}
}

type sshOperationDialer struct {
	ctx     context.Context
	forward proxy.Dialer
}

func (d *sshOperationDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(d.ctx, network, address)
}

func (d *sshOperationDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	forward, ok := d.forward.(proxy.ContextDialer)
	if !ok {
		return nil, errors.New("SSH proxy must support context cancellation")
	}
	// Honor both the fetch lifetime and any transport-specific dial deadline.
	dialCtx, cancel := context.WithCancel(d.ctx)
	stopDial := context.AfterFunc(ctx, cancel)
	defer cancel()
	defer stopDial()
	conn, err := forward.DialContext(dialCtx, network, address)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(d.ctx, func() { _ = conn.Close() })
	return &sshContextConn{Conn: conn, stop: stop}, nil
}

type sshContextConn struct {
	net.Conn
	stop func() bool
}

func (c *sshContextConn) Close() error {
	c.stop()
	return c.Conn.Close()
}
