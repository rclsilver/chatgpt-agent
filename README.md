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

The phone page accepts JPEG, PNG and WebP photos only. iPhones convert their
HEIC photos to JPEG automatically when picked from a web page; HEIC/HEIF
photos from Android phones are refused (415), and the page says so: « Format
non pris en charge : envoie une photo JPEG, PNG ou WebP ». Phone thumbnails
are made one at a time (on first display), and photos whose decoding would
take more than 256 MiB (estimated from their header: dimensions, bit depth,
progressive JPEG) are refused with 422 `invalid_image`.

## Development

```sh
make test vet build
make docker
```

Images are published to `ghcr.io/rclsilver/chatgpt-agent` on every push to
`main` (`sha-<short>`) and on `v*` tags (tag name).

## Extension

Firefox MV3 extension in `extension/` (`npm test`, `npx web-ext lint -s .`).
"Ouvrir dans ChatGPT" fetches every cart photo from the service first, opens a
new `https://chatgpt.com/` tab, injects `lib/drop.js` + `content/chatgpt.js`
into that tab only (no static content script: the extension does nothing on
chatgpt.com otherwise) and empties the cart once the photos show up in the
composer. All ChatGPT selectors are in `extension/lib/drop.js` (`SELECTORS`):
that is the file to fix when OpenAI changes the page.

### Vérification manuelle (ChatGPT)

Non testable en CI (il faut être connecté à ChatGPT). À refaire après chaque
modification de `lib/drop.js` ou quand le dépôt échoue :

1. Panier avec 3 photos : une photo Immich JPEG, une photo Immich HEIC (envoyée
   en `fullsize`), une photo du téléphone.
2. « Ouvrir dans ChatGPT » : le bouton affiche « Préparation des photos… » puis
   « Ouverture de ChatGPT… ».
3. Attendu : nouvel onglet chatgpt.com, nouvelle conversation avec exactement
   3 pièces jointes (noms d'origine, la HEIC en `.jpg`), panier vide, toast
   « Photos jointes dans ChatGPT ».
4. Casser exprès une constante de `SELECTORS` (par ex. remplacer toutes les
   entrées de `composer` et `prompt` par `#nope`), recharger l'extension,
   recommencer : au bout de ~20 s le panneau affiche « Impossible de joindre
   les photos dans ChatGPT (page modifiée ?) » et le panier est conservé.
   Remettre la constante.
5. Double-clic sur « Ouvrir dans ChatGPT » : un seul onglet s'ouvre.
