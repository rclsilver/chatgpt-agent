# chatgpt-agent Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Firefox sidebar extension, backed by a small Go service in the homelab, that lets Thomas pick Immich photos of registered people (plus photos sent from his phone via QR code) into a cart and drop them all into a new ChatGPT web conversation.

**Architecture:** The Go service (`chatgpt-agent serve`) holds the Immich API key, a SQLite database (people, saved photos, phone photos, cart) and phone uploads on one volume. It exposes a JSON API protected by Keycloak bearer tokens, a live event stream (SSE), and a public token-protected phone upload page. The Firefox MV3 extension is the UI (sidebar), signs in with Keycloak (PKCE via `browser.identity`), and a content script on chatgpt.com attaches the files.

**Tech Stack:** Go 1.25 (stdlib `net/http` routing, `modernc.org/sqlite`, `github.com/coreos/go-oidc/v3`, `github.com/skip2/go-qrcode`), Firefox WebExtension MV3 in plain HTML/JS (no bundler), `web-ext`, Node test runner for extension logic, OpenTofu in `home-deployment-kubernetes`.

**Spec:** `docs/superpowers/specs/2026-12-03-chatgpt-agent-design.md` (copied into the repo in Task 1 from the approved scratch spec `2026-12-03-immich-montage-design.md`).

## Global Constraints

- Repo: `github.com/rclsilver/chatgpt-agent`, **public**. Go module `github.com/rclsilver/chatgpt-agent`.
- Domain: `chatgpt-agent.betrancourt.net`, public route (no `local-only` middleware).
- No OpenAI API call anywhere. No write to Immich (read-only endpoints only).
- One Immich account, one API key, never sent to the browser.
- Photos only: Immich queries use `type: "IMAGE"`; videos never listed.
- Never send a thumbnail/preview to ChatGPT: an asset is sent as its original when `originalMimeType` ∈ {`image/jpeg`, `image/png`, `image/webp`, `image/gif`} and size ≤ `MaxSendBytes`; otherwise as Immich's `fullsize` rendition (full resolution JPEG); if that is unavailable, the API answers 422 and the asset is flagged, never downgraded.
- `MaxSendBytes = 20 MiB` (ChatGPT per-image limit). `CartMax = 10` (configurable via `CART_MAX`).
- Phone upload token: random 32 bytes base64url, TTL `10m`, usable for several photos during its lifetime. Accepted types JPEG/PNG/WebP, ≤ 20 MiB each. Rate limit 30 uploads per 10 min per client IP.
- Phone photos are kept until deleted by hand; they are not sent to Immich.
- Only users listed in `OIDC_ALLOWED_USERS` (`preferred_username`, comma-separated) may use the API.
- The ChatGPT DOM interaction lives in `extension/lib/drop.js` + `extension/content/chatgpt.js` only (the selectors in `lib/drop.js`).
- Firefox desktop only, fixed extension ID `chatgpt-agent@rclsilver.github.io`, signed unlisted on AMO.

## Review Focus

1. **Cart full when phone photos arrive** — the photo is still stored in "Téléphone", not added to the cart, and the phone page says so (Task 7 test `TestUploadCartFull`).
2. **Expired, unknown or reused-after-expiry token** — upload page and POST answer 410 with a French message; nothing stored (Task 7 `TestUploadExpiredToken`).
3. **Immich down or API key revoked** — API answers 502 `{"error":"immich_unavailable"}`; sidebar shows "Immich injoignable" instead of an empty list (Task 3 `TestClientUpstreamError`, Task 8 `api.test.js`).
4. **HEIC/RAW asset without a fullsize rendition** — `/file` answers 422 `{"error":"no_fullsize"}`; never falls back to `preview` (Task 5 `TestAssetFileNoFullsize`).
5. **ChatGPT page changed or slow** — drop times out after 20 s, the cart is kept, sidebar shows the error (Task 10 `drop.test.js` + manual check).

---

## File Structure

