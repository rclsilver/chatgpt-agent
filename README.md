# chatgpt-agent

A Firefox sidebar extension and its small Go backend: pick Immich photos of
registered people (and photos sent from a phone through a QR code) into a cart,
then drop them all into a new ChatGPT conversation.

- Design: [docs/superpowers/specs/2026-12-03-chatgpt-agent-design.md](docs/superpowers/specs/2026-12-03-chatgpt-agent-design.md)
- Plan: [docs/superpowers/plans/2026-12-03-chatgpt-agent.md](docs/superpowers/plans/2026-12-03-chatgpt-agent.md)

## Backend

`chatgpt-agent serve` reads its configuration from the environment:

| Variable             | Default         | Description                                        |
|----------------------|-----------------|----------------------------------------------------|
| `LISTEN`             | `:8080`         | Listen address                                     |
| `PUBLIC_URL`         | (required)      | Public base URL (used for phone upload links)      |
| `DATA_DIR`           | `/data`         | SQLite database and phone uploads                  |
| `IMMICH_URL`         | (required)      | Immich base URL                                    |
| `IMMICH_API_KEY`     | (required)      | Immich API key (read-only use, never sent out)     |
| `OIDC_ISSUER`        | (required)      | Keycloak realm issuer URL                          |
| `OIDC_CLIENT_ID`     | `chatgpt-agent` | Expected audience of bearer tokens                 |
| `OIDC_ALLOWED_USERS` | (required)      | Comma-separated `preferred_username` allow list    |
| `CART_MAX`           | `10`            | Maximum number of photos in the cart               |
| `UPLOAD_TTL`         | `10m`           | Lifetime of a phone upload token                   |

`GET /healthz` answers `200 ok`.

Phone upload: `POST /api/upload-tokens` returns a QR code for the public page
`/u/<token>` (no Keycloak; JPEG/PNG/WebP up to 20 MiB, 30 photos per 10 min
per client IP). Tokens are kept in memory only: a restart invalidates the QR
codes currently shown. `X-Forwarded-For` is only trusted from the pod network
`10.244.0.0/16` (Traefik).

## Development

```sh
make test vet build
make docker
```

Images are published to `ghcr.io/rclsilver/chatgpt-agent` on every push to
`main` (`sha-<short>`) and on `v*` tags (tag name).
