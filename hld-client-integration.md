# HLD: RN client ↔ backend integration

**Status**: design only, same as the rest of `backend/`. This is the map
between the `app/` React Native client (currently 100% dummy data) and the
three-and-growing Go services in this folder — exactly which client file
calls which endpoint, in what shape, and what changes on each side to flip
a dummy service over to a real one.

## Why this document exists

The client was built feature-complete against dummy in-memory services
(`app/src/features/*/services/*.service.ts`) before any backend existed, on
purpose — see `app/README.md`'s "Dummy auth flow" section. Every one of
those dummy functions already has the exact shape a real endpoint needs to
return. This document is the contract that keeps both sides honest when the
backend gets built: change a service file's function bodies, not its
signatures, and not a single component or screen needs to change.

## 1. Topology

```
┌─────────────────────┐       HTTPS        ┌──────────────────────────┐
│   RN app (Expo)      │ ──────────────────▶│  Nginx (TLS termination)  │
│   Expo Go / EAS build │                    │  app/deploy/nginx/*.conf  │
└─────────────────────┘                    └────────────┬─────────────┘
                                                          │ proxy_pass, one
                                                          │ upstream per service
                                            ┌─────────────┼─────────────┬──────────────┐
                                            ▼             ▼             ▼              ▼
                                     auth-service  commerce-service  notification-  log-service
                                     :8081         :8082             service :8083   :8084
                                     (own Postgres) (own Postgres)   (own Postgres)  (own Postgres)
```

Four independent Gin binaries, four independent Postgres databases (or at
minimum four schemas), one Nginx in front doing TLS + routing by path prefix
(`/v1/otp/*` → auth-service, `/v1/wholesaler/*`, `/v1/retailer/*`,
`/v1/conversations/*` → commerce-service, `/v1/notifications/*` →
notification-service). The client only ever talks to Nginx's single public
hostname — it has no idea there are four services behind it, and that's the
point: services can be split, merged, or rewritten without the client's
`EXPO_PUBLIC_API_URL` ever changing.

One routing detail specific to chat: `/v1/ws` (the WebSocket upgrade,
handled by commerce-service — see its README's "Real-time chat" section)
needs Nginx configured with `proxy_set_header Upgrade $http_upgrade;` and
`proxy_set_header Connection "upgrade";` on that location block, or the
handshake fails silently. This is the one place in `app/deploy/nginx/*.conf`
that needs more than a plain `proxy_pass`.

## 2. Environment configuration (already built, client-side)

`app/.env.development` / `app/.env.production` set `EXPO_PUBLIC_API_URL` —
Expo inlines this into the JS bundle at build time. Every `services/*.service.ts`
file imports the single shared `apiClient` from `app/src/lib/api/client.ts`,
which reads this base URL — **no service file constructs its own URL or
axios instance**. Point it at:

- Dev: `http://<your-LAN-IP>:8080` (Nginx dev config) or directly at a
  single service's port while building just that one, e.g. `:8081` for
  auth-service alone.
- Prod: `https://api.yourdomain.com` (see `app/deploy/nginx/api.yourdomain.com.conf`).

## 3. Auth integration (the client side is already fully built)

The client already implements the harder half of this — single-flight token
refresh — assuming a specific contract from `auth-service`. Build the
backend to match it, not the other way around:

| Client file | What it already does |
| --- | --- |
| `app/src/lib/security/tokenStorage.ts` | Access + refresh token pair in `expo-secure-store` (Keychain/Keystore) |
| `app/src/lib/api/refreshLock.ts` | Ensures exactly one `POST /v1/refresh` call in flight no matter how many requests 401 at once |
| `app/src/lib/api/client.ts` | Injects `Authorization: Bearer <accessToken>` on every request; on a `401`, triggers the refresh lock, retries once with the new token, clears tokens if refresh itself fails |

### Contract auth-service must satisfy

| Call | Client trigger | Request | Response |
| --- | --- | --- | --- |
| `POST /v1/otp/send` | `authService.sendOtp(mobileNumber)` | `{ mobileNumber }` | `{ }` (client no longer expects an OTP echoed back once this is real — `devOtp` in `SendOtpResult` is a dummy-only field, drop it) |
| `POST /v1/otp/verify` | `authService.verifyOtp(mobileNumber, otp)` | `{ mobileNumber, otp }` | `{ accessToken, refreshToken, verified: true }` on success; `{ verified: false }` (still `200`, not an error status — the client checks the field) on wrong code |
| `POST /v1/refresh` | `refreshLock.ts`'s `refreshOnServer` | `{ refreshToken }` | `{ accessToken, refreshToken }` — **rotate** the refresh token every call (see `auth-service/README.md`'s reuse-detection note); the client immediately persists whatever comes back |
| `POST /v1/profile` | Not yet wired client-side — `BusinessProfileScreen` currently only writes to local Zustand stores | `{ role, ...roleSpecificFields }` per role, see below | `{ }` |

### Business profile payload shapes (from `app/src/features/{wholesaler,retailer}/types.ts`)

```ts
// role: "wholesaler"
{ businessName: string, gstin: string, address: string }

// role: "retailer"
{ shopName: string, ownerName: string, address: string }
```

## 4. Commerce integration — function-by-function map

Every function in the two dummy commerce services, mapped to
`commerce-service`'s endpoints (full contract in `commerce-service/README.md`):