```
chatgpt-agent/
  cmd/chatgpt-agent/main.go          entrypoint: `serve`, wiring
  internal/config/config.go          env → Config
  internal/store/store.go            SQLite open + migrations
  internal/store/people.go           people + saved photos
  internal/store/phone.go            phone photos (metadata) + files on disk
  internal/store/cart.go             cart
  internal/immich/client.go          read-only Immich client
  internal/auth/auth.go              bearer verification middleware
  internal/events/hub.go             SSE fan-out
  internal/upload/tokens.go          upload tokens + rate limiter
  internal/upload/handler.go         public phone page + POST
  internal/upload/page.html          phone page (embedded)
  internal/api/router.go             routes, JSON helpers, errors
  internal/api/people.go             people, saved, Immich proxy
  internal/api/cart.go               cart, phone photos, events, upload tokens
  extension/manifest.json
  extension/background.js            auth, API calls, ChatGPT tab orchestration
  extension/lib/api.js               API client (pure, testable)
  extension/lib/auth.js              PKCE helpers (pure, testable)
  extension/sidebar/{index.html,sidebar.js,sidebar.css}
  extension/lib/drop.js              ChatGPT selectors and file drop (DOM-coupled, with content/chatgpt.js)
  extension/content/chatgpt.js       file drop into chatgpt.com (DOM-coupled, with lib/drop.js)
  extension/test/*.test.js
  Dockerfile, .github/workflows/release.yml, Makefile, README.md
  docs/superpowers/{specs,plans}/
home-deployment-kubernetes/apps/
  misc.app.chatgpt-agent.tf
  misc.app.chatgpt-agent.sops.yaml
  auth.client.chatgpt-agent.tf
```

---

### Task 1: Repository, config, health check, image build

**Files:**
- Create: `go.mod`, `cmd/chatgpt-agent/main.go`, `internal/config/config.go`, `internal/config/config_test.go`, `Dockerfile`, `.github/workflows/release.yml`, `Makefile`, `README.md`, `.gitignore`, `docs/superpowers/specs/2026-12-03-chatgpt-agent-design.md`, `docs/superpowers/plans/2026-12-03-chatgpt-agent.md`

**Interfaces:**
- Produces: `config.Load(getenv func(string) string) (Config, error)`;
  `type Config struct { Listen, PublicURL, DataDir, ImmichURL, ImmichAPIKey, OIDCIssuer, OIDCClientID string; OIDCAllowedUsers []string; CartMax int; UploadTTL time.Duration }`.
  Env names: `LISTEN` (default `:8080`), `PUBLIC_URL`, `DATA_DIR` (default `/data`), `IMMICH_URL`, `IMMICH_API_KEY`, `OIDC_ISSUER`, `OIDC_CLIENT_ID` (default `chatgpt-agent`), `OIDC_ALLOWED_USERS`, `CART_MAX` (default 10), `UPLOAD_TTL` (default `10m`).

- [ ] **Step 1:** `gh repo create rclsilver/chatgpt-agent --public --clone` in `~/Documents/Work`, `go mod init github.com/rclsilver/chatgpt-agent`, copy the approved spec and this plan into `docs/superpowers/`. Register the known directory (global rule).
- [ ] **Step 2: Failing tests** in `config_test.go`:
  - `TestLoadDefaults`: only required vars set → `Listen==":8080"`, `CartMax==10`, `UploadTTL==10*time.Minute`, `OIDCClientID=="chatgpt-agent"`.
  - `TestLoadMissingRequired`: empty `IMMICH_API_KEY` → error mentioning `IMMICH_API_KEY` (same for `PUBLIC_URL`, `IMMICH_URL`, `OIDC_ISSUER`, `OIDC_ALLOWED_USERS`; table-driven).
  - `TestLoadAllowedUsers`: `"thomas, alice"` → `[]string{"thomas","alice"}`.
- [ ] **Step 3:** `go test ./internal/config/` → FAIL (undefined).
- [ ] **Step 4:** Implement `config.Load`; `main.go` with `serve` subcommand that loads config and serves `GET /healthz` → `200 ok` (router filled by later tasks).
- [ ] **Step 5:** `go test ./... && go vet ./...` → PASS.
- [ ] **Step 6:** Dockerfile: multi-stage, `CGO_ENABLED=0`, final `gcr.io/distroless/static-debian12:nonroot`, `ENTRYPOINT ["/chatgpt-agent","serve"]`. Workflow `release.yml`: on push to `main` and `v*` tags, build multi-arch (amd64, arm64) and push `ghcr.io/rclsilver/chatgpt-agent:sha-<short>` (+ tag name), public package. Verify: `docker build .` succeeds locally (or `go build ./...` if docker unavailable — say so).
- [ ] **Step 7:** Commit `feat: bootstrap service, config and image build` and push.

