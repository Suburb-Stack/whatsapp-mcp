# Running whatsapp-mcp in Docker (HTTP mode + API key)

```
client ──HTTP──▶ traefik :80 ──(API key ok)──▶ whatsapp-mcp :8000/mcp ──▶ whatsapp-bridge :8080 ──▶ WhatsApp
                                                       └── shared volume /data (sqlite dbs, media) ──┘
```

- **traefik**: the only service with a published port. It forwards a request to the MCP server only if
  the path starts with `/mcp` and the request carries the API key. Every other request gets `401`.
- **whatsapp-mcp**: the Python MCP server, run with the streamable HTTP transport at `/mcp`.
- **whatsapp-bridge**: the Go WhatsApp client. Its REST API has no auth, so it is never published or routed.
- **cloudflared**: a Cloudflare Tunnel connector (token in `CLOUDFLARE_TUNNEL_TOKEN`). In the Cloudflare
  dashboard, set the tunnel's public hostname service to `http://traefik:80`; Traefik still enforces the API key.

## Setup

```bash
cp .env.example .env
sed -i "s/^MCP_API_KEY=.*/MCP_API_KEY=$(openssl rand -hex 32)/" .env
docker compose up -d --build
docker compose logs -f whatsapp-bridge     # scan the QR code: WhatsApp > Linked devices
```

The QR code expires after about 3 minutes. The bridge then exits and restarts with a new code.
The session is stored in the `whatsapp-data` volume, so you only pair once (re-pair after about 20 days).

## Connecting a client

Endpoint: `http://<host>/mcp`. Send the key in either of these headers:

- `Authorization: Bearer <MCP_API_KEY>`
- `X-API-Key: <MCP_API_KEY>`

Example client config:

```json
{
  "mcpServers": {
    "whatsapp": {
      "type": "http",
      "url": "http://your-host/mcp",
      "headers": { "Authorization": "Bearer <MCP_API_KEY>" }
    }
  }
}
```

Claude Code: `claude mcp add --transport http whatsapp http://your-host/mcp --header "Authorization: Bearer <MCP_API_KEY>"`

## Notes

- **Rotate the key**: edit `.env`, then run `docker compose up -d` (this recreates the containers with the new labels).
- **TLS**: this setup only listens on plain HTTP. If it is exposed beyond a trusted network, add a `websecure`
  entrypoint with a Let's Encrypt resolver, or put it behind an existing TLS proxy. Otherwise the key is sent in cleartext.
- **File paths** for `send_file`, `send_audio_message` and `download_media` refer to paths *inside the containers*.
  The shared volume is mounted at `/data` in both containers (media is downloaded to `/data/store/<chat>/`).
- **Local stdio use still works**: `MCP_TRANSPORT` defaults to `stdio`, and the DB path and bridge URL default to the
  upstream values. They can be overridden with `MESSAGES_DB_PATH` and `WHATSAPP_API_BASE_URL`.

## Changes from upstream

- `whatsmeow` upgraded: the pinned version was rejected by WhatsApp with "Client outdated (405)".
  `main.go` was updated for the new `context.Context` API arguments.
- `mcp` upgraded to `>=1.12,<2` for streamable HTTP support (2.x renames FastMCP).
- `main.py` / `whatsapp.py` now read their transport, host, port, DB path and bridge URL from environment variables.
