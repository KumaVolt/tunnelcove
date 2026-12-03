package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"
)

// style colours terminal output in Tunnelcove's Harbor Coral look. Colours
// are off when NO_COLOR is set, TERM is "dumb", or output isn't a terminal;
// TUNNELCOVE_COLOR=1 (or FORCE_COLOR) turns them on regardless.
//
// Only the brand coral is a fixed colour (it reads on light and dark
// backgrounds alike); everything else uses bold, dim and the terminal's own
// green/cyan/yellow/red, which each theme already tunes for contrast.
type style struct {
	on        bool
	truecolor bool
}

func newStyle(f *os.File) style {
	if v := os.Getenv("TUNNELCOVE_COLOR"); v != "" {
		return style{on: v != "0", truecolor: true}
	}
	if os.Getenv("FORCE_COLOR") != "" {
		return style{on: true, truecolor: true}
	}
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return style{}
	}
	if fi, err := f.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return style{}
	}
	if runtime.GOOS == "windows" && os.Getenv("WT_SESSION") == "" && os.Getenv("TERM_PROGRAM") == "" {
		return style{} // classic console: no ANSI unless the terminal says so
	}
	ct := strings.ToLower(os.Getenv("COLORTERM"))
	return style{on: true, truecolor: ct == "truecolor" || ct == "24bit" || os.Getenv("TERM_PROGRAM") == "iTerm.app" || os.Getenv("TERM_PROGRAM") == "Apple_Terminal" || os.Getenv("WT_SESSION") != ""}
}

func (s style) wrap(code, text string) string {
	if !s.on || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (s style) coral(t string) string {
	if s.truecolor {
		return s.wrap("1;38;2;255;90;60", t)
	}
	return s.wrap("1;38;5;203", t)
}
func (s style) bold(t string) string   { return s.wrap("1", t) }
func (s style) dim(t string) string    { return s.wrap("2", t) }
func (s style) link(t string) string   { return s.wrap("1;4", t) }
func (s style) green(t string) string  { return s.wrap("32", t) }
func (s style) cyan(t string) string   { return s.wrap("36", t) }
func (s style) yellow(t string) string { return s.wrap("33", t) }
func (s style) red(t string) string    { return s.wrap("31", t) }
func (s style) blue(t string) string   { return s.wrap("34", t) }
func (s style) magenta(t string) string {
	return s.wrap("35", t)
}

// label is a dimmed, aligned field name: "  Forwarding   ".
func (s style) label(name string) string { return "  " + s.dim(fmt.Sprintf("%-13s", name)) }

func (s style) status(code int) string {
	t := fmt.Sprintf("%-3d", code)
	switch {
	case code >= 500:
		return s.red(t)
	case code >= 400:
		return s.yellow(t)
	case code >= 300:
		return s.cyan(t)
	case code >= 200:
		return s.green(t)
	}
	return t
}

func (s style) method(m string) string {
	t := fmt.Sprintf("%-6s", m)
	switch m {
	case "GET", "HEAD":
		return s.blue(t)
	case "POST", "PUT", "PATCH":
		return s.magenta(t)
	case "DELETE":
		return s.red(t)
	}
	return t
}

// duration highlights slow responses: over 1 s yellow, over 5 s red.
func (s style) duration(ms int64) string {
	t := fmt.Sprintf("%6dms", ms)
	switch {
	case ms >= 5000:
		return s.red(t)
	case ms >= 1000:
		return s.yellow(t)
	}
	return s.dim(t)
}

// requestLine formats one line of the request log.
func (s style) requestLine(clock, method string, status int, ms int64, path string) string {
	return fmt.Sprintf("%s  %s %s  %s  %s", s.dim(clock), s.method(method), s.status(status), s.duration(ms), path)
}