| Client file : function | Endpoint | Notes |
| --- | --- | --- |
| `wholesaler.service.ts : getDashboardStats` | `GET /v1/wholesaler/dashboard` | Returns `DashboardStats` shape exactly |
| `wholesaler.service.ts : getSubscription` / `subscribe` | `GET` / `POST /v1/wholesaler/subscription*` | `subscribe` will eventually need a payment webhook step — out of scope until a payment gateway is chosen |
| `wholesaler.service.ts : getProducts` / `addProduct` | `GET` / `POST /v1/wholesaler/products` | `NewProduct` (no `id`/`sellerId`) in, full `Product` back |
| `wholesaler.service.ts : getRetailers` / `addRetailer` / `removeRetailer` | `/v1/wholesaler/retailers*` | `addRetailer` creates a `retailer_connections` row with `status: 'pending'`, per the bulk-messaging HLD's `onboarding_source` pattern |
| `wholesaler.service.ts : getOrders` / `acceptOrder` / `rejectOrder` / `markDelivered` | `/v1/wholesaler/orders*` | `rejectOrder(id, reason)` — reason is one of `REJECT_REASONS`, stored and shown to the retailer |
| `retailer.service.ts : getDashboardStats` | `GET /v1/retailer/dashboard` | `notificationsCount` here should come from `notification-service`'s unread-count endpoint, not be duplicated in commerce-service — see §5 |
| `retailer.service.ts : getWholesalers` | `GET /v1/retailer/wholesalers?radiusKm=` | Needs the retailer's stored geo point — resolved server-side from their profile, not passed by the client |
| `retailer.service.ts : getProducts` | `GET /v1/wholesalers/:id/products` | Public catalogue read — any logged-in retailer, not just connected ones (matches "Browse nearby wholesalers" being open discovery) |
| `retailer.service.ts : getMyOrders` / `placeOrder` / `cancelOrder` | `/v1/retailer/orders*` | `placeOrder(wholesalerId, items: CartItem[])` — client sends product IDs + quantities only; **server computes price and total**, per `commerce-service/README.md`'s money section — never trust the client's cached `CartItem.price` |

### Cart is entirely client-side, on purpose

`app/src/features/retailer/store/useCartStore.ts` holds the cart in local
Zustand state, not synced to the server until "Place order" is tapped. There
is no `POST /v1/retailer/cart` endpoint and there shouldn't be — a cart isn't
durable data worth a round trip per item added; it only becomes a real
resource (an order) at checkout.

## 5. Notification integration (small today, room to grow)

The client's current UI only surfaces a **bell-icon unread count** in
`DashboardHeader` (fed by `RetailerDashboardStats.notificationsCount`) — the
fuller notification feed screen described in `notification-service/README.md`
was designed but isn't wired into a screen in the current build. Build the
backend to the full contract anyway (feed + unread-count + mark-read); the
client needs only one more endpoint call to light up a real feed screen
later, and the bulk-messaging HLD's `campaign_id` column already assumes
this table exists.

| Client need today | Endpoint |
| --- | --- |
| Unread count for the bell badge | `GET /v1/notifications/unread-count` |
| (future) Full feed screen | `GET /v1/notifications`, `POST /v1/notifications/:id/read` |

## 6. Chat integration (client feature not built yet)

Unlike auth/commerce/notifications, there's no dummy chat feature in
`app/src/features/` to swap out — this is new client work, not a cutover.
Chat is served by `commerce-service` (see its README's "Real-time chat"
section for the full design — data model, WebSocket frame shapes, staged
scaling), not a separate service — from the client's point of view this
changes nothing except that chat calls share the same base URL and auth
token as every other commerce call. In short: `GET/POST /v1/conversations`
and `GET /v1/conversations/:id/messages` are plain REST (history), and
`GET /v1/ws?token=` is a WebSocket for live delivery — the client needs a
new `src/features/chat/` following the same `services/hooks/store` layering
as every other feature, plus one `useChatSocket` hook owning the WebSocket
connection lifecycle (reconnect on token refresh, reconnect on app
foreground).

## 7. Error handling & what the client already assumes

- **Every commerce/notification request** goes through the same `apiClient`
  as auth calls, so a `401` anywhere triggers the same single-flight refresh
  — no service needs its own auth error handling beyond returning a plain
  `401` on an invalid/expired token.
- **Validation errors** should be `422` with a body the client can show
  directly: `{ "error": "human-readable message" }`. The client's existing
  form-validation patterns (`BusinessProfileScreen`, `AddProductScreen`)
  already show inline errors per field client-side — a server-side `422` is
  the backstop for validation the client didn't (or couldn't) check itself,
  not the primary UX.
- **The client does not currently implement retry/offline queuing** for
  these commerce calls (an earlier, more elaborate offline-outbox design was
  simplified out of the current build) — a failed request just shows an
  error and lets the user retry manually. Don't over-build server-side
  idempotency machinery beyond what's listed in `commerce-service/README.md`
  (order placement) until the client actually re-adds offline queuing.

## 8. Cutover checklist (per service, when it's ready)

1. Read this document's mapping table for that service.
2. Rewrite only the function *bodies* in the corresponding
   `app/src/features/*/services/*.service.ts` file to call `apiClient`
   instead of returning dummy data — **do not change function signatures**,
   since every hook/screen above it is written against the current ones.
3. Delete the file's dummy in-memory arrays/state.
4. Remove any now-unused dummy-only fields from `types.ts` (e.g. `devOtp`).
5. Run the app against the real service in dev (`EXPO_PUBLIC_API_URL`
   pointed at it) and walk every screen that touches it once, per this
   repo's "test in the actual app, not just types" convention.
6. Leave every other service's dummy file untouched — cut over one service
   at a time; there's no dependency forcing you to do them together.
