package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestStyle(t *testing.T) {
	off := style{}
	if got := off.requestLine("12:55:32", "GET", 200, 22, "/"); got != "12:55:32  GET    200      22ms  /" {
		t.Fatalf("plain: %q", got)
	}
	on := style{on: true}
	if l := on.requestLine("12:55:32", "POST", 503, 6200, "/x"); !strings.Contains(l, "\x1b[31m503") || !strings.Contains(l, "\x1b[31m  6200ms") {
		t.Fatalf("colours: %q", l)
	}
	t.Setenv("TUNNELCOVE_COLOR", "")
	t.Setenv("NO_COLOR", "1")
	if newStyle(os.Stdout).on {
		t.Fatal("NO_COLOR must turn colours off")
	}
	if humanDur(90*time.Minute) != "1h30m" || humanDur(time.Hour) != "1h" || humanDur(5*time.Minute) != "5m" {
		t.Fatal("humanDur")
	}
}

// TestPreview prints sample output; run with TUNNELCOVE_PREVIEW=1 -v.
func TestPreview(t *testing.T) {
	if os.Getenv("TUNNELCOVE_PREVIEW") == "" {
		t.Skip()
	}
	st := style{on: true, truecolor: true}
	fmt.Printf("\n%s %s\n\n", st.coral("Tunnelcove"), st.dim("v0.1.2"))
	fmt.Printf("%s%s\n", st.label("Account"), "miquel@example.com  "+st.dim("·")+"  Free plan")
	fmt.Printf("%s%s  %s  %s\n", st.label("Forwarding"), st.link("https://witty-fox-7928.connectedwith.tunnelcove.dev"), st.dim("->"), "http://localhost:3000")
	fmt.Printf("%s%s\n", st.label("Inspector"), "http://127.0.0.1:4040")
	fmt.Printf("%s%s %s\n", st.label("Session"), "ends at "+st.bold("13:55")+" (in 1h)", st.dim("then reconnects with a new URL"))
	fmt.Printf("%s%s\n\n", st.label("Note"), "Free plan: sessions last 1 hour. Pro has no session limit, reserved names and custom domains: https://tunnelcove.com/#pricing")
	fmt.Println(st.dim("Requests"))
	for _, r := range []struct {
		m    string
		s    int
		ms   int64
		path string
	}{{"GET", 200, 22, "/"}, {"GET", 200, 2, "/favicon.ico"}, {"POST", 200, 37, "/webhooks/stripe"}, {"GET", 304, 3, "/assets/app.css"}, {"GET", 404, 4, "/missing"}, {"POST", 500, 1840, "/api/orders"}, {"DELETE", 204, 9, "/api/cart/3"}} {
		fmt.Println(st.requestLine("12:55:32", r.m, r.s, r.ms, r.path))
	}
	fmt.Println(st.dim("12:58:10") + "  " + st.yellow("!") + " tunnel dropped, reconnecting" + st.dim(" (tunnel closed: EOF)"))
}
