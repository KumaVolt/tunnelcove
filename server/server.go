// Package server is the Tunnelcove edge. It accepts tunnel clients and routes
// public HTTP(S) traffic to them by hostname.
//
// Which hostname a client gets, and whether it may connect at all, is decided
// by an Authorizer. The open-source build ships SingleHost (one tunnel on one
// URL); the hosted service plugs in its own Authorizer with accounts,
// subdomains and custom domains.
package server

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/KumaVolt/tunnelcove/errpage"
	"github.com/KumaVolt/tunnelcove/proto"
)

// Grant is an Authorizer's decision for one client.
type Grant struct {
	// Host is the public hostname the tunnel is served on.
	Host string
	// Owner identifies the account (empty for self-hosted).
	Owner string
	// Labels carry extra data for the embedding service (e.g. the plan).
	Labels map[string]string
	// Notice and ExpiresIn are passed to the client in the Welcome.
	Notice    string
	ExpiresIn time.Duration
}

// Authorizer authenticates a client handshake and picks its hostname.
type Authorizer interface {
	Authorize(ctx context.Context, hello proto.Hello) (Grant, error)
}

// AuthorizerFunc adapts a function to Authorizer.
type AuthorizerFunc func(ctx context.Context, hello proto.Hello) (Grant, error)

func (f AuthorizerFunc) Authorize(ctx context.Context, h proto.Hello) (Grant, error) {
	return f(ctx, h)
}

// SingleHost serves exactly one tunnel on Host. Token, when set, is required.
type SingleHost struct {
	Host  string
	Token string
}

func (s SingleHost) Authorize(_ context.Context, h proto.Hello) (Grant, error) {
	if s.Token != "" && subtle.ConstantTimeCompare([]byte(s.Token), []byte(h.Token)) != 1 {
		return Grant{}, errors.New("invalid auth token")
	}
	return Grant{Host: s.Host}, nil
}

// Config configures an edge server.
type Config struct {
	// ControlHost is the hostname that accepts tunnel connections.
	ControlHost string
	// Authorizer decides who may connect and on which hostname.
	Authorizer Authorizer
	// PublicScheme is "https" or "http"; used to build tunnel URLs.
	PublicScheme string
	// PublicPort is appended to tunnel URLs when it is not the scheme default.
	PublicPort string
	// Fallback serves requests for ControlHost that are not tunnel traffic
	// (e.g. an API). Optional.
	Fallback http.Handler
	// Logger defaults to slog.Default().
	Logger *slog.Logger
	// OnOpen and OnClose, when set, are called (in their own goroutine) when a
	// tunnel starts serving and when it closes. Optional.
	OnOpen, OnClose func(TunnelInfo)
	// TrustProxyHeaders keeps X-Forwarded-Proto and X-Forwarded-Host from
	// the incoming request. Set it only behind your own reverse proxy (Caddy,
	// nginx) that sets them; otherwise visitors could fake them.
	TrustProxyHeaders bool
	// NotFound, when set, answers requests for hostnames with no tunnel.
	// The default is a short Tunnelcove page. Optional.
	NotFound http.Handler
}

// TunnelInfo describes an active tunnel.
type TunnelInfo struct {
	ID        string            `json:"id"`
	URL       string            `json:"public_url"`
	Host      string            `json:"hostname"`
	Owner     string            `json:"-"`
	Labels    map[string]string `json:"-"`
	Remote    string            `json:"client_addr"`
	StartedAt time.Time         `json:"started_at"`
}

type tunnel struct {
	TunnelInfo
	notice    string
	expiresIn time.Duration
	sess      *yamux.Session
	proxy     http.Handler
}

// Server is an http.Handler serving the control endpoint and tunnel traffic.
type Server struct {
	cfg     Config
	log     *slog.Logger
	mu      sync.RWMutex
	tunnels map[string]*tunnel // keyed by public hostname
}

// New creates a Server.
func New(cfg Config) *Server {
	if cfg.PublicScheme == "" {
		cfg.PublicScheme = "https"
	}
	cfg.ControlHost = normHost(cfg.ControlHost)
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Server{cfg: cfg, log: cfg.Logger, tunnels: map[string]*tunnel{}}
}

func normHost(h string) string { return strings.ToLower(strings.TrimSuffix(h, ".")) }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := normHost(stripPort(r.Host))
	if host == s.cfg.ControlHost {
		switch r.URL.Path {
		case proto.ConnectPath:
			s.handleConnect(w, r)
			return
		case proto.HealthPath:
			fmt.Fprintf(w, "ok %d\n", s.Count())
			return
		}
	}
	s.mu.RLock()
	t := s.tunnels[host]
	s.mu.RUnlock()
	if t != nil && t.sess != nil {
		t.proxy.ServeHTTP(w, r)
		return
	}
	if host == s.cfg.ControlHost && s.cfg.Fallback != nil {
		s.cfg.Fallback.ServeHTTP(w, r)
		return
	}
	if s.cfg.NotFound != nil {
		s.cfg.NotFound.ServeHTTP(w, r)
		return
	}
	errpage.Write(w, r, http.StatusNotFound, "No tunnel is running here",
		errpage.Text("Nothing is connected to "+host+" right now."),
		"If this is your URL: start the tunnel again with "+errpage.Code("tunnelcove http")+". Random URLs change every time a tunnel connects.")
}

// Count returns the number of active tunnels.
func (s *Server) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.tunnels)
}

// Lookup returns the active tunnel serving host.
func (s *Server) Lookup(host string) (TunnelInfo, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tunnels[normHost(stripPort(host))]
	if !ok || t.sess == nil {
		return TunnelInfo{}, false
	}
	return t.TunnelInfo, true
}

