package testserver

import (
	"context"
	"io"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	platformconfig "github.com/techorionai/constellation-platform-go/config"
)

// Proxy is a TCP proxy to a container. A test stops it to make the
// database unavailable for the service, and starts it again to bring the
// database back.
type Proxy struct {
	target string
	addr   string

	mu      sync.Mutex
	l       net.Listener
	conns   map[net.Conn]struct{}
	running bool
	// blackhole makes the proxy accept a connection and give no answer.
	blackhole bool
	wg        sync.WaitGroup
	// sent counts the bytes that clients sent to the target.
	sent atomic.Int64
}

// NewProxy starts a proxy to the PostgreSQL container and returns it with a
// copy of db that connects through the proxy. The cleanup of the test closes
// the proxy.
func (e *Env) NewProxy(t testing.TB, db DB) (*Proxy, DB) {
	t.Helper()
	u, err := url.Parse(string(db.URL))
	if err != nil {
		t.Fatalf("testserver: parse the database URL: %v", err)
	}
	p := e.NewTCPProxy(t, u.Host)
	u.Host = p.Addr()
	return p, DB{URL: platformconfig.Secret(u.String()), Name: db.Name}
}

// NewTCPProxy starts a proxy to the address target (host:port). The cleanup of
// the test closes the proxy.
func (e *Env) NewTCPProxy(t testing.TB, target string) *Proxy {
	t.Helper()
	return NewTCPProxy(t, target)
}

// NewTCPProxy starts a proxy to the address target (host:port) with no Env. The
// cleanup of the test closes the proxy.
func NewTCPProxy(t testing.TB, target string) *Proxy {
	t.Helper()
	p := &Proxy{target: target, conns: map[net.Conn]struct{}{}}
	if err := p.Start(); err != nil {
		t.Fatalf("testserver: start the proxy: %v", err)
	}
	t.Cleanup(p.Stop)
	return p
}

// Addr returns the address (host:port) that the proxy listens on.
func (p *Proxy) Addr() string { return p.addr }

// Start listens again on the address of the proxy. The first call chooses a
// free local port.
func (p *Proxy) Start() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.running {
		return nil
	}
	addr := p.addr
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
	if err != nil {
		return err
	}
	p.l, p.addr, p.running = l, l.Addr().String(), true
	p.wg.Add(1)
	go p.accept(l)
	return nil
}

// SetBlackhole makes the proxy accept new connections and give no answer, or
// forward them again. A connection that exists does not change.
func (p *Proxy) SetBlackhole(v bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.blackhole = v
}

// Stop closes the listener and all connections. The service gets connection
// errors until Start runs again.
func (p *Proxy) Stop() {
	p.mu.Lock()
	if !p.running {
		p.mu.Unlock()
		return
	}
	p.running = false
	_ = p.l.Close()
	for c := range p.conns {
		_ = c.Close()
	}
	p.mu.Unlock()
	p.wg.Wait()
}

func (p *Proxy) accept(l net.Listener) {
	defer p.wg.Done()
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		hole := p.blackhole
		p.mu.Unlock()
		if hole {
			p.mu.Lock()
			p.conns[c] = struct{}{}
			p.mu.Unlock()
			p.wg.Add(1)
			go func() {
				defer p.wg.Done()
				_, _ = io.Copy(io.Discard, c)
				_ = c.Close()
				p.mu.Lock()
				delete(p.conns, c)
				p.mu.Unlock()
			}()
			continue
		}
		up, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", p.target)
		if err != nil {
			_ = c.Close()
			continue
		}
		p.mu.Lock()
		if !p.running {
			p.mu.Unlock()
			_ = c.Close()
			_ = up.Close()
			continue
		}
		p.conns[c], p.conns[up] = struct{}{}, struct{}{}
		p.mu.Unlock()
		p.wg.Add(2)
		go p.pipe(c, up)
		go p.pipeCounted(up, c)
	}
}

// Accepted returns the number of bytes that clients sent to the target. A test
// uses it to check that a client made no request.
func (p *Proxy) Accepted() int { return int(p.sent.Load()) }

// pipeCounted copies from a client to the target and counts the bytes.
func (p *Proxy) pipeCounted(dst, src net.Conn) {
	defer p.wg.Done()
	_, _ = io.Copy(dst, countingReader{r: src, n: &p.sent})
	_ = dst.Close()
	_ = src.Close()
	p.mu.Lock()
	delete(p.conns, dst)
	delete(p.conns, src)
	p.mu.Unlock()
}

type countingReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c countingReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n.Add(int64(n))
	return n, err
}

func (p *Proxy) pipe(dst, src net.Conn) {
	defer p.wg.Done()
	_, _ = io.Copy(dst, src)
	_ = dst.Close()
	_ = src.Close()
	p.mu.Lock()
	delete(p.conns, dst)
	delete(p.conns, src)
	p.mu.Unlock()
}
