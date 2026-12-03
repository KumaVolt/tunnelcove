# Tunnelcove

Share your localhost with one command, and see every request in a local inspector.

```sh
tunnelcove http 3000

Tunnelcove

  Forwarding   https://swift-fox-0421.tunnelcove.dev  ->  http://localhost:3000
  Inspector    http://127.0.0.1:4040
```

Tunnelcove is open source (MIT). Use the hosted service at [tunnelcove.com](https://tunnelcove.com),
or run your own server on any VPS with one command.

![Request inspector](docs/inspector.png)

## Install

macOS and Linux:

```sh
curl -fsSL https://tunnelcove.com/install | sh
```

The script downloads the right binary from [GitHub Releases](https://github.com/KumaVolt/tunnelcove/releases), checks its SHA-256 checksum and installs it to `/usr/local/bin` (or `~/.local/bin`). On Windows, download the `.zip` from the releases page. With Go installed you can also run:

```sh
go install github.com/KumaVolt/tunnelcove/cmd/tunnelcove@latest
```

Then sign in once. This opens your browser, where you approve a short code:

```sh
tunnelcove login
```

On a server or in CI, create a token at [tunnelcove.com](https://tunnelcove.com/account/tokens) and run `tunnelcove login <token>`, or set `TUNNELCOVE_TOKEN`.

## Share a local app

```sh
tunnelcove http 3000                 # localhost:3000
tunnelcove http 192.168.1.10:8080    # any host:port on your network
```

| Flag | Env | Default |
|---|---|---|
| `--server` | `TUNNELCOVE_SERVER` | `https://tunnelcove.dev` |
| `--token` | `TUNNELCOVE_TOKEN` | none |
| `--inspect` | `TUNNELCOVE_INSPECT` | `127.0.0.1:4040` (`off` to disable) |
| `--subdomain` | | hosted service: one of your reserved names |
| `--hostname` | | hosted service: one of your verified custom domains |

The tunnel reconnects by itself when your network drops. WebSockets, server-sent events and
streaming responses pass through. The `Host` header is kept, so apps see the public hostname.

## Request inspector

While a tunnel runs, open `http://127.0.0.1:4040` to:

- see every request with status and duration, and search them
- view request and response headers, query parameters and bodies (JSON pretty-printed)
- replay a request against your local app with one click, handy for webhooks
- copy a request as a cURL command

The inspector only listens on `127.0.0.1` and keeps the last 500 requests in memory. Bodies are kept up to 1 MB each and 32 MB in total; older requests keep their headers but lose their bodies first.

## Self-hosting: one tunnel on your own domain

The open-source server serves **one tunnel on one URL**, such as `dev.example.com`.
It needs no wildcard DNS and no DNS provider API.

1. Point an A record for `dev.example.com` at your server.
2. On the server, with ports 80 and 443 free:

   ```sh
   tunnelcove server --domain dev.example.com --token "$(openssl rand -hex 16)"
   ```

   It gets a Let's Encrypt certificate by itself.
3. On your laptop:

   ```sh
   tunnelcove http 3000 --server https://dev.example.com --token <the token>
   ```

**Already running a web server on 80/443?** Run Tunnelcove on an internal port and proxy to it:

```sh
tunnelcove server --domain dev.example.com --token <token> --tls off --listen 127.0.0.1:8080
```

Caddy:

```
dev.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

nginx (inside the `server` block for `dev.example.com`, with your usual TLS settings):

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $connection_upgrade;  # map $http_upgrade $connection_upgrade { default upgrade; '' close; }
    proxy_set_header X-Forwarded-For $remote_addr;
    proxy_buffering off;
    proxy_read_timeout 1h;
}
```

Need more than one URL, random or reserved names, custom domains, or a team? That is what the
hosted service at [tunnelcove.com](https://tunnelcove.com) is for.

## How it works

The client opens one outbound connection to the server (`GET /_tunnelcove/connect` with
`Upgrade: tunnelcove/1`), authenticates, and the connection becomes a
[yamux](https://github.com/hashicorp/yamux) session. For each public request the server opens a
stream over that session, and the client proxies it to your local app. Only one outbound
connection on port 443 is needed, so it works behind NAT and most firewalls.

The server decides who may connect and on which hostname through a small `Authorizer`
interface (`server.SingleHost` in this repo), so it can be embedded in other Go programs.

## Development

```sh
go test -race ./...
go build ./cmd/tunnelcove
```

## License

MIT
