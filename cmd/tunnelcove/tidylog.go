package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// tidyHandler prints warnings as short lines that fit in with the request log,
// e.g. "15:04:05  ! tunnel dropped, reconnecting (tunnel closed: EOF)".
type tidyHandler struct {
	w     io.Writer
	st    style
	mu    sync.Mutex
	attrs []slog.Attr
}

func (h *tidyHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }

func (h *tidyHandler) Handle(_ context.Context, r slog.Record) error {
	var parts []string
	add := func(a slog.Attr) bool {
		parts = append(parts, fmt.Sprint(a.Value.Any()))
		return true
	}
	for _, a := range h.attrs {
		add(a)
	}
	r.Attrs(add)
	line := h.st.dim(time.Now().Format("15:04:05")) + "  " + h.st.yellow("!") + " " + r.Message
	if len(parts) > 0 {
		line += h.st.dim(" (" + strings.Join(parts, ", ") + ")")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := fmt.Fprintln(h.w, line)
	return err
}

func (h *tidyHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return &tidyHandler{w: h.w, st: h.st, attrs: append(append([]slog.Attr{}, h.attrs...), as...)}
}

func (h *tidyHandler) WithGroup(string) slog.Handler { return h }
