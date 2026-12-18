# Security

## Reporting a vulnerability

Please report vulnerabilities privately through GitHub's private vulnerability reporting: open
the repository's **Security** tab and choose **Report a vulnerability**. Do not open a public
issue for a security problem.

Include what you found, how to reproduce it, and the version or commit you tested.

## Threat model in short

AzureCostMap reads your Azure estate and stores it in Neo4j. It never writes to Azure. But the
data it holds is sensitive: every resource, every cost line and every saving finding of the
estate. Treat a running `serve` and its Neo4j database as you would treat the cost data itself.

### `serve` has no authentication

There is **no authentication** of any kind. Anyone who can reach the `serve` port can read all
cost data through the web UI, the `/api/` routes and the `/mcp` endpoint. Built-in protections
keep it local; they do not replace authentication.

- **Loopback by default.** The binary listens on `127.0.0.1:8080`. `--addr :8080` listens on
  all interfaces and publishes all cost data to the network; only do that behind an
  authenticating proxy.
- **Containers.** The image runs `serve --addr :8080`, so it listens on all interfaces inside
  the container. The provided `docker-compose.yml` publishes the port on `127.0.0.1` only; keep
  it that way unless an authenticating proxy sits in front. `docker run -p 8080:8080` publishes
  the port on every host interface, which exposes all cost data to the network; use
  `-p 127.0.0.1:8080:8080` instead.
- **Reverse proxies.** A reverse proxy without authentication in front of `serve` exposes all
  cost data just the same.
- **Host allowlist.** Requests must carry a `Host` header of `localhost`, `127.0.0.1`, `::1`
  or a name in `serve.allowed_hosts` (`AZURECOSTMAP_ALLOWED_HOSTS`); others get 403. This
  stops DNS-rebinding attacks from a web page in your browser. It is not access control: any
  non-browser client that reaches the port (curl, a script, an MCP client) can send
  `Host: localhost`. `/healthz` and `/readyz` are exempt so health probes work; they return no
  cost data.
- **`/mcp` cross-origin protection.** Cross-site browser requests to `/mcp` are rejected.

### Remote access

To use `serve` from another machine, put it behind a reverse proxy that **authenticates**
users (for example, an identity-aware proxy or your platform's SSO gateway), and add the
proxy's host name to `serve.allowed_hosts`. Do not expose `serve` directly to the internet.

### Azure credentials

- Give the service principal **read-only, least-privilege** roles. The roles needed are listed
  in [Getting started](docs/getting-started.md).
- **Prefer a client certificate** (`AZURE_CLIENT_CERTIFICATE_PATH`) over a client secret
  (`AZURE_CLIENT_SECRET`). When both are set, the certificate is used.
- **Never bake the `.pem` (or a secret) into an image.** Mount it at runtime, as the compose
  file does with `AZURE_CERT_FILE`. The repository's `.dockerignore` excludes `*.pem`, `*.key`,
  `*.pfx` and `.env` from the build context; keep it that way.
- Keep `.env` out of version control.

### Neo4j

The database holds the same data `serve` exposes. Use a strong `NEO4J_PASSWORD` and do not
expose the Bolt or HTTP ports beyond the host. The compose file binds them to `127.0.0.1`.

### Webhook

When `notify.webhook_url` is set, `sync` posts its change summary to that URL after each run
that executed the checks. The summary includes finding kinds, resource names and saving amounts.
Only configure a webhook you trust with that data. The URL must be `https`; it is treated as a
secret and is never logged (only its host).