### Task 2: SQLite store

**Files:**
- Create: `internal/store/{store.go,people.go,phone.go,cart.go}`, `internal/store/store_test.go`

**Interfaces:**
- Produces:
  - `store.Open(dataDir string) (*Store, error)` — DB at `<dataDir>/chatgpt-agent.db`, phone files under `<dataDir>/phone/`; runs migrations; `(*Store).Close() error`.
  - `type Person struct { ImmichID, Name string; CreatedAt time.Time }`
  - `AddPerson(ctx, Person) error` (idempotent), `ListPeople(ctx) ([]Person, error)` (by name), `DeletePerson(ctx, immichID) error` (cascades saved photos).
  - `SavePhoto(ctx, personID, assetID string) error` (idempotent), `UnsavePhoto(ctx, personID, assetID string) error`, `ListSaved(ctx, personID string) ([]string, error)` (newest saved first).
  - `type PhoneShot struct { ID, Filename, MimeType string; Size int64; CreatedAt time.Time }`
  - `AddPhoneShot(ctx, filename, mime string, r io.Reader) (PhoneShot, error)` (ID = random UUID, file written as `<dataDir>/phone/<ID>`), `ListPhoneShots(ctx) ([]PhoneShot, error)` (newest first), `OpenPhoneShot(ctx, id) (PhoneShot, *os.File, error)`, `DeletePhoneShot(ctx, id) error` (also removes from cart and deletes the file).
  - `type CartItem struct { ID int64; Kind string /* "immich" | "phone" */; Ref string; AddedAt time.Time }`
  - `ErrCartFull`, `ErrNotFound` sentinel errors.
  - `AddToCart(ctx, kind, ref string, max int) (CartItem, error)` (returns existing item if same kind+ref already present; `ErrCartFull` when `count >= max`), `ListCart(ctx) ([]CartItem, error)` (insertion order), `RemoveFromCart(ctx, id int64) error`, `ClearCart(ctx) error`.

- [ ] **Step 1: Failing tests** (temp dir per test):
  - `TestPeopleRoundTrip`: add twice same ID → one row; delete → saved photos of that person gone.
  - `TestSavedOrder`: save a, b → `ListSaved == ["b","a"]`; unsave a → `["b"]`.
  - `TestCartLimit`: max 2, add 3 distinct → third returns `ErrCartFull`; re-adding the first returns it without error.
  - `TestPhoneShotDeleteRemovesFromCart`: add shot, add to cart as `phone`, delete shot → cart empty and file gone.
  - `TestReopenKeepsData`: close, `Open` again → people and cart still there.
- [ ] **Step 2:** Run → FAIL.
- [ ] **Step 3:** Implement with `modernc.org/sqlite`, WAL mode, `foreign_keys=ON`, migrations as an ordered `[]string` tracked by `PRAGMA user_version`.
- [ ] **Step 4:** `go test ./internal/store/ -race` → PASS.
- [ ] **Step 5:** Commit `feat(store): sqlite store for people, saved photos, phone shots, cart`.

### Task 3: Immich client

**Files:**
- Create: `internal/immich/client.go`, `internal/immich/client_test.go`

**Interfaces:**
- Produces:
  - `immich.New(baseURL, apiKey string, hc *http.Client) *Client` (header `x-api-key`).
  - `ErrUpstream` (wraps any transport error / 5xx / 401 / 403), `ErrNotFound` (404), `ErrInvalidID` (id not a UUID — checked before any request).
  - `type Person struct { ID, Name string }`; `ListPeople(ctx, page int) (people []Person, hasNext bool, err error)` → `GET /api/people?withHidden=false&page=N&size=100`, drops entries with empty `name`.
  - `type Asset struct { ID, OriginalMimeType, OriginalFileName string; FileSize int64; TakenAt time.Time }`; `PersonAssets(ctx, personID string, page int) ([]Asset, nextPage int /*0 = none*/, error)` → `POST /api/search/metadata` body `{"personIds":[id],"type":"IMAGE","page":N,"size":60,"order":"desc","withExif":true}`; `FileSize` from `exifInfo.fileSizeInByte`, `TakenAt` from `localDateTime`.
  - `GetAsset(ctx, id) (Asset, error)` → `GET /api/assets/{id}`.
  - `Stream(ctx, path string) (*http.Response, error)` for binary passthrough; helpers `PersonThumbnailPath(id)`, `AssetThumbnailPath(id)` (`/api/assets/{id}/thumbnail?size=thumbnail`), `AssetOriginalPath(id)`, `AssetFullsizePath(id)` (`/api/assets/{id}/thumbnail?size=fullsize`). `Stream` returns `ErrNotFound` on 404 and `ErrUpstream` on other non-2xx.

