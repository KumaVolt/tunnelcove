// Package server implements the tunnelcove edge: it accepts tunnel clients and
// routes public HTTP(S) traffic for <subdomain>.<domain> through them.
package server

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/KumaVolt/tunnelcove/internal/proto"
)

// Config configures an edge server.
type Config struct {
	// Domain is the base domain; tunnels are served at <sub>.<Domain>.
	Domain string
	// PublicScheme is "https" or "http"; used to build tunnel URLs.
	PublicScheme string
	// PublicPort is appended to tunnel URLs when it is not the scheme default.
	PublicPort string
	// Tokens is the set of accepted auth tokens. Empty means no auth (open server).
	Tokens []string
	// Logger defaults to slog.Default().
	Logger *slog.Logger
}

// Server is an http.Handler serving both the control endpoint and tunnel traffic.
type Server struct {
	cfg     Config
	log     *slog.Logger
	mu      sync.RWMutex
	tunnels map[string]*tunnel
}

type tunnel struct {
	sub   string
	sess  *yamux.Session
	proxy *httputil.ReverseProxy
}

// New creates a Server.
func New(cfg Config) *Server {
	if cfg.PublicScheme == "" {
		cfg.PublicScheme = "https"
	}
	cfg.Domain = strings.ToLower(strings.TrimSuffix(cfg.Domain, "."))
	l := cfg.Logger
	if l == nil {
		l = slog.Default()
	}
	return &Server{cfg: cfg, log: l, tunnels: map[string]*tunnel{}}
}

// Count returns the number of active tunnels.
func (s *Server) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.tunnels)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(stripPort(r.Host))
	switch {
	case host == s.cfg.Domain && r.URL.Path == proto.ConnectPath:
		s.handleConnect(w, r)
	case host == s.cfg.Domain:
		if r.URL.Path == "/healthz" {
			fmt.Fprintf(w, "ok %d\n", s.Count())
			return
		}
		fmt.Fprintf(w, "tunnelcove edge for %s\n", s.cfg.Domain)
	case strings.HasSuffix(host, "."+s.cfg.Domain):
		sub := strings.TrimSuffix(host, "."+s.cfg.Domain)
		s.mu.RLock()
		t := s.tunnels[sub]
		s.mu.RUnlock()
		if t == nil {
			http.Error(w, fmt.Sprintf("tunnel %s not found", host), http.StatusNotFound)
			return
		}
		t.proxy.ServeHTTP(w, r)
	default:
		http.Error(w, "unknown host", http.StatusNotFound)
	}
}

var subdomainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

var reserved = map[string]bool{"www": true, "api": true, "app": true, "admin": true, "dashboard": true, "docs": true, "mcp": true, "mail": true}

func (s *Server) checkToken(tok string) bool {
	if len(s.cfg.Tokens) == 0 {
		return true
	}
	ok := false
	for _, t := range s.cfg.Tokens {
		if subtle.ConstantTimeCompare([]byte(t), []byte(tok)) == 1 {
			ok = true
		}
	}
	return ok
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
	_, err = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: "+proto.UpgradeProtocol+"\r\nConnection: Upgrade\r\n\r\n")
	if err != nil {
		conn.Close()
		return
	}
	c := &bufConn{Conn: conn, r: rw.Reader}

	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	var hello proto.Hello
	if err := proto.Read(c, &hello); err != nil {
		conn.Close()
		return
	}
	sub, err := s.claim(hello)
	if err != nil {
		_ = proto.Write(c, proto.Welcome{OK: false, Error: err.Error()})
		conn.Close()
		return
	}
	host := sub + "." + s.cfg.Domain
	url := s.cfg.PublicScheme + "://" + host
	if p := s.cfg.PublicPort; p != "" && !(p == "443" && s.cfg.PublicScheme == "https") && !(p == "80" && s.cfg.PublicScheme == "http") {
		url += ":" + p
	}
	if err := proto.Write(c, proto.Welcome{OK: true, URL: url, Host: host}); err != nil {
		s.release(sub, nil)
		conn.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})

	ycfg := yamux.DefaultConfig()
	ycfg.LogOutput = io.Discard
	sess, err := yamux.Client(c, ycfg)
	if err != nil {
		s.release(sub, nil)
		conn.Close()
		return
	}
	t := &tunnel{sub: sub, sess: sess, proxy: newProxy(sess)}
	s.mu.Lock()
	s.tunnels[sub] = t
	s.mu.Unlock()
	s.log.Info("tunnel opened", "host", host, "remote", conn.RemoteAddr().String())

	<-sess.CloseChan()
	s.release(sub, t)
	s.log.Info("tunnel closed", "host", host)
}

// claim validates the hello and reserves a subdomain. The reservation is a nil
// placeholder until the session is ready.
func (s *Server) claim(h proto.Hello) (string, error) {
	if !s.checkToken(h.Token) {
		return "", errors.New("invalid auth token")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sub := strings.ToLower(h.Subdomain)
	if sub != "" {
		if !subdomainRe.MatchString(sub) {
			return "", fmt.Errorf("invalid subdomain %q", sub)
		}
		if reserved[sub] {
			return "", fmt.Errorf("subdomain %q is reserved", sub)
		}
		if _, taken := s.tunnels[sub]; taken {
			return "", fmt.Errorf("subdomain %q is already in use", sub)
		}
	} else {
		for i := 0; ; i++ {
			sub = randomName()
			if _, taken := s.tunnels[sub]; !taken && !reserved[sub] {
				break
			}
			if i > 50 {
				return "", errors.New("could not allocate subdomain")
			}
		}
	}
	s.tunnels[sub] = &tunnel{sub: sub, proxy: placeholderProxy()}
	return sub, nil
}

func (s *Server) release(sub string, t *tunnel) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.tunnels[sub]; ok && (t == nil || cur == t) {
		delete(s.tunnels, sub)
	}
}

func newProxy(sess *yamux.Session) *httputil.ReverseProxy {
	tr := &http.Transport{
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			return sess.Open()
		},
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   100,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 5 * time.Minute,
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = pr.In.Host
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
		},
		Transport:     tr,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "tunnelcove: could not reach the local service behind this tunnel", http.StatusBadGateway)
		},
	}
}

func placeholderProxy() *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(*httputil.ProxyRequest) {},
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("tunnel starting")
		}),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "tunnel is starting", http.StatusServiceUnavailable)
		},
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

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

var adjectives = []string{"amber", "bold", "brave", "calm", "clever", "cosmic", "crisp", "dusty", "eager", "fancy", "gentle", "happy", "jolly", "keen", "lucky", "mellow", "nimble", "proud", "quiet", "rapid", "shiny", "silent", "swift", "tidy", "vivid", "witty"}
var nouns = []string{"badger", "comet", "falcon", "fox", "gecko", "heron", "koala", "lynx", "maple", "meadow", "otter", "panda", "pebble", "pine", "raven", "river", "robin", "sparrow", "tiger", "walrus", "willow", "zebra"}

func randomName() string {
	pick := func(l []string) string {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(l))))
		return l[n.Int64()]
	}
	n, _ := rand.Int(rand.Reader, big.NewInt(10000))
	return fmt.Sprintf("%s-%s-%04d", pick(adjectives), pick(nouns), n.Int64())
}