// InUse reports whether a tunnel is (being) served on host.
func (s *Server) InUse(host string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.tunnels[normHost(host)]
	return ok
}

// Tunnels lists active tunnels of owner.
func (s *Server) Tunnels(owner string) []TunnelInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []TunnelInfo{}
	for _, t := range s.tunnels {
		if t.Owner == owner && t.sess != nil {
			out = append(out, t.TunnelInfo)
		}
	}
	return out
}

// Stop closes the tunnel with id if it belongs to owner.
func (s *Server) Stop(owner, id string) bool {
	s.mu.RLock()
	var found *tunnel
	for _, t := range s.tunnels {
		if t.ID == id && t.Owner == owner {
			found = t
		}
	}
	s.mu.RUnlock()
	if found == nil || found.sess == nil {
		return false
	}
	_ = found.sess.Close()
	s.release(found)
	return true
}

// StopHost closes whatever tunnel serves host.
func (s *Server) StopHost(host string) {
	s.mu.RLock()
	t := s.tunnels[normHost(host)]
	s.mu.RUnlock()
	if t != nil && t.sess != nil {
		_ = t.sess.Close()
	}
}

// PublicURL builds the public URL for host.
func (s *Server) PublicURL(host string) string {
	u := s.cfg.PublicScheme + "://" + host
	if p := s.cfg.PublicPort; p != "" && !(p == "443" && s.cfg.PublicScheme == "https") && !(p == "80" && s.cfg.PublicScheme == "http") {
		u += ":" + p
	}
	return u
}

func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), proto.UpgradeProtocol) {
		http.Error(w, "expected Upgrade: "+proto.UpgradeProtocol, http.StatusBadRequest)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: "+proto.UpgradeProtocol+"\r\nConnection: Upgrade\r\n\r\n"); err != nil {
		return
	}
	c := &bufConn{Conn: conn, r: rw.Reader}

	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	var hello proto.Hello
	if err := proto.Read(c, &hello); err != nil {
		return
	}
	remote := r.Header.Get("X-Forwarded-For")
	if remote == "" {
		remote = conn.RemoteAddr().String()
	}
	t, err := s.claim(r.Context(), hello, remote)
	if err != nil {
		_ = proto.Write(c, proto.Welcome{OK: false, Error: err.Error()})
		return
	}
	if err := proto.Write(c, proto.Welcome{OK: true, ID: t.ID, URL: t.URL, Host: t.Host, Notice: t.notice, ExpiresIn: int(t.expiresIn.Seconds())}); err != nil {
		s.release(t)
		return
	}
	_ = conn.SetDeadline(time.Time{})

	ycfg := yamux.DefaultConfig()
	ycfg.LogOutput = io.Discard
	sess, err := yamux.Client(c, ycfg)
	if err != nil {
		s.release(t)
		return
	}
	s.mu.Lock()
	t.sess, t.proxy = sess, newProxy(sess, s.cfg.TrustProxyHeaders)
	s.mu.Unlock()
	s.log.Info("tunnel opened", "host", t.Host, "owner", t.Owner, "remote", remote)
	if s.cfg.OnOpen != nil {
		go s.cfg.OnOpen(t.TunnelInfo)
	}

	<-sess.CloseChan()
	s.release(t)
	s.log.Info("tunnel closed", "host", t.Host)
	if s.cfg.OnClose != nil {
		go s.cfg.OnClose(t.TunnelInfo)
	}
}

func (s *Server) claim(ctx context.Context, h proto.Hello, remote string) (*tunnel, error) {
	if s.cfg.Authorizer == nil {
		return nil, errors.New("server has no authorizer configured")
	}
	g, err := s.cfg.Authorizer.Authorize(ctx, h)
	if err != nil {
		return nil, err
	}
	host := normHost(g.Host)
	if host == "" {
		return nil, errors.New("server could not assign a hostname")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, taken := s.tunnels[host]; taken {
		return nil, fmt.Errorf("%s is already in use by another tunnel", host)
	}
	t := &tunnel{TunnelInfo: TunnelInfo{ID: newID(), Host: host, URL: s.PublicURL(host), Owner: g.Owner, Labels: g.Labels, Remote: remote, StartedAt: time.Now().UTC()}, notice: g.Notice, expiresIn: g.ExpiresIn}
	s.tunnels[host] = t
	return t, nil
}

func (s *Server) release(t *tunnel) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.tunnels[t.Host]; ok && cur == t {
		delete(s.tunnels, t.Host)
	}
}

func newProxy(sess *yamux.Session, trust bool) *httputil.ReverseProxy {
	tr := &http.Transport{
		DialContext:           func(context.Context, string, string) (net.Conn, error) { return sess.Open() },
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   100,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 5 * time.Minute,
		DisableCompression:    true, // never add an Accept-Encoding the visitor didn't send
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = pr.In.Host
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			if trust {
				for _, h := range []string{"X-Forwarded-Proto", "X-Forwarded-Host"} {
					if v := pr.In.Header.Get(h); v != "" {
						pr.Out.Header.Set(h, v)
					}
				}
			}
		},
		Transport:     tr,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			errpage.Write(w, r, http.StatusBadGateway, "The tunnel isn't answering",
				errpage.Text("The computer running this tunnel didn't respond. It may be reconnecting; try again in a few seconds."))
		},
	}
}

// bufConn drains any bytes buffered by net/http before reading from the raw conn.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(p []byte) (int, error) {
	if c.r != nil && c.r.Buffered() > 0 {
		return c.r.Read(p)
	}
	return c.Conn.Read(p)
}

func stripPort(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return h
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "tn_" + hex.EncodeToString(b)
}
