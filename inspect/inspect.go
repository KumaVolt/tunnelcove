// Package inspect records HTTP traffic passing through a tunnel and serves a
// local web UI and JSON API to browse and replay it.
package inspect

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// MaxBody is the most body bytes kept per request or response.
const MaxBody = 1 << 20

// Entry is one recorded request/response exchange.
type Entry struct {
	ID         string      `json:"id"`
	StartedAt  time.Time   `json:"started_at"`
	DurationMS int64       `json:"duration_ms"`
	Method     string      `json:"method"`
	Path       string      `json:"path"`
	Host       string      `json:"host"`
	RemoteAddr string      `json:"remote_addr"`
	ReqHeader  http.Header `json:"request_headers"`
	ReqBody    string      `json:"request_body"`
	ReqTrunc   bool        `json:"request_body_truncated,omitempty"`
	Status     int         `json:"status"`
	RespHeader http.Header `json:"response_headers"`
	RespBody   string      `json:"response_body"`
	RespTrunc  bool        `json:"response_body_truncated,omitempty"`
	Replay     bool        `json:"replay,omitempty"`
}

// Recorder keeps the most recent entries in memory.
type Recorder struct {
	mu      sync.RWMutex
	entries []*Entry
	limit   int
	// Target is the local address requests are replayed against.
	Target string
	// PublicURL is shown in the inspector header.
	PublicURL string
	// OnEntry, if set, is called after every recorded exchange (for CLI logs).
	OnEntry func(*Entry)
}

// SetPublicURL updates the URL shown in the inspector.
func (r *Recorder) SetPublicURL(u string) {
	r.mu.Lock()
	r.PublicURL = u
	r.mu.Unlock()
}

func NewRecorder(target string, limit int) *Recorder {
	if limit <= 0 {
		limit = 200
	}
	return &Recorder{Target: target, limit: limit}
}

func (r *Recorder) add(e *Entry) {
	r.mu.Lock()
	r.entries = append(r.entries, e)
	if len(r.entries) > r.limit {
		r.entries = r.entries[len(r.entries)-r.limit:]
	}
	r.mu.Unlock()
	if r.OnEntry != nil {
		r.OnEntry(e)
	}
}

// Clear removes all recorded entries.
func (r *Recorder) Clear() {
	r.mu.Lock()
	r.entries = nil
	r.mu.Unlock()
}

// List returns entries newest first.
func (r *Recorder) List() []*Entry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Entry, len(r.entries))
	for i, e := range r.entries {
		out[len(r.entries)-1-i] = e
	}
	return out
}

func (r *Recorder) Get(id string) *Entry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, e := range r.entries {
		if e.ID == id {
			return e
		}
	}
	return nil
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type capBuf struct {
	bytes.Buffer
	trunc bool
}

func (c *capBuf) Write(p []byte) (int, error) {
	if room := MaxBody - c.Len(); room > 0 {
		if len(p) > room {
			c.Buffer.Write(p[:room])
			c.trunc = true
		} else {
			c.Buffer.Write(p)
		}
	} else if len(p) > 0 {
		c.trunc = true
	}
	return len(p), nil
}

type teeBody struct {
	io.ReadCloser
	buf *capBuf
}

func (t teeBody) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	t.buf.Write(p[:n])
	return n, err
}

type respRecorder struct {
	http.ResponseWriter
	status int
	buf    capBuf
}

func (w *respRecorder) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *respRecorder) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	w.buf.Write(p)
	return w.ResponseWriter.Write(p)
}

// Unwrap lets http.ResponseController reach Flush and Hijack (WebSockets).
func (w *respRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Middleware records every exchange handled by next.
func (r *Recorder) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		e := &Entry{ID: newID(), StartedAt: time.Now().UTC(), Method: req.Method, Path: req.URL.RequestURI(), Host: req.Host,
			RemoteAddr: req.Header.Get("X-Forwarded-For"), ReqHeader: req.Header.Clone(), Replay: req.Header.Get("X-Tunnelcove-Replay") != ""}
		var reqBuf capBuf
		if req.Body != nil {
			req.Body = teeBody{ReadCloser: req.Body, buf: &reqBuf}
		}
		rw := &respRecorder{ResponseWriter: w}
		next.ServeHTTP(rw, req)
		e.DurationMS = time.Since(e.StartedAt).Milliseconds()
		e.Status = rw.status
		e.RespHeader = w.Header().Clone()
		e.ReqBody, e.ReqTrunc = reqBuf.String(), reqBuf.trunc
		e.RespBody, e.RespTrunc = rw.buf.String(), rw.buf.trunc
		r.add(e)
	})
}

// Replay re-sends a recorded request to the local target and returns the new entry.
func (r *Recorder) Replay(id string, through http.Handler) (*Entry, bool) {
	e := r.Get(id)
	if e == nil {
		return nil, false
	}
	req, err := http.NewRequest(e.Method, "http://"+r.Target+e.Path, strings.NewReader(e.ReqBody))
	if err != nil {
		return nil, false
	}
	req.Header = e.ReqHeader.Clone()
	req.Header.Set("X-Tunnelcove-Replay", e.ID)
	req.Host = e.Host
	req.RequestURI = ""
	rec := &bufferRW{h: http.Header{}}
	r.Middleware(through).ServeHTTP(rec, req)
	return r.List()[0], true
}

type bufferRW struct {
	h    http.Header
	code int
	b    bytes.Buffer
}

func (b *bufferRW) Header() http.Header         { return b.h }
func (b *bufferRW) WriteHeader(c int)           { b.code = c }
func (b *bufferRW) Write(p []byte) (int, error) { return b.b.Write(p) }

//go:embed ui.html
var uiHTML []byte

// Handler serves the inspector UI and JSON API. through is the handler used to
// replay requests (the same proxy that serves tunnel traffic).
func (r *Recorder) Handler(through http.Handler) http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(uiHTML)
	})
	m.HandleFunc("GET /api/info", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		r.mu.RLock()
		u := r.PublicURL
		r.mu.RUnlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"public_url": u, "local_addr": r.Target})
	})
	m.HandleFunc("DELETE /api/requests", func(w http.ResponseWriter, _ *http.Request) {
		r.Clear()
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("GET /api/requests", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"requests": r.List()})
	})
	m.HandleFunc("GET /api/requests/{id}", func(w http.ResponseWriter, req *http.Request) {
		e := r.Get(req.PathValue("id"))
		if e == nil {
			http.Error(w, "not found", 404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(e)
	})
	m.HandleFunc("POST /api/requests/{id}/replay", func(w http.ResponseWriter, req *http.Request) {
		e, ok := r.Replay(req.PathValue("id"), through)
		if !ok {
			http.Error(w, "not found", 404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(e)
	})
	return m
}
