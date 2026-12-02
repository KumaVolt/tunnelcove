// Package client implements the tunnelcove agent: it connects to an edge server and
// forwards every tunneled connection to a local address.
package client

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/KumaVolt/tunnelcove/internal/proto"
)

// Version is reported to the server in the handshake.
var Version = "dev"

// Options configures a tunnel.
type Options struct {
	// Server is the edge URL, e.g. https://tunnelcove.dev or http://localhost:8080.
	Server string
	// Token authenticates the client. Optional for open servers.
	Token string
	// Subdomain requests a specific subdomain. Empty for random.
	Subdomain string
	// LocalAddr is the address to forward to, e.g. localhost:3000.
	LocalAddr string
	// InsecureSkipVerify disables TLS verification (self-hosting with self-signed certs).
	InsecureSkipVerify bool
	Logger             *slog.Logger
}

// ErrRejected is returned when the server refuses the tunnel; retrying will not help.
type ErrRejected struct{ Reason string }

func (e *ErrRejected) Error() string { return "server rejected tunnel: " + e.Reason }

// Tunnel is an established tunnel.
type Tunnel struct {
	URL  string
	sess *yamux.Session
	opts Options
	log  *slog.Logger
}

// Connect opens a tunnel. Call Serve to start forwarding.
func Connect(ctx context.Context, o Options) (*Tunnel, error) {
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	u, err := url.Parse(o.Server)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid server URL %q", o.Server)
	}
	addr := u.Host
	if u.Port() == "" {
		if u.Scheme == "http" {
			addr += ":80"
		} else {
			addr += ":443"
		}
	}
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	var conn net.Conn
	if u.Scheme == "http" {
		conn, err = d.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = (&tls.Dialer{NetDialer: d, Config: &tls.Config{ServerName: u.Hostname(), InsecureSkipVerify: o.InsecureSkipVerify, NextProtos: []string{"http/1.1"}}}).DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: %s\r\n\r\n", proto.ConnectPath, u.Host, proto.UpgradeProtocol)
	if _, err := io.WriteString(conn, req); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		conn.Close()
		return nil, fmt.Errorf("server answered %s: %s", resp.Status, body)
	}
	c := &bufConn{Conn: conn, r: br}
	if err := proto.Write(c, proto.Hello{Token: o.Token, Subdomain: o.Subdomain, Version: Version}); err != nil {
		conn.Close()
		return nil, err
	}
	var w proto.Welcome
	if err := proto.Read(c, &w); err != nil {
		conn.Close()
		return nil, err
	}
	if !w.OK {
		conn.Close()
		return nil, &ErrRejected{Reason: w.Error}
	}
	_ = conn.SetDeadline(time.Time{})
	ycfg := yamux.DefaultConfig()
	ycfg.LogOutput = io.Discard
	sess, err := yamux.Server(c, ycfg)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &Tunnel{URL: w.URL, sess: sess, opts: o, log: log}, nil
}

// Serve forwards streams until the tunnel closes or ctx is done.
func (t *Tunnel) Serve(ctx context.Context) error {
	go func() {
		select {
		case <-ctx.Done():
			t.sess.Close()
		case <-t.sess.CloseChan():
		}
	}()
	for {
		stream, err := t.sess.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("tunnel closed: %w", err)
		}
		go t.forward(stream)
	}
}

// Close closes the tunnel.
func (t *Tunnel) Close() error { return t.sess.Close() }

func (t *Tunnel) forward(stream net.Conn) {
	defer stream.Close()
	local, err := net.DialTimeout("tcp", t.opts.LocalAddr, 10*time.Second)
	if err != nil {
		t.log.Warn("could not reach local service", "addr", t.opts.LocalAddr, "err", err)
		_, _ = io.WriteString(stream, "HTTP/1.1 502 Bad Gateway\r\nContent-Type: text/plain\r\nConnection: close\r\n\r\ntunnelcove: nothing is listening on "+t.opts.LocalAddr+"\n")
		return
	}
	defer local.Close()
	pipe(stream, local)
}

func pipe(a, b net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
	}
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
}

// Run connects and keeps the tunnel up, reconnecting with backoff. onConnect is
// called with the public URL every time a tunnel is established.
func Run(ctx context.Context, o Options, onConnect func(url string)) error {
	backoff := time.Second
	for {
		t, err := Connect(ctx, o)
		if err != nil {
			var rej *ErrRejected
			if errors.As(err, &rej) {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if o.Logger != nil {
				o.Logger.Warn("connect failed, retrying", "err", err, "in", backoff)
			}
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return ctx.Err()
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = time.Second
		if onConnect != nil {
			onConnect(t.URL)
		}
		err = t.Serve(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if o.Logger != nil {
			o.Logger.Warn("tunnel dropped, reconnecting", "err", err)
		}
	}
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(p []byte) (int, error) {
	if c.r.Buffered() > 0 {
		return c.r.Read(p)
	}
	return c.Conn.Read(p)
}
