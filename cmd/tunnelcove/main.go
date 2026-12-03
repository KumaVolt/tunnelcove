// Command tunnelcove exposes local services through a tunnelcove edge server, and runs that server.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/caddyserver/certmagic"

	"github.com/KumaVolt/tunnelcove/client"
	"github.com/KumaVolt/tunnelcove/inspect"
	"github.com/KumaVolt/tunnelcove/server"
)

var version = "dev"

const defaultServer = "https://tunnelcove.dev"

const usage = `tunnelcove - expose local servers to the internet

Usage:
  tunnelcove login                           sign in with your browser
  tunnelcove login <token>                   save an auth token (servers, CI)
  tunnelcove logout                          remove the saved token
  tunnelcove http <port|host:port> [flags]   start an HTTP tunnel
  tunnelcove server --domain <host> [flags]  self-host: serve one tunnel on your own domain
  tunnelcove version

Run "tunnelcove <command> -h" for flags.
`

const httpUsage = `Usage: tunnelcove http <port|host:port> [flags]

Start an HTTP tunnel to a local port. Flags can go before or after the port.

Examples:
  tunnelcove http 3000                              random HTTPS URL
  tunnelcove http 3000 --subdomain acme             a reserved name (Pro): https://acme.tunnelcove.dev
  tunnelcove http 3000 --hostname dev.example.com   a verified custom domain (Pro)
  tunnelcove http 192.168.1.20:8080                 a service on another machine in your network

Flags:
  --subdomain <name>    use one of your reserved names
  --hostname <host>     use one of your verified custom domains
  --inspect <addr|off>  request inspector address (default 127.0.0.1:4040, env TUNNELCOVE_INSPECT)
  --token <token>       auth token (default: the one saved by "tunnelcove login", env TUNNELCOVE_TOKEN)
  --server <url>        edge server (default https://tunnelcove.dev, env TUNNELCOVE_SERVER)
  --insecure            skip TLS verification of the edge server (self-signed setups)
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client.Version = version

	var err error
	switch os.Args[1] {
	case "login":
		err = runLogin(os.Args[2:])
	case "logout":
		err = runLogout()
	case "http":
		err = runHTTP(ctx, os.Args[2:])
	case "server":
		err = runServer(ctx, os.Args[2:])
	case "version", "--version", "-v":
		fmt.Println("tunnelcove", version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func runHTTP(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("http", flag.ExitOnError)
	srv := fs.String("server", env("TUNNELCOVE_SERVER", defaultServer), "")
	token := fs.String("token", env("TUNNELCOVE_TOKEN", savedToken()), "")
	sub := fs.String("subdomain", "", "")
	hostname := fs.String("hostname", "", "")
	inspectAddr := fs.String("inspect", env("TUNNELCOVE_INSPECT", "127.0.0.1:4040"), "")
	insecure := fs.Bool("insecure", false, "")
	fs.Usage = func() { fmt.Fprint(os.Stderr, httpUsage) }
	// Allow "tunnelcove http 3000 --subdomain x" as well as flags first.
	var target string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		target, args = args[0], args[1:]
	}
	_ = fs.Parse(args)
	if target == "" {
		target = fs.Arg(0)
	}
	if target == "" {
		return errors.New("usage: tunnelcove http <port|host:port>")
	}
	if !strings.Contains(target, ":") {
		target = "localhost:" + target
	}
	if *token == "" && *srv == defaultServer {
		if !interactive() {
			return errors.New("not signed in: run tunnelcove login (or set TUNNELCOVE_TOKEN)")
		}
		fmt.Print("You're not signed in to Tunnelcove. Sign in with your browser now? [Y/n] ")
		var ans string
		_, _ = fmt.Scanln(&ans)
		if a := strings.ToLower(strings.TrimSpace(ans)); a != "" && a != "y" && a != "yes" {
			return errors.New("not signed in: run tunnelcove login")
		}
		if err := browserLogin(*srv); err != nil {
			return err
		}
		*token = savedToken()
	}
	st, est := newStyle(os.Stdout), newStyle(os.Stderr)
	log := slog.New(&tidyHandler{w: os.Stderr, st: est})
	if c, err := net.DialTimeout("tcp", target, 2*time.Second); err != nil {
		fmt.Fprintf(os.Stderr, "  %s Nothing is listening on %s yet. Visitors will see an error page until your app starts.\n", est.yellow("!"), est.bold(target))
	} else {
		c.Close()
	}
	// Who is signed in, shown in the header (hosted service only, best effort).
	acctLine := ""
	if *srv == defaultServer && *token != "" {
		if a, err := whoamiTimeout(*srv, *token, 3*time.Second); err == nil && a != nil {
			acctLine = a.Email + "  " + st.dim("·") + "  " + planName(a.Plan)
		}
	}

	rec := inspect.NewRecorder(target, 500)
	rec.OnEntry = func(e *inspect.Entry) {
		fmt.Println(st.requestLine(e.StartedAt.Local().Format("15:04:05"), e.Method, e.Status, e.DurationMS, e.Path))
	}
	inspectorURL := ""
	if *inspectAddr == "off" {
		// Nobody can look at bodies without the inspector: don't keep them.
		rec.BodyBudget = 0
	} else {
		ln, err := listenNear(*inspectAddr)
		if err != nil {
			log.Warn("inspector disabled", "err", err)
			rec.BodyBudget = 0
		} else {
			inspectorURL = "http://" + ln.Addr().String()
			hs := &http.Server{Handler: rec.Handler(client.LocalProxy(target, log)), ReadHeaderTimeout: 10 * time.Second}
			go func() { _ = hs.Serve(ln) }()
			defer hs.Close()
		}
	}
	return client.Run(ctx, client.Options{
		Server: *srv, Token: *token, Subdomain: *sub, Hostname: *hostname, LocalAddr: target,
		InsecureSkipVerify: *insecure, Recorder: rec, Logger: log,
		OnTunnel: func(t *client.Tunnel) {
			if t.ExpiresIn > 0 {
				end := time.Now().Add(t.ExpiresIn).Local().Format("15:04")
				fmt.Printf("%s%s %s\n", st.label("Session"), "ends at "+st.bold(end)+" (in "+humanDur(t.ExpiresIn)+")", st.dim("then reconnects with a new URL"))
			}
			if t.Notice != "" {
				fmt.Printf("%s%s\n", st.label("Note"), t.Notice)
			}
			fmt.Println()
			fmt.Println(st.dim("Requests"))
		},
	}, func(url string) {
		rec.SetPublicURL(url)
		fmt.Printf("\n%s %s\n\n", st.coral("Tunnelcove"), st.dim(version))
		if acctLine != "" {
			fmt.Printf("%s%s\n", st.label("Account"), acctLine)
		}
		fmt.Printf("%s%s  %s  %s\n", st.label("Forwarding"), st.link(url), st.dim("->"), "http://"+target)
		if inspectorURL != "" {
			fmt.Printf("%s%s\n", st.label("Inspector"), inspectorURL)
		}
	})
}

// humanDur prints 1h, 45m or 1h30m.
func humanDur(d time.Duration) string {
	d = d.Round(time.Minute)
	h, m := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h > 0 && m > 0:
		return fmt.Sprintf("%dh%dm", h, m)
	case h > 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dm", m)
}

func planName(p string) string {
	if p == "" {
		return ""
	}
	return strings.ToUpper(p[:1]) + p[1:] + " plan"
}

// listenNear listens on addr, or on the next free port if it is taken.
func listenNear(addr string) (net.Listener, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, err
	}
	for i := 0; i < 20; i++ {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port+i)))
		if err == nil {
			return ln, nil
		}
	}
	return nil, fmt.Errorf("no free port near %s", addr)
}

func runServer(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("server", flag.ExitOnError)
	domain := fs.String("domain", os.Getenv("TUNNELCOVE_DOMAIN"), "hostname the tunnel is served on, e.g. dev.example.com (env TUNNELCOVE_DOMAIN)")
	token := fs.String("token", os.Getenv("TUNNELCOVE_TOKEN"), "token clients must send; empty = anyone can connect (env TUNNELCOVE_TOKEN)")
	tlsMode := fs.String("tls", env("TUNNELCOVE_TLS", "auto"), `"auto" (Let's Encrypt on :443, needs ports 80 and 443) or "off" (plain HTTP on --listen, for use behind a reverse proxy)`)
	listen := fs.String("listen", env("TUNNELCOVE_LISTEN", ":8080"), "listen address when --tls off")
	email := fs.String("acme-email", os.Getenv("TUNNELCOVE_ACME_EMAIL"), "email for Let's Encrypt (optional)")
	dataDir := fs.String("data", env("TUNNELCOVE_DATA", "./data"), "directory for certificates")
	_ = fs.Parse(args)
	if *domain == "" {
		return errors.New("--domain is required, e.g. --domain dev.example.com (point its DNS A record at this server)")
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if *token == "" {
		log.Warn("no --token set: anyone who knows the domain can take over the tunnel")
	}
	auth := server.SingleHost{Host: *domain, Token: *token}

	switch *tlsMode {
	case "off":
		scheme := env("TUNNELCOVE_PUBLIC_SCHEME", "https")
		h := server.New(server.Config{ControlHost: *domain, Authorizer: auth, PublicScheme: scheme, PublicPort: os.Getenv("TUNNELCOVE_PUBLIC_PORT"), Logger: log, TrustProxyHeaders: true})
		hs := &http.Server{Addr: *listen, Handler: h, ReadHeaderTimeout: 15 * time.Second}
		log.Info("tunnelcove server listening (plain HTTP, put a TLS proxy in front)", "addr", *listen, "domain", *domain)
		return serve(ctx, hs, hs.ListenAndServe)
	case "auto":
		certmagic.Default.Storage = &certmagic.FileStorage{Path: *dataDir + "/certs"}
		certmagic.DefaultACME.Agreed = true
		certmagic.DefaultACME.Email = *email
		cm := certmagic.NewDefault()
		acme := certmagic.NewACMEIssuer(cm, certmagic.DefaultACME)
		redirect := &http.Server{Addr: ":80", ReadHeaderTimeout: 15 * time.Second, Handler: acme.HTTPChallengeHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://"+r.Host+r.URL.RequestURI(), http.StatusMovedPermanently)
		}))}
		go func() {
			if err := redirect.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("port 80", "err", err)
			}
		}()
		defer redirect.Close()
		if err := cm.ManageSync(ctx, []string{*domain}); err != nil {
			return fmt.Errorf("obtaining certificate for %s: %w", *domain, err)
		}
		tlsCfg := cm.TLSConfig()
		tlsCfg.NextProtos = []string{"http/1.1", "acme-tls/1"} // tunnel connections need HTTP/1.1 upgrades
		h := server.New(server.Config{ControlHost: *domain, Authorizer: auth, PublicScheme: "https", Logger: log})
		hs := &http.Server{Handler: h, ReadHeaderTimeout: 15 * time.Second}
		log.Info("tunnelcove server listening", "addr", ":443", "url", "https://"+*domain)
		return serve(ctx, hs, func() error {
			ln, err := tls.Listen("tcp", ":443", tlsCfg)
			if err != nil {
				return err
			}
			return hs.Serve(ln)
		})
	default:
		return fmt.Errorf("unknown --tls mode %q", *tlsMode)
	}
}

func serve(ctx context.Context, hs *http.Server, start func() error) error {
	errc := make(chan error, 1)
	go func() { errc <- start() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
		return nil
	}
}
