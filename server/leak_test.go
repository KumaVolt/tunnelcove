package server_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/KumaVolt/tunnelcove/client"
	"github.com/KumaVolt/tunnelcove/inspect"
)

// Tunnels that come and go, each serving some requests, must not leave
// goroutines behind on the edge or the client.
func TestNoGoroutineLeakAcrossTunnels(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte("ok"))
	}))
	defer local.Close()
	addr, hc := edge(t, "")
	target := strings.TrimPrefix(local.URL, "http://")
	cycle := func() {
		ctx, cancel := context.WithCancel(context.Background())
		tun, err := client.Connect(ctx, client.Options{Server: "http://" + addr, LocalAddr: target, Recorder: inspect.NewRecorder(target, 10)})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { tun.Serve(ctx); close(done) }()
		for i := 0; i < 5; i++ {
			resp, err := hc.Post("http://"+host+"/", "text/plain", strings.NewReader(strings.Repeat("x", 100000)))
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		cancel()
		<-done
		for i := 0; i < 100; i++ { // wait until the edge released the host
			resp, err := hc.Get("http://" + host + "/")
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusNotFound {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	cycle()
	hc.CloseIdleConnections()
	time.Sleep(200 * time.Millisecond)
	before := runtime.NumGoroutine()
	for i := 0; i < 30; i++ {
		cycle()
	}
	hc.CloseIdleConnections()
	var after int
	for i := 0; i < 50; i++ {
		time.Sleep(50 * time.Millisecond)
		if after = runtime.NumGoroutine(); after <= before+3 {
			return
		}
	}
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	t.Fatalf("goroutines grew from %d to %d after 30 tunnels\n%s", before, after, buf[:n])
}
