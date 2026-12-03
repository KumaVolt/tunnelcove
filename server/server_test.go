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

	"github.com/KumaVolt/tunnelcove/client"
	"github.com/KumaVolt/tunnelcove/inspect"
	"github.com/KumaVolt/tunnelcove/server"
)

const host = "dev.example.test"

// edge starts a single-host edge and returns the address clients dial plus an
// HTTP client that sends every request there (simulating DNS for host).
func edge(t *testing.T, token string) (string, *http.Client) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := server.New(server.Config{ControlHost: host, Authorizer: server.SingleHost{Host: host, Token: token}, PublicScheme: "http"})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Host, "127.0.0.1") { // the test client dials by IP
			r.Host = host
		}
		h.ServeHTTP(w, r)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	addr := ln.Addr().String()
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, n, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, n, addr)
	}}, Timeout: 5 * time.Second}
	return addr, hc
}

func open(t *testing.T, addr string, o client.Options) *client.Tunnel {
	t.Helper()
	o.Server = "http://" + addr
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	tun, err := client.Connect(ctx, o)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	go tun.Serve(ctx)
	return tun
}

func TestHTTPTunnelAndInspector(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Host", r.Host)
		w.Write([]byte("hello " + r.URL.Path + " " + string(body)))
	}))
	defer local.Close()
	addr, hc := edge(t, "")
	target := strings.TrimPrefix(local.URL, "http://")
	rec := inspect.NewRecorder(target, 10)
	tun := open(t, addr, client.Options{LocalAddr: target, Recorder: rec})
	if tun.URL != "http://"+host {
		t.Fatalf("unexpected url %s", tun.URL)
	}
	for i := 0; i < 3; i++ {
		resp, err := hc.Post("http://"+host+"/path?x=1", "text/plain", strings.NewReader("body"))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "hello /path body" {
			t.Fatalf("got %q", b)
		}
		if h := resp.Header.Get("X-Host"); h != host {
			t.Fatalf("host header not preserved: %q", h)
		}
	}
	entries := rec.List()
	if len(entries) != 3 || entries[0].Path != "/path?x=1" || entries[0].ReqBody != "body" || entries[0].Status != 200 || entries[0].RespBody != "hello /path body" {
		t.Fatalf("recorder: %+v", entries)
	}
	// Replay through the inspector API.
	ih := httptest.NewServer(rec.Handler(client.LocalProxy(target, nil)))
	defer ih.Close()
	resp, err := http.Post(ih.URL+"/api/requests/"+entries[0].ID+"/replay", "", nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("replay: %v %v", err, resp)
	}
	resp.Body.Close()
	if l := rec.List(); len(l) != 4 || !l[0].Replay || l[0].RespBody != "hello /path body" {
		t.Fatalf("replay not recorded: %+v", l[0])
	}

	// Only one tunnel per URL.
	_, err = client.Connect(context.Background(), client.Options{Server: "http://" + addr, LocalAddr: "x:1"})
	if err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("expected in-use error, got %v", err)
	}

	tun.Close()
	time.Sleep(100 * time.Millisecond)
	resp, err = hc.Get("http://" + host + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after close, got %d", resp.StatusCode)
	}
	// The URL is free again.
	open(t, addr, client.Options{LocalAddr: target})
}

func TestToken(t *testing.T) {
	addr, _ := edge(t, "secret")
	_, err := client.Connect(context.Background(), client.Options{Server: "http://" + addr, LocalAddr: "x:1", Token: "wrong"})
	if err == nil || !strings.Contains(err.Error(), "invalid auth token") {
		t.Fatalf("expected auth error, got %v", err)
	}
	open(t, addr, client.Options{LocalAddr: "x:1", Token: "secret"})
}

func TestLocalServiceDown(t *testing.T) {
	addr, hc := edge(t, "")
	open(t, addr, client.Options{LocalAddr: "127.0.0.1:1"})
	resp, err := hc.Get("http://" + host + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", resp.StatusCode)
	}
}

func TestWebSocketUpgrade(t *testing.T) {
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
				io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
				io.Copy(c, br)
			}(c)
		}
	}()
	addr, _ := edge(t, "")
	open(t, addr, client.Options{LocalAddr: ln.Addr().String(), Recorder: inspect.NewRecorder(ln.Addr().String(), 10)})

	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "GET /ws HTTP/1.1\r\nHost: "+host+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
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

func TestOpenCloseHooks(t *testing.T) {
	opened, closed := make(chan server.TunnelInfo, 1), make(chan server.TunnelInfo, 1)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	h := server.New(server.Config{ControlHost: host, Authorizer: server.SingleHost{Host: host}, PublicScheme: "http",
		OnOpen: func(ti server.TunnelInfo) { opened <- ti }, OnClose: func(ti server.TunnelInfo) { closed <- ti }})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.Host = host; h.ServeHTTP(w, r) })}
	go srv.Serve(ln)
	defer srv.Close()
	tun := open(t, ln.Addr().String(), client.Options{LocalAddr: "127.0.0.1:1"})
	select {
	case ti := <-opened:
		if ti.Host != host || ti.ID == "" {
			t.Fatalf("opened: %+v", ti)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("OnOpen not called")
	}
	tun.Close()
	select {
	case ti := <-closed:
		if ti.Host != host {
			t.Fatalf("closed: %+v", ti)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("OnClose not called")
	}
}

func TestForwardedHeaders(t *testing.T) {
	var got http.Header
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
	}))
	defer local.Close()
	addr, hc := edge(t, "")
	open(t, addr, client.Options{LocalAddr: strings.TrimPrefix(local.URL, "http://")})
	req, _ := http.NewRequest("GET", "http://"+host+"/", nil)
	req.Header.Set("Accept-Encoding", "") // send none
	hc.Transport.(*http.Transport).DisableCompression = true
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got.Get("X-Forwarded-Proto") != "http" || got.Get("X-Forwarded-Host") != host || !strings.HasPrefix(got.Get("X-Forwarded-For"), "127.0.0.1") {
		t.Fatalf("forwarded headers missing: %v", got)
	}
	if ae := got.Get("Accept-Encoding"); ae != "" {
		t.Fatalf("proxy added Accept-Encoding %q", ae)
	}
}

func TestNotFoundPage(t *testing.T) {
	_, hc := edge(t, "")
	req, _ := http.NewRequest("GET", "http://"+host+"/", nil)
	req.Header.Set("Accept", "text/html")
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 404 || !strings.Contains(string(b), "No tunnel is running here") || !strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("got %d %s", resp.StatusCode, b)
	}
	resp, _ = hc.Get("http://" + host + "/")
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.HasPrefix(string(b), "Tunnelcove: No tunnel is running here. Nothing is connected to") {
		t.Fatalf("plain: %q", b)
	}
}
