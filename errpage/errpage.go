// Package errpage writes the small pages Tunnelcove itself serves on tunnel
// URLs (no tunnel running, nothing answering): branded HTML for browsers and
// one line of plain text for everything else (curl, webhooks, APIs).
package errpage

import (
	"html/template"
	"net/http"
	"strings"
)

// Logo is the Tunnelcove mark as inline SVG.
const Logo = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 48 48" width="40" height="40" aria-hidden="true"><rect width="48" height="48" rx="11" fill="#ff5a3c"/><path d="M12 39V24.5a12 12 0 0 1 24 0V39" fill="none" stroke="#0d1b2a" stroke-width="5" stroke-linecap="round"/><path d="M18 33c2-2.3 4-2.3 6 0s4 2.3 6 0" fill="none" stroke="#fff7f2" stroke-width="3.6" stroke-linecap="round"/></svg>`

// Style is the shared stylesheet (Harbor Coral) for pages served on tunnel URLs.
const Style = `:root{--bg:#fffbf8;--fg:#0d1b2a;--muted:#4b5a6b;--line:#ebe3dc;--card:#fff;--accent:#ff5a3c;--ink:#1b0904;--link:#c93a20;--code:#f6efe9}
@media (prefers-color-scheme:dark){:root{--bg:#0a1520;--fg:#eef2f6;--muted:#9eafc1;--line:#1d2e41;--card:#0f1e2e;--accent:#ff6a4d;--link:#ff8a6e;--code:#0c1a28}}
*{box-sizing:border-box}body{margin:0;min-height:100vh;display:grid;place-items:center;background:var(--bg);color:var(--fg);font:16px/1.55 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;padding:16px}
.card{width:100%;max-width:540px;background:var(--card);border:1px solid var(--line);border-radius:16px;padding:28px}
.brand{display:flex;align-items:center;gap:10px;font-weight:700;margin-bottom:18px;color:var(--fg);text-decoration:none}
h1{font-size:21px;line-height:1.3;margin:0 0 12px}p{margin:0 0 12px;color:var(--muted)}
code{font:14px ui-monospace,SFMono-Regular,Menlo,monospace;background:var(--code);padding:1px 5px;border-radius:5px;color:var(--fg);overflow-wrap:anywhere}
a{color:var(--link)}button{font:inherit;font-weight:650;background:var(--accent);color:var(--ink);border:0;border-radius:10px;padding:11px 20px;cursor:pointer;margin-top:6px}
.small{font-size:14px;margin-top:20px}`

var tmpl = template.Must(template.New("p").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex"><title>{{.Title}} · Tunnelcove</title><style>{{.Style}}</style></head>
<body><main class="card"><a class="brand" href="https://tunnelcove.com" rel="noopener">{{.Logo}}<span>Tunnelcove</span></a>
<h1>{{.Title}}</h1>{{range .Lines}}<p>{{.}}</p>{{end}}
<p class="small"><a href="https://tunnelcove.com/docs" rel="noopener">Tunnelcove docs</a></p></main></body></html>`))

// Write answers with status: an HTML page when the client is a browser asking
// for HTML, otherwise "Tunnelcove: <title>. <lines>" as plain text.
func Write(w http.ResponseWriter, r *http.Request, status int, title string, lines ...template.HTML) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	if r == nil || !strings.Contains(r.Header.Get("Accept"), "text/html") {
		var b strings.Builder
		b.WriteString("Tunnelcove: " + title)
		for _, l := range lines {
			b.WriteString(". " + stripTags(string(l)))
		}
		http.Error(w, b.String(), status)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = tmpl.Execute(w, map[string]any{"Title": title, "Lines": lines, "Style": template.CSS(Style), "Logo": template.HTML(Logo)})
}

// Code wraps s in <code>, escaped.
func Code(s string) template.HTML {
	return template.HTML("<code>" + template.HTMLEscapeString(s) + "</code>")
}

// Text escapes s for use as a line.
func Text(s string) template.HTML { return template.HTML(template.HTMLEscapeString(s)) }

func stripTags(s string) string {
	var b strings.Builder
	in := false
	for _, c := range s {
		switch {
		case c == '<':
			in = true
		case c == '>':
			in = false
		case !in:
			b.WriteRune(c)
		}
	}
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&", "&#34;", `"`, "&#39;", "'").Replace(b.String())
}
