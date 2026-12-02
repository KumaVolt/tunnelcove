// Command tunnelcove exposes local services through a tunnelcove edge server, and runs that server.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/libdns/cloudflare"

	"github.com/KumaVolt/tunnelcove/internal/client"
	"github.com/KumaVolt/tunnelcove/internal/server"
)

var version = "dev"

const defaultServer = "https://tunnelcove.dev"

const usage = `tunnelcove - expose local servers to the internet

Usage:
  tunnelcove http <port|host:port> [flags]   start an HTTP tunnel
  tunnelcove server [flags]                  run an edge server (self-hosting)
  tunnelcove version

Run "tunnelcove <command> -h" for flags.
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
	srv := fs.String("server", env("TUNNELCOVE_SERVER", defaultServer), "edge server URL (env TUNNELCOVE_SERVER)")
	token := fs.String("token", os.Getenv("TUNNELCOVE_TOKEN"), "auth token (env TUNNELCOVE_TOKEN)")
	sub := fs.String("subdomain", "", "request a specific subdomain")
	insecure := fs.Bool("insecure", false, "skip TLS verification of the edge server")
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
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	return client.Run(ctx, client.Options{
		Server: *srv, Token: *token, Subdomain: *sub, LocalAddr: target,
		InsecureSkipVerify: *insecure, Logger: log,
	}, func(url string) {
		fmt.Printf("Forwarding  %s  ->  http://%s\n", url, target)
	})
}

func runServer(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("server", flag.ExitOnError)
	domain := fs.String("domain", os.Getenv("TUNNELCOVE_DOMAIN"), "base domain; tunnels get <name>.<domain> (env TUNNELCOVE_DOMAIN)")
	listen := fs.String("listen", env("TUNNELCOVE_LISTEN", ":8080"), "listen address when TLS is off")
	tlsMode := fs.String("tls", env("TUNNELCOVE_TLS", "off"), `"off" (plain HTTP, put it behind a proxy) or "auto" (Let's Encrypt wildcard via Cloudflare DNS)`)
	email := fs.String("acme-email", os.Getenv("TUNNELCOVE_ACME_EMAIL"), "email for Let's Encrypt")
	tokens := fs.String("tokens", os.Getenv("TUNNELCOVE_TOKENS"), "comma-separated accepted client tokens; empty = open server (env TUNNELCOVE_TOKENS)")
	dataDir := fs.String("data", env("TUNNELCOVE_DATA", "./data"), "directory for certificates and state")
	_ = fs.Parse(args)
	if *domain == "" {
		return errors.New("--domain is required")
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	var toks []string
	for _, t := range strings.Split(*tokens, ",") {
		if t = strings.TrimSpace(t); t != "" {
			toks = append(toks, t)
		}
	}
	if len(toks) == 0 {
		log.Warn("no tokens configured: anyone can open tunnels on this server")
	}

	switch *tlsMode {
	case "off":
		port := ""
		if i := strings.LastIndex(*listen, ":"); i >= 0 {
			port = (*listen)[i+1:]
		}
		scheme := env("TUNNELCOVE_PUBLIC_SCHEME", "http")
		pubPort := env("TUNNELCOVE_PUBLIC_PORT", port)
		h := server.New(server.Config{Domain: *domain, PublicScheme: scheme, PublicPort: pubPort, Tokens: toks, Logger: log})
		hs := &http.Server{Addr: *listen, Handler: h, ReadHeaderTimeout: 15 * time.Second}
		log.Info("tunnelcove server listening", "addr", *listen, "domain", *domain)
		return serve(ctx, hs, func() error { return hs.ListenAndServe() })
	case "auto":
		cfToken := os.Getenv("CLOUDFLARE_API_TOKEN")
		if cfToken == "" {
			return errors.New("--tls auto needs CLOUDFLARE_API_TOKEN for the wildcard certificate (DNS-01)")
		}
		certmagic.Default.Storage = &certmagic.FileStorage{Path: *dataDir + "/certs"}
		certmagic.DefaultACME.Agreed = true
		certmagic.DefaultACME.Email = *email
		certmagic.DefaultACME.DNS01Solver = &certmagic.DNS01Solver{
			DNSManager: certmagic.DNSManager{DNSProvider: &cloudflare.Provider{APIToken: cfToken}},
		}
		cm := certmagic.NewDefault()
		if err := cm.ManageSync(ctx, []string{*domain, "*." + *domain}); err != nil {
			return fmt.Errorf("obtaining certificates: %w", err)
		}
		tlsCfg := cm.TLSConfig()
		tlsCfg.NextProtos = []string{"http/1.1"} // tunnel control connections need HTTP/1.1 upgrades
		h := server.New(server.Config{Domain: *domain, PublicScheme: "https", PublicPort: "443", Tokens: toks, Logger: log})
		hs := &http.Server{Addr: ":443", Handler: h, TLSConfig: tlsCfg, ReadHeaderTimeout: 15 * time.Second}
		redirect := &http.Server{Addr: ":80", ReadHeaderTimeout: 15 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://"+r.Host+r.URL.RequestURI(), http.StatusMovedPermanently)
		})}
		go func() { _ = redirect.ListenAndServe() }()
		defer redirect.Close()
		log.Info("tunnelcove server listening", "addr", ":443", "domain", *domain)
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
