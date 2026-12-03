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
	"net/http/httputil"
	"net/url"
	"time"

	stdlog "log"

	"github.com/hashicorp/yamux"

	"github.com/KumaVolt/tunnelcove/errpage"
	"github.com/KumaVolt/tunnelcove/inspect"
	"github.com/KumaVolt/tunnelcove/proto"
)

// Version is reported to the server in the handshake.
var Version = "dev"

// Options configures a tunnel.
type Options struct {
	// Server is the edge URL, e.g. https://tunnelcove.dev or http://localhost:8080.
	Server string
	// Token authenticates the client. Optional for open servers.
	Token string
	// Subdomain requests a specific subdomain (hosted service). Empty for random.
	Subdomain string
	// Hostname requests a verified custom domain (hosted service).
	Hostname string
	// LocalAddr is the address to forward to, e.g. localhost:3000.
	LocalAddr string
	// InsecureSkipVerify disables TLS verification (self-hosting with self-signed certs).
	InsecureSkipVerify bool
	// OnTunnel, if set, is called with every new tunnel after onConnect,
	// e.g. to show its Notice and ExpiresIn.
	OnTunnel func(*Tunnel)
	// Recorder, if set, records every request for the inspector.
	Recorder *inspect.Recorder
	Logger   *slog.Logger
}

// ErrRejected is returned when the server refuses the tunnel; retrying will not help.
type ErrRejected struct{ Reason string }

func (e *ErrRejected) Error() string { return "server rejected tunnel: " + e.Reason }

// Tunnel is an established tunnel.
type Tunnel struct {
	URL string
	// Notice is a message from the server for the user (may be empty).
	Notice string
	// ExpiresIn is how long the server keeps the tunnel open (0 = no limit).
	ExpiresIn time.Duration
	sess      *yamux.Session
	opts      Options
	log       *slog.Logger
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
	if err := proto.Write(c, proto.Hello{Token: o.Token, Subdomain: o.Subdomain, Hostname: o.Hostname, Version: Version}); err != nil {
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
	return &Tunnel{URL: w.URL, Notice: w.Notice, ExpiresIn: time.Duration(w.ExpiresIn) * time.Second, sess: sess, opts: o, log: log}, nil
}

// Serve proxies tunneled HTTP requests to the local address until the tunnel
// closes or ctx is done.
func (t *Tunnel) Serve(ctx context.Context) error {
	proxy := LocalProxy(t.opts.LocalAddr, t.log)
	// Each tunnel gets its own connections to the local app; close them
	// when it ends instead of leaving them idle after every reconnect.
	defer proxy.Transport.(*http.Transport).CloseIdleConnections()
	srv := &http.Server{Handler: t.wrap(proxy), ReadHeaderTimeout: time.Minute, ErrorLog: stdlog.New(io.Discard, "", 0)}
	go func() {
		select {
		case <-ctx.Done():
		case <-t.sess.CloseChan():
		}
		srv.Close()
		t.sess.Close()
	}()
	err := srv.Serve(t.sess)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("tunnel closed: %w", err)
}

// Close closes the tunnel.
func (t *Tunnel) Close() error { return t.sess.Close() }

// Handler is the handler serving tunneled requests: a reverse proxy to the
// local address, wrapped by the recorder when one is configured.
func (t *Tunnel) Handler() http.Handler {
	return t.wrap(LocalProxy(t.opts.LocalAddr, t.log))
}

func (t *Tunnel) wrap(h http.Handler) http.Handler {
	if t.opts.Recorder != nil {
		return t.opts.Recorder.Middleware(h)
	}
	return h
}

// LocalProxy forwards requests (including WebSocket upgrades) to addr,
// keeping the public Host header.
func LocalProxy(addr string, log *slog.Logger) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = addr
			pr.Out.Host = pr.In.Host
			// The edge server set X-Forwarded-For/Host/Proto for the original
			// visitor. Rewrite drops them from Out, so pass them on: apps need
			// them to build https URLs (OAuth redirects, secure cookies).
			for _, h := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				if v, ok := pr.In.Header[h]; ok {
					pr.Out.Header[h] = v
				}
			}
		},
		// Don't add an Accept-Encoding the visitor never sent.
		Transport:     &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext, MaxIdleConns: 100, IdleConnTimeout: 90 * time.Second, DisableCompression: true},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if log != nil {
				log.Warn("could not reach local service", "addr", addr, "err", err)
			}
			errpage.Write(w, r, http.StatusBadGateway, "Nothing is answering on "+addr,
				errpage.Text("The tunnel is connected, but no app is listening on "+addr+" on the computer running it."),
				"If that's your computer: start your app, or restart the tunnel with the port your app uses, e.g. "+errpage.Code("tunnelcove http 3000")+".")
		},
	}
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
		if o.OnTunnel != nil {
			o.OnTunnel(t)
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