- [ ] **Step 1: Failing tests** against an `httptest.Server` fake:
  - `TestListPeopleSkipsUnnamed`: fake returns 3 people, one with `name:""` → 2 returned, `hasNext` mirrors `hasNextPage`; request carries `x-api-key`.
  - `TestPersonAssetsRequestBody`: asserts the exact JSON body above and parses `nextPage:"2"` → 2, `null` → 0.
  - `TestInvalidID`: `"../admin"` → `ErrInvalidID`, fake receives no request.
  - `TestClientUpstreamError`: fake answers 500, then 401, then closed server → `errors.Is(err, ErrUpstream)` each time.
- [ ] **Step 2:** Run → FAIL.
- [ ] **Step 3:** Implement. Pin the Immich version used for the response shapes in a comment (read it from `mediacenter.app.immich.tf`).
- [ ] **Step 4:** `go test ./internal/immich/` → PASS.
- [ ] **Step 5:** Commit `feat(immich): read-only client`.

### Task 4: Bearer authentication

**Files:**
- Create: `internal/auth/auth.go`, `internal/auth/auth_test.go`

**Interfaces:**
- Produces: `auth.New(ctx, issuer, clientID string, allowed []string) (*Verifier, error)` (OIDC discovery); `auth.NewWithKeySet(issuer, clientID string, allowed []string, ks oidc.KeySet) *Verifier` (tests); `(*Verifier).Middleware(next http.Handler) http.Handler`; `auth.User(ctx) string`.
- Rules: `Authorization: Bearer <JWT>` verified with go-oidc (`SkipClientIDCheck: true`, then require claim `azp == clientID`), `preferred_username` ∈ allowed. Missing/invalid → 401 `{"error":"unauthorized"}`; valid but not allowed → 403 `{"error":"forbidden"}`.

- [ ] **Step 1: Failing tests** with a locally generated RSA key and `oidc.StaticKeySet`: valid token → 200 and `User(ctx)=="thomas"`; expired → 401; `azp` other client → 401; user `alice` not allowed → 403; no header → 401.
- [ ] **Step 2:** Run → FAIL. **Step 3:** Implement. **Step 4:** `go test ./internal/auth/` → PASS.
- [ ] **Step 5:** Commit `feat(auth): keycloak bearer verification`.

### Task 5: API — people, saved photos, Immich proxy

**Files:**
- Create: `internal/api/router.go`, `internal/api/people.go`, `internal/api/people_test.go`
- Modify: `cmd/chatgpt-agent/main.go` (mount router)

**Interfaces:**
- Consumes: Store (Task 2), `immich.Client` (Task 3), `auth.Verifier.Middleware` (Task 4).
- Produces: `api.New(deps Deps) http.Handler` with `type Deps struct { Store *store.Store; Immich *immich.Client; Auth func(http.Handler) http.Handler; Events *events.Hub; Uploads *upload.Handler; Cfg config.Config }` (Events/Uploads filled in Tasks 6–7; nil-safe until then). Error mapping helper `writeError(w, err)`: `immich.ErrUpstream`→502 `immich_unavailable`, `ErrNotFound`→404 `not_found`, `ErrInvalidID`→400 `invalid_id`, `store.ErrCartFull`→409 `cart_full`.
- Routes (all under auth, JSON):
  - `GET /api/immich/people?page=N` → `{"people":[{"id","name"}],"hasNext":bool}`
  - `GET /api/immich/people/{id}/thumbnail`, `GET /api/assets/{id}/thumbnail` → streamed image, `Cache-Control: private, max-age=86400`
  - `GET /api/people` → `[{"immichId","name"}]`; `POST /api/people` `{"immichId","name"}` → 201; `DELETE /api/people/{immichId}` → 204
  - `GET /api/people/{immichId}/assets?page=N` → `{"assets":[{"id","takenAt","saved":bool}],"nextPage":int}`
  - `GET /api/people/{immichId}/saved` → `[assetId]`; `PUT /api/people/{immichId}/saved/{assetId}` → 204; `DELETE …` → 204
  - `GET /api/assets/{id}/file` → the bytes to send to ChatGPT, per the Global Constraints rule; headers `Content-Type`, `Content-Disposition: attachment; filename="<base>.<ext>"` (ext `.jpg` when fullsize), `X-Chatgpt-Agent-Source: original|fullsize`.

