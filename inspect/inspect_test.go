package inspect

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func echo() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(w, r.Body)
	})
}

func send(h http.Handler, body string) {
	req := httptest.NewRequest("POST", "/up", strings.NewReader(body))
	h.ServeHTTP(httptest.NewRecorder(), req)
}

func TestBodyBudgetDropsOldestBodies(t *testing.T) {
	r := NewRecorder("x:1", 100)
	r.BodyBudget = 3 * MaxBody
	h := r.Middleware(echo())
	big := strings.Repeat("a", MaxBody+500)
	for i := 0; i < 5; i++ {
		send(h, big)
	}
	l := r.List() // newest first
	if len(l) != 5 {
		t.Fatalf("got %d entries", len(l))
	}
	// Each entry keeps 2 MB (request + response), so only the newest fits.
	if l[0].BodiesDropped || len(l[0].ReqBody) != MaxBody || !l[0].ReqTrunc {
		t.Fatalf("newest entry lost its body: dropped=%v len=%d", l[0].BodiesDropped, len(l[0].ReqBody))
	}
	for _, e := range l[1:] {
		if !e.BodiesDropped || e.ReqBody != "" || e.RespBody != "" {
			t.Fatalf("old entry kept its body")
		}
	}
	if r.bodyBytes > r.BodyBudget {
		t.Fatalf("over budget: %d", r.bodyBytes)
	}
}

func TestEntryLimitReleasesBodies(t *testing.T) {
	r := NewRecorder("x:1", 3)
	h := r.Middleware(echo())
	for i := 0; i < 10; i++ {
		send(h, "hello")
	}
	if n := len(r.List()); n != 3 {
		t.Fatalf("got %d entries", n)
	}
	if r.bodyBytes != 3*10 {
		t.Fatalf("body accounting off: %d", r.bodyBytes)
	}
}

func TestNoBodiesWhenBudgetZero(t *testing.T) {
	r := NewRecorder("x:1", 10)
	r.BodyBudget = 0
	send(r.Middleware(echo()), "secret")
	e := r.List()[0]
	if e.ReqBody != "" || e.RespBody != "" || e.Status != 200 {
		t.Fatalf("unexpected entry %+v", e)
	}
}

func TestListIsSummaryWithETag(t *testing.T) {
	r := NewRecorder("x:1", 10)
	send(r.Middleware(echo()), "body")
	srv := httptest.NewServer(r.Handler(echo()))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/requests")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(b), "request_body") || !strings.Contains(string(b), `"path":"/up"`) {
		t.Fatalf("list should be summaries: %s", b)
	}
	etag := resp.Header.Get("ETag")
	req, _ := http.NewRequest("GET", srv.URL+"/api/requests", nil)
	req.Header.Set("If-None-Match", etag)
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("want 304, got %d", resp.StatusCode)
	}
	send(r.Middleware(echo()), "more")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("want 200 after a new request, got %d", resp.StatusCode)
	}
}
