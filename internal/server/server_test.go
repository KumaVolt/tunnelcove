package server_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/KumaVolt/tunnelcove/internal/client"
	"github.com/KumaVolt/tunnelcove/internal/server"
)

func startTunnel(t *testing.T, edgeAddr string, o client.Options) *client.Tunnel {
	t.Helper()
	o.Server = "http://" + edgeAddr
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	tun, err := client.Connect(ctx, o)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	go tun.Serve(ctx)
	return tun
}

func TestHTTPTunnel(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Host", r.Host)
		w.Write([]byte("hello " + r.URL.Path + " " + string(body)))
	}))
	defer local.Close()
	edgeAddr, hc := setupConnectable(t)

	tun := startTunnel(t, edgeAddr, client.Options{LocalAddr: strings.TrimPrefix(local.URL, "http://"), Subdomain: "demo"})
	if !strings.HasPrefix(tun.URL, "http://demo.tunnelcove.test") {
		t.Fatalf("unexpected url %s", tun.URL)
	}
	for i := 0; i < 5; i++ {
		resp, err := hc.Post("http://demo.tunnelcove.test/path", "text/plain", strings.NewReader("body"))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "hello /path body" {
			t.Fatalf("got %q", b)
		}
		if h := resp.Header.Get("X-Host"); !strings.HasPrefix(h, "demo.tunnelcove.test") {
			t.Fatalf("host header not preserved: %q", h)
		}
	}

	// Duplicate subdomain is refused.
	_, err := client.Connect(context.Background(), client.Options{Server: "http://" + edgeAddr, Subdomain: "demo", LocalAddr: "x:1"})
	if err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("expected in-use error, got %v", err)
	}

	// Closing the tunnel frees the name and returns 404.
	tun.Close()
	time.Sleep(100 * time.Millisecond)
	resp, err := hc.Get("http://demo.tunnelcove.test/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after close, got %d", resp.StatusCode)
	}
}

func TestAuthAndRandomName(t *testing.T) {
	edgeAddr, _ := setupConnectable(t, "secret")
	_, err := client.Connect(context.Background(), client.Options{Server: "http://" + edgeAddr, LocalAddr: "x:1", Token: "wrong"})
	if err == nil || !strings.Contains(err.Error(), "invalid auth token") {
		t.Fatalf("expected auth error, got %v", err)
	}
	tun := startTunnel(t, edgeAddr, client.Options{LocalAddr: "x:1", Token: "secret"})
	if !strings.HasSuffix(strings.Split(tun.URL, "://")[1], ".tunnelcove.test") {
		t.Fatalf("unexpected url %s", tun.URL)
	}
}

func TestLocalServiceDown(t *testing.T) {
	edgeAddr, hc := setupConnectable(t)
	startTunnel(t, edgeAddr, client.Options{LocalAddr: "127.0.0.1:1", Subdomain: "down"})
	resp, err := hc.Get("http://down.tunnelcove.test/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", resp.StatusCode)
	}
}

func TestWebSocketUpgrade(t *testing.T) {
	// A raw "upgrade" echo server: after the 101 it echoes bytes back.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				if _, err := http.ReadRequest(br); err != nil {
					return
				}
				io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: echo\r\nConnection: Upgrade\r\n\r\n")
				io.Copy(c, br)
			}(c)
		}
	}()
	edgeAddr, _ := setupConnectable(t)
	startTunnel(t, edgeAddr, client.Options{LocalAddr: ln.Addr().String(), Subdomain: "ws"})

	c, err := net.Dial("tcp", edgeAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "GET / HTTP/1.1\r\nHost: ws.tunnelcove.test\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("upgrade failed: %v %v", err, resp)
	}
	io.WriteString(c, "ping")
	buf := make([]byte, 4)
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo failed: %q %v", buf, err)
	}
}

// setupConnectable is setup, but the edge answers the control endpoint on its
// raw address too, by treating the listener address as the base domain host.
func setupConnectable(t *testing.T, tokens ...string) (string, *http.Client) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := server.New(server.Config{Domain: "tunnelcove.test", PublicScheme: "http", Tokens: tokens})
	// Route control requests addressed to the raw IP to the base domain.
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Host, "127.0.0.1") {
			r.Host = "tunnelcove.test"
		}
		h.ServeHTTP(w, r)
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	addr := ln.Addr().String()
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, n, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, n, addr)
	}}, Timeout: 5 * time.Second}
	return addr, hc
}