- [ ] **Step 1: Failing tests** (`httptest`, fake Immich, auth stub that injects user `thomas`):
  - `TestAssetFileOriginal`: JPEG 5 MiB → original path hit, source `original`.
  - `TestAssetFileHeic`: `image/heic` → fullsize path hit, source `fullsize`, filename ends `.jpg`.
  - `TestAssetFileTooBig`: JPEG 25 MiB → fullsize.
  - `TestAssetFileNoFullsize`: HEIC and fullsize 404 → 422 `{"error":"no_fullsize"}`; fake never receives a `size=preview` request.
  - `TestPersonAssetsMarksSaved`: saved asset comes back with `saved:true`.
  - `TestImmichDown502`: fake closed → `/api/immich/people` 502 `immich_unavailable`.
- [ ] **Step 2:** Run → FAIL. **Step 3:** Implement with Go 1.22 `http.ServeMux` patterns. **Step 4:** `go test ./... -race` → PASS.
- [ ] **Step 5:** Commit `feat(api): people, saved photos and Immich proxy`.

### Task 6: Cart, phone photos API, live events

**Files:**
- Create: `internal/events/hub.go`, `internal/events/hub_test.go`, `internal/api/cart.go`, `internal/api/cart_test.go`

**Interfaces:**
- Produces: `events.NewHub() *Hub`; `(*Hub).Publish(kind string, payload any)`; `(*Hub).ServeHTTP` (SSE: `event: <kind>\ndata: <json>\n\n`, `: ping` comment every 25 s, `Content-Type: text/event-stream`, `X-Accel-Buffering: no`). Kinds: `cart` (payload = full cart view), `phone` (payload = full phone list).
- Cart view JSON (used by extension): `{"items":[{"id":int,"kind":"immich"|"phone","ref":string,"thumbUrl":string,"fileUrl":string}],"max":int}` where URLs are API paths (`/api/assets/{ref}/thumbnail` / `/api/phone/{ref}/thumbnail` for `thumbUrl`, `/api/assets/{ref}/file` / `/api/phone/{ref}/file` for `fileUrl`).
- Routes: `GET /api/cart`; `POST /api/cart` `{"kind","ref"}` → 201 view or 409 `cart_full`; `DELETE /api/cart/{id}`; `DELETE /api/cart`; `GET /api/phone` → `[{"id","createdAt","thumbUrl","fileUrl"}]`; `GET /api/phone/{id}/file`; `GET /api/phone/{id}/thumbnail` → JPEG, longest side 512 px, made on first request and cached as `<dataDir>/phone/<id>.thumb.jpg` (deleted with the photo; refuses undecodable images or images over 50 megapixels with 422 `invalid_image`); `DELETE /api/phone/{id}`; `GET /api/events`. Every mutation publishes the new `cart` and/or `phone` view.

- [ ] **Step 1: Failing tests**: `TestHubDeliversToSubscriber` (two subscribers both get the event; disconnected one is removed); `TestCartAddPublishes` (POST → subscriber receives `cart` event with 1 item); `TestCartFull409`; `TestCartRejectsUnknownKind` (400).
- [ ] **Step 2:** Run → FAIL. **Step 3:** Implement. **Step 4:** `go test ./... -race` → PASS.
- [ ] **Step 5:** Commit `feat(api): cart, phone photos and live events`.

### Task 7: Phone upload (QR code)

**Files:**
- Create: `internal/upload/{tokens.go,handler.go,page.html}`, `internal/upload/upload_test.go`
- Modify: `internal/api/cart.go` (route `POST /api/upload-tokens`), `cmd/chatgpt-agent/main.go`

