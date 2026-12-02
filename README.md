# Tunnelcove

Open-source tunnels to localhost. One Go binary is both the client and the server,
so you can use the hosted service or run your own edge in a minute.

```sh
tunnelcove http 3000
# Forwarding  https://swift-fox-0421.tunnelcove.dev  ->  http://localhost:3000
```

> Status: early. Step 1 of the roadmap (HTTP tunnels, subdomains, wildcard TLS) works.

## Client

```sh
tunnelcove http 3000                       # random subdomain
tunnelcove http 3000 --subdomain myapp     # https://myapp.<domain>
tunnelcove http 192.168.1.10:8080          # any host:port
```

| Flag | Env | Default |
|---|---|---|
| `--server` | `TUNNELCOVE_SERVER` | `https://tunnelcove.dev` |
| `--token` | `TUNNELCOVE_TOKEN` | none |
| `--subdomain` | | random |
| `--insecure` | | false (skip TLS verification of the edge) |

The client reconnects automatically with backoff. WebSockets and streaming responses work.

## Self-hosting an edge

You need a server with ports 80 and 443 open, a domain on Cloudflare DNS and two records:
`example.com` and `*.example.com`, both pointing at the server.

```sh
export CLOUDFLARE_API_TOKEN=...      # Zone.DNS edit permission, used for the wildcard certificate
export TUNNELCOVE_TOKENS=token1,token2     # leave empty for an open server
tunnelcove server --domain example.com --tls auto --acme-email you@example.com
```

Then on your laptop: `tunnelcove http 3000 --server https://example.com --token token1`.

Behind your own reverse proxy (Caddy, nginx, Traefik), run plain HTTP and let the proxy do TLS:

```sh
TUNNELCOVE_PUBLIC_SCHEME=https TUNNELCOVE_PUBLIC_PORT=443 tunnelcove server --domain example.com --listen :8080
```

## How it works

The client opens one connection to the edge (`GET /_tunnelcove/connect` with `Upgrade: tunnelcove/1`),
authenticates, and the connection becomes a [yamux](https://github.com/hashicorp/yamux) session.
For every request to `<name>.<domain>` the edge opens a stream over that session, and the client
pipes it to the local port. Only one outbound connection on 443 is needed, so it works behind NAT
and most firewalls.

## Roadmap

1. ✅ Tunnel core: HTTP, subdomains, wildcard TLS, self-hosting
2. Public REST API (OpenAPI), accounts, reserved subdomains, custom domains, request inspector and replay
3. MCP server for AI agents (`tunnelcove mcp`) and outgoing webhooks
4. TCP tunnels, basic auth, IP allowlists, webhook signature verification, usage limits
5. Billing and dashboard for the hosted service
6. On-demand edge autoscaling (Oracle Cloud free tier + Hetzner)

## Development

```sh
go test -race ./...
go build ./cmd/tunnelcove
```

## License

MIT