**Interfaces:**
- Produces: `upload.NewTokens(ttl time.Duration, now func() time.Time) *Tokens` with `Issue() (token string, expires time.Time)` and `Valid(token) bool` (expired tokens purged lazily); `upload.NewHandler(tokens *Tokens, st *store.Store, hub *events.Hub, cartMax int, limiter *Limiter) *Handler` serving the public `GET /u/{token}` and `POST /u/{token}`; `upload.NewLimiter(n int, window time.Duration, now func() time.Time)`; client IP from `X-Forwarded-For` first hop only when `RemoteAddr` is in `10.244.0.0/16` (Traefik), else `RemoteAddr`.
- `POST /api/upload-tokens` (auth) → `{"url":"<PUBLIC_URL>/u/<token>","expiresAt":RFC3339,"qrPng":"<base64 PNG 256px>"}`.
- `POST /u/{token}`: multipart field `photos` (multiple), each sniffed with `http.DetectContentType` (not the client's header), ≤ 20 MiB → stored via `AddPhoneShot`, then `AddToCart("phone", id, cartMax)`; response JSON `{"stored":n,"addedToCart":m,"cartFull":bool}`. Publishes `phone` and `cart`.
- Page (French, mobile, no JS framework): file input `accept="image/*" multiple` (iOS then transcodes HEIC to JPEG), send button, per-file result, shows "Panier plein : photo gardée dans Téléphone" when `cartFull`, and "Lien expiré, rescanne le QR code" on 410.

- [ ] **Step 1: Failing tests**:
  - `TestUploadStoresAndAddsToCart`: valid token, 2 JPEGs → `stored:2, addedToCart:2`, cart has 2 `phone` items.
  - `TestUploadCartFull`: cart max 1 already full → `stored:1, addedToCart:0, cartFull:true`; photo listed in phone shots.
  - `TestUploadExpiredToken`: clock advanced 11 min → GET and POST 410, nothing stored; unknown token → 410.
  - `TestUploadRejectsNonImage`: text file named `x.jpg` → 415, nothing stored.
  - `TestUploadTooLarge`: 21 MiB → 413.
  - `TestUploadRateLimit`: 31st upload within 10 min from same IP → 429.
  - `TestTokenReusableWithinTTL`: two POSTs on same token at +1 min and +9 min → both 200.
- [ ] **Step 2:** Run → FAIL. **Step 3:** Implement (`http.MaxBytesReader` per request = 10 × 20 MiB + 1 MiB). **Step 4:** `go test ./... -race` → PASS.
- [ ] **Step 5:** Manual: `go run ./cmd/chatgpt-agent serve` with a fake config, open `/u/<token>` in a mobile-sized browser, upload a photo. Expected: success message.
- [ ] **Step 6:** Commit `feat(upload): QR code phone upload`.

### Task 8: Extension — sign-in, API client, people and photos

**Files:**
- Create: `extension/manifest.json`, `extension/background.js`, `extension/lib/{api.js,auth.js}`, `extension/sidebar/{index.html,sidebar.js,sidebar.css}`, `extension/test/{api.test.js,auth.test.js}`, `extension/package.json` (devDeps `web-ext` only; `npm test` = `node --test test/`)

**Interfaces:**
- Manifest: MV3, `browser_specific_settings.gecko.id = "chatgpt-agent@rclsilver.github.io"`, `strict_min_version "140.0"` (the `data_collection_permissions` key AMO now requires is only understood from Firefox 140), `sidebar_action` → `sidebar/index.html`, `background.scripts: ["background.js"]` (type module), permissions `identity`, `storage`, `tabs`, `scripting`; host permissions `https://chatgpt-agent.betrancourt.net/*`, `https://chatgpt.com/*`, `https://sso.betrancourt.net/*` (`tabs`, `scripting` and `chatgpt.com` were dropped in Task 9 until Task 10 needs them). Service URL in a single constant `SERVICE_URL` in `lib/api.js`.
- `lib/auth.js`: `createPkce() → Promise<{verifier, challenge}>`, `authorizeUrl({issuer, clientId, redirectUri, challenge, state}) → string`, `parseRedirect(url, expectedState) → code` (throws on state mismatch or `error=` param). background.js does `browser.identity.launchWebAuthFlow`, exchanges the code at the token endpoint, stores tokens in `browser.storage.local`, refreshes with the refresh token when the access token has < 60 s left.
- `lib/api.js`: `createApi({baseUrl, getToken, fetch}) → { immichPeople(page), people(), addPerson(id,name), removePerson(id), personAssets(id,page), save(personId,assetId), unsave(personId,assetId), cart(), addToCart(kind,ref), removeFromCart(id), clearCart(), phone(), deletePhone(id), uploadToken(), fileBlob(path), events(onEvent, signal) }`. Errors throw `ApiError{status, code}`; `code` from the JSON `error` field. Thumbnails are fetched as blobs (bearer header needed) and shown via object URLs. `events()` reads the SSE stream with `fetch` + `ReadableStream` (EventSource cannot send the header) and reconnects after 3 s.
- Sidebar messages to background: `{type:"api", method, args}` → result or `{error:{status,code}}`.
- UI (French): "Personnes" list + "+ Ajouter" (picker of Immich named people, with faces); person view = "Mises de côté" strip then a paginated grid (infinite scroll); click a photo = toggle "mise de côté" (★), a "+" button on each photo = add to cart. Error banner texts: `immich_unavailable` → "Immich injoignable", 401 → "Reconnecte-toi" + button.

- [ ] **Step 1: Failing tests** (`node --test`):
  - `auth.test.js`: challenge is base64url SHA-256 of verifier (RFC 7636 test vector `dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk` → `E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM`); `parseRedirect` throws on state mismatch.
  - `api.test.js`: requests carry `Authorization: Bearer t`; 502 body `{"error":"immich_unavailable"}` → `ApiError` with that code; 409 → `cart_full`; SSE parser splits `event:`/`data:` frames across chunk boundaries.
- [ ] **Step 2:** `npm test` → FAIL. **Step 3:** Implement. **Step 4:** `npm test` → PASS; `npx web-ext lint` → 0 errors.
- [ ] **Step 5:** Manual against a local service (`web-ext run` with Firefox Developer Edition, `SERVICE_URL` pointing at the dev server): sign in, add a person, browse, save a photo.
- [ ] **Step 6:** Commit `feat(extension): sign-in, people and photo browsing`.

### Task 9: Extension — cart, phone section, QR code, live updates

**Files:**
- Modify: `extension/sidebar/{index.html,sidebar.js,sidebar.css}`, `extension/background.js`

**Interfaces:**
- Consumes: `api.cart/addToCart/removeFromCart/clearCart/phone/deletePhone/uploadToken/events` (Task 8), event kinds `cart`/`phone` (Task 6).
- UI: fixed bottom cart bar "Panier (n/max)" with thumbnails and × per item, button "QR" (shows `qrPng` + countdown until `expiresAt`, closes on expiry), button "Ouvrir dans ChatGPT" (disabled when empty; wired in Task 10). Section "Téléphone": grid of phone shots, "+" to add to cart, 🗑 to delete (confirm). 409 `cart_full` → "Panier plein (max n)".
- The sidebar subscribes to events through the background (one SSE connection per browser), re-rendering cart and phone section on each event.

- [ ] **Step 1:** Manual verification script (no meaningful unit test beyond Task 8's): with local service, open sidebar, click QR, upload from phone (or `curl -F photos=@x.jpg <url>`). Expected: photo appears in "Téléphone" and cart within 2 s without reload; open a second Firefox window → same cart.
- [ ] **Step 2:** Implement. **Step 3:** Run the manual check; `npm test` and `web-ext lint` still PASS.
- [ ] **Step 4:** Commit `feat(extension): cart, phone photos, QR code, live updates`.

### Task 10: Extension — drop into a new ChatGPT conversation

**Files:**
- Create: `extension/content/chatgpt.js`, `extension/lib/drop.js`, `extension/test/drop.test.js`
- Modify: `extension/background.js`, `extension/sidebar/sidebar.js`

**Interfaces:**
- `lib/drop.js` (pure, DOM injected): `waitFor(find: () => Element|null, {timeoutMs, intervalMs, now, sleep}) → Promise<Element>` (rejects `Error("timeout")`); `attachFiles(doc, files: File[], {timeoutMs=20000}) → Promise<void>`: waits for the file input of the composer, sets `input.files` from a `DataTransfer`, dispatches `change` (bubbles); then waits until the composer shows `files.length` attachment previews, else rejects `Error("attach_failed")`. Selectors are constants at the top of the file, chosen by inspecting chatgpt.com at implementation time (fallback: dispatch `dragenter/dragover/drop` with the `DataTransfer` on the composer).
- `content/chatgpt.js`: listens for `{type:"attach", files:[{name,type,bytes:ArrayBuffer}]}`, builds `File`s, calls `attachFiles`, answers `{ok:true}` or `{ok:false, error}`.
- background `openInChatGPT()`: fetch every cart item via `api.fileBlob(fileUrl)` (abort on any error, keep cart, report which item failed — e.g. 422 `no_fullsize` → "Photo non convertible"), `tabs.create({url:"https://chatgpt.com/"})`, wait for `status:"complete"`, `scripting.executeScript` the content script, send `attach`; on `{ok:true}` remove the items sent with `api.removeFromCart(id)` each (idempotent; items added meanwhile stay); otherwise keep the cart and show "Impossible de joindre les photos dans ChatGPT (page modifiée ?)".

- [ ] **Step 1: Failing tests** (`drop.test.js`, with a minimal fake document object; no jsdom dependency): `waitFor` resolves when element appears at t=300 ms; rejects `timeout` at 20 s; `attachFiles` rejects `attach_failed` when previews never reach the file count.
- [ ] **Step 2:** `npm test` → FAIL. **Step 3:** Implement. **Step 4:** `npm test` → PASS.
- [ ] **Step 5: Manual (real ChatGPT, logged in):** cart with 3 photos (one Immich JPEG, one HEIC via fullsize, one phone shot) → "Ouvrir dans ChatGPT". Expected: new conversation tab with exactly 3 attachments, cart empty. Then break the selector constant on purpose → error shown, cart kept; restore.
- [ ] **Step 6:** Commit `feat(extension): attach cart photos to a new ChatGPT conversation`.

### Task 11: Homelab deployment, Immich setting, signed extension

**Files (repo `home-deployment/home-deployment-kubernetes`, edit there — check `CLAUDE.md` for which repo owns live resources):**
- Create: `apps/auth.client.chatgpt-agent.tf`, `apps/misc.app.chatgpt-agent.tf`, `apps/misc.app.chatgpt-agent.sops.yaml`

**Interfaces:**
- Keycloak client `chatgpt-agent`: copy the `home-genie` pattern (PUBLIC, PKCE S256, standard flow only). `valid_redirect_uris` = the value of `browser.identity.getRedirectURL()` for the fixed extension ID (read it from the extension's console; form `https://<hash>.extensions.allizom.org/*`). `web_origins = []` (the extension's background page is not subject to CORS for host-permitted origins).
- App file in the `misc.app.ponskelisten.tf` style: public image `ghcr.io/rclsilver/chatgpt-agent:sha-<x>@sha256:<digest>`, `kubernetes_deployment` with 1 replica, strategy `Recreate`, Longhorn PVC `2Gi` at `/data`, backup-controller annotations (`generic-icinga`, `daily`) with its restic bucket/secret, env from config (Task 1) with `IMMICH_URL` = in-cluster Immich service URL, `IMMICH_API_KEY` from the SOPS file, `OIDC_ISSUER` built from `local.common.keycloak`, `OIDC_ALLOWED_USERS` = Thomas's Keycloak username. Certificate + public IngressRoute for `chatgpt-agent.betrancourt.net` (copy vantavia's). Non-root, read-only root FS, drop ALL capabilities.
- SOPS file holds only `immich.api_key` (created in Immich UI → Account settings → API keys by Thomas, with read permissions only: `person.read`, `asset.read`, `asset.view`, `asset.download`).

- [ ] **Step 1:** Ask Thomas to create the Immich API key and put it in the SOPS file himself (secret never in the conversation). Ask him to enable Immich *Administration → Paramètres → Images → Générer une image en pleine résolution* (needed for HEIC/RAW fullsize), and run "Générer les vignettes manquantes".
- [ ] **Step 2:** Write the three files; `tofu plan` → only new resources, no change to existing ones. Show plan to Thomas, then `tofu apply`.
- [ ] **Step 3:** Verify: `curl -s https://chatgpt-agent.betrancourt.net/healthz` → `ok`; `curl -s -o /dev/null -w '%{http_code}' https://chatgpt-agent.betrancourt.net/api/people` → `401`.
- [ ] **Step 4:** Extension: set production `SERVICE_URL`, `web-ext sign --channel=unlisted` with Thomas's AMO API credentials (he runs it or provides them through an env file he manages; never stored in memory). Thomas installs the signed `.xpi`.
- [ ] **Step 5:** End-to-end with Thomas: sign in, add a person, save 2 photos, scan QR from phone outside Wi-Fi (4G), open in ChatGPT → 3 attachments.
- [ ] **Step 6:** Commit in both repos; record deployment details in Threavia memory (image digest, files, how to update).
