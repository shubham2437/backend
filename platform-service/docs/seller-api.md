# Seller API: store, catalog, inventory

Everything a seller needs to add items and keep stock. All routes are under `/api/v1`, need `Authorization: Bearer <access token>`, and answer in the usual envelope (`status`, `data` / `error`, `request_id`, ...).

Money is always a decimal **string** (`"50.00"`), never a number. Quantities are whole numbers in the product's `unit`. Timestamps are RFC 3339 UTC.

## Who can call these

`store.RequireSeller` resolves the caller's business **from the session**, never from the request, and lets through only an **active** business of type `seller` or `both`.

| Situation | Answer |
| --- | --- |
| No/invalid token | 401 |
| No business registered, buyer-only, or business not active | 403 |
| Catalog routes before the store exists | 404 `create your store first` |
| An id that belongs to another seller, or does not exist, or is malformed | 404 (the same, so ids cannot be probed) |

## The seller's first steps

```
POST /business                      register as seller          (existing)
POST /store                         open the store (starts "draft")
POST /inventory/warehouses          add a godown / shop
POST /catalog/products              add an item (+ its default variant)
PUT  /inventory/stock/{v}/{w}/opening   first count
POST /catalog/products/{id}/publish
```

A store can only go `active` (visible to buyers) once the business is `verified`; until then everything else works.

## Store

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/store` | `{name, slug?, tagline?, min_order_value?, accepts_orders?}`. One store per business (409 otherwise). Slug derived from the name if omitted. |
| GET | `/store` | |
| PATCH | `/store` | Any of the create fields plus `banner_key`, `status`. Send `""` to clear `tagline` / `min_order_value`. Status: `draft -> active <-> paused`, any -> `closed` (final). `active` needs a verified business (403). |
| POST | `/store/sections` | `{name, sort_order?}` shelves inside the store. Names unique ignoring case. |
| GET | `/store/sections` | |
| PATCH | `/store/sections/{id}` | |
| DELETE | `/store/sections/{id}` | Products stay in the store, unshelved. |

## Catalog

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/catalog/categories` | The global tree, flat. A product needs a `category_id` from here. |
| POST | `/catalog/products` | Creates a **draft** product and its **default variant** in one transaction. |
| GET | `/catalog/products` | `?status=&section_id=&q=&sort=newest&limit=&offset=` (`sort=newest` = most recently listed first). Each row has the default variant's price and the stock summary. |
| GET | `/catalog/products/{id}` | Product, all variants (with price tiers and stock), attributes. |
| PATCH | `/catalog/products/{id}` | Product fields only. `unit` cannot change while the product has stock. |
| DELETE | `/catalog/products/{id}` | Soft delete. 409 while any variant has stock. |
| POST | `/catalog/products/{id}/publish` `/pause` `/archive` | Idempotent. Publishing needs an active variant. |
| PUT | `/catalog/products/{id}/attributes` | Replaces the whole spec table. |
| POST | `/catalog/products/{id}/variants` | `{sku?, options?, mrp?, base_price, track_stock?, price_tiers?, is_active?, is_default?}` |
| PATCH | `/catalog/products/{id}/variants/{vid}` | `is_default: true` makes it the default (the old one is demoted). |
| DELETE | `/catalog/products/{id}/variants/{vid}` | Not the default; 409 while it has stock. |
| PUT | `/catalog/products/{id}/variants/{vid}/tiers` | Replaces the bulk-price list. |

Create example:

```json
POST /catalog/products
{
  "title": "Sugar 1kg pack", "category_id": "…", "section_id": "…",
  "brand": "Sweet Co", "hsn_code": "1701", "gst_rate": "5", "unit": "pack", "moq": 6,
  "variant": {
    "sku": "SUG-1KG", "base_price": "50.00", "mrp": "55.00", "track_stock": true,
    "price_tiers": [{"min_qty": 50, "price": "46.00"}, {"min_qty": 200, "price": "42.50"}]
  },
  "attributes": [{"key": "Pack", "value": "1 kg"}]
}
```

Rules: `base_price <= mrp`; tier prices never rise with quantity and never exceed the base price; `gst_rate` is one of 0, 0.25, 3, 5, 12, 18, 28; `hsn_code` is 4-8 digits; SKU is unique within a product (generated if omitted); the slug comes from the title (a clash adds a short suffix). `track_stock: false` means make-to-order: always orderable, no stock rows.

Product images are not part of this API yet (they need the private bucket and signed-URL upload).

## Inventory

Three numbers per variant per warehouse: `on_hand`, `reserved` (promised to placed orders), and `available = on_hand - reserved`. Every change writes a ledger line with the balance after it.

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/inventory/warehouses` | `{name, code?, address_id \| address{…}, is_default?}`. Give an existing warehouse/shop address, or a new address. The first warehouse is the default. |
| GET | `/inventory/warehouses` · `/{id}` | |
| PATCH | `/inventory/warehouses/{id}` | `name`, `code`, `is_active`, `is_default: true`. |
| DELETE | `/inventory/warehouses/{id}` | Only when empty: no stock, no draft receipts, not the default while others exist. |
| GET | `/inventory/stock` | `?warehouse_id=&variant_id=&q=&low=true&limit=&offset=` |
| GET | `/inventory/stock/{variant}/{warehouse}` | |
| PUT | `/inventory/stock/{variant}/{warehouse}/opening` | `{quantity, reorder_level?}`. **Once** per pair (409 after). |
| PATCH | `/inventory/stock/{variant}/{warehouse}` | `{reorder_level}`; `0` = no early warning. |
| POST | `/inventory/adjustments` | `{variant_id, warehouse_id, quantity (±) \| counted, reason, note?}` — exactly one of `quantity` / `counted`. `reason`: `damaged expired lost found count_correction other` (a `counted` recount is always `count_correction`). A decrease may not dig into reserved stock (409). |
| GET | `/inventory/movements` | The ledger, newest first. `?variant_id=&warehouse_id=&kind=`. |
| POST | `/inventory/receipts` | Draft stock-in: `{warehouse_id, supplier_name?, supplier_invoice_no?, received_on?, note?, items:[{variant_id, quantity, unit_cost?}]}`. Moves nothing yet. |
| GET | `/inventory/receipts` · `/{id}` | `?status=&warehouse_id=` |
| PATCH | `/inventory/receipts/{id}` | Draft only. `items`, if present, replaces them all. |
| POST | `/inventory/receipts/{id}/post` | Stock goes up, `avg_cost` is re-weighted, ledger lines written. Then read-only. |
| POST | `/inventory/receipts/{id}/cancel` | Draft only. |
| GET | `/inventory/reports/valuation` | Per warehouse: units and `on_hand x avg_cost`. |

A posted receipt is never edited; a mistake is fixed with an adjustment. `avg_cost` is the weighted average `(on_hand x avg_cost + qty x unit_cost) / (on_hand + qty)`.

### Why stock cannot be oversold

Every write is one guarded `UPDATE ... WHERE on_hand + delta - reserved >= 0` that returns the new balances; the ledger line is built from that result in the same transaction. Nothing is read first and written after, so two simultaneous requests cannot both take the last unit. `CHECK (reserved <= on_hand)` is only the last line of defence, and the ledger table refuses `UPDATE` / `DELETE` with a trigger. `TestNoOverselling` fires 30 parallel requests at 10 units and expects exactly 10 to succeed.

## Buyers and invites (network)

A seller adds a buyer by **inviting** them; the buyer **accepts**; that creates a **connection**, one row per seller and buyer for life. Suspending or removing only changes its status, so notes survive and a returning buyer is restored, not duplicated. Every change is written to `network.iam_binding_events`.

| Status in the API | Meaning |
| --- | --- |
| `active` | the buyer can see the store and order |
| `suspended` | paused by the seller (DB status `blocked`): no access, and they cannot reconnect themselves. The buyer is not told why |
| `removed` | disconnected (DB `disconnected`); the seller can reconnect them or invite them again |

Seller (needs a seller business; creating an invite also needs a store):

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/network/buyers` | `?status=active,suspended` (default) \| `removed` \| `all`, `?q=` (name, phone, label, owner), `limit`, `offset`. Each buyer has `buyer_user_id`: who to chat with. |
| GET / PATCH | `/network/buyers/{id}` | PATCH `{label, note}`: your private name and note for them. |
| POST | `/network/buyers/{id}/suspend` `/unsuspend` `/remove` `/reconnect` | Optional `{reason}` on suspend and remove. Repeating an action is a no-op; an impossible one is 409. |
| POST | `/network/invites` | `{channel: phone\|email\|link, phone?, email?, name?, message?, expires_in_days?, max_uses?}`. The response carries the one-time `token` (it cannot be shown again). `max_uses` applies to links. Duplicate pending invite, or someone already your buyer: 409. |
| GET | `/network/invites` | `?status=pending` (default) \| accepted \| declined \| revoked \| expired \| all |
| POST | `/network/invites/{id}/revoke` | |

Buyer (needs a buyer business):

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/network/invites/pending` | Invites addressed to my **verified** phone or email. An unverified number cannot claim an invite just by being typed in. |
| POST | `/network/invites/{id}/accept` \| `/decline` | Only for an invite addressed to me; anything else is 404. |
| POST | `/network/invites/accept` | `{token}`: the secret code of a link (or any) invite. A suspended buyer gets 403. |
| GET | `/network/sellers` | The sellers I am connected to, with `seller_user_id` for chat. Removed or suspended connections are not listed, except with `?include_ended=true` (then with `status: "ended"`, never saying which) — the chat inbox uses that for names. `id` is the connection id chat is opened with. |

A shared link works exactly `max_uses` times even when many buyers use it at the same moment (`TestNetworkLinkUsedConcurrently`).

## Storefront (buyer side)

What a connected buyer sees of a seller's store. A buyer needs an `active` connection and the store
must be live; anything else, including a bad id, is a plain `404`.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/stores/{store_id}` | The store page: name, slug, tagline, banner, minimum order, accepts orders, the business name and logo, and its shelves. |
| GET | `/stores/{store_id}/products` | `?section_id=&page=` (20 per page). Live products with the buyer's price and a stock **status**. |
| GET | `/stores/{store_id}/products/{product_id}` | One product: variants, bulk tiers, attributes, media keys, priced for this buyer. |

Prices are the buyer's: a special price if the seller set one (`special_price: true`, and no bulk
tiers), otherwise the base price. Stock is only ever `in_stock`, `low_stock` or `out_of_stock`.
Everything shared between buyers is cached (see the README's cache plan); the price and the
stock status are the only per-buyer / per-moment parts and are applied on every request.

## Analytics (home screen)

`GET /api/v1/analytics/overview?period=7d|30d|90d&by=revenue|units` (seller only; defaults `30d`, `revenue`). One call returns everything the home screen shows, read in a single read-only transaction so the parts agree:

| Field | Meaning |
| --- | --- |
| `summary` | `orders` (all placed), `new_orders` (waiting for the seller), `confirmed_orders`, `revenue`, `delivered_revenue`, `average_order_value`, `units_sold`, `active_buyers`, `live_products`, `unsold_products`, `previous` (the equally long period before) and `change` (percent vs previous; `null` when there is nothing to compare with) |
| `daily` | one point per day (India time), zero-filled: `{date, orders, revenue}` |
| `status_breakdown` | orders and amount per status in the period |
| `best_sellers` | top 5 products: `units_sold`, `revenue`, `orders`, `buyers`, `share_of_revenue`, `previous_units` and `trend` (`up`, `down`, `flat`, `new`); `by` picks the ranking |
| `top_buyers` | top 5 buyers by revenue |
| `stock_alerts` | up to 8 live, stock-tracked variants that are out or low, most urgent first, with `sold_last_30_days` and `days_of_cover` |

**Definitions.** Amounts are ex-GST decimal strings, so a product's revenue adds up to the order totals. A *sale* is an order that is `accepted`, `packed`, `dispatched` or `delivered`: `placed` is still a request, `rejected` / `cancelled` never happened. The period is the last N calendar days in India time including today. It reads `commerce.orders` and `order_items` (snapshots), so editing a product never rewrites history. Orders have no endpoints yet, so until the ordering flow exists the figures are empty for a real seller.

## Chat

Runs as its own service (port 10083, `cmd/chat`) with the same sign-in. Responses are plain JSON, not the platform envelope. `/api/v1/chat/...`:

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/conversations` | `{binding_id}` returns the caller's view of that connection's conversation (404 if it is not theirs). The `id` of a buyer (seller side) or seller (buyer side) in the network lists is the binding id. |
| GET | `/conversations` | The inbox, most recent first (`?archived=true` for the archive): `status`, `my_role`, `peer_business_id`, `peer_online`, `last_message_preview`, `last_message_at`, `last_sender_business_id`, `muted_until`, `archived_at`, `unread`. |
| GET | `/conversations/{id}/messages` | Newest first; `?limit=` and `?before_seq=` to walk back. With `?after_seq=N`: everything newer than N, oldest first (use it to catch up after a missed live event). |
| POST | `/conversations/{id}/messages` | `{client_msg_id (uuid, required), kind?: text\|product, body, payload?, reply_to_id?}`. A `product` card needs `payload` `{product_id, title, price, variant_id?, image_key?}` (a snapshot; chat cannot check it against the catalog) and takes `body` as an optional caption. Sending the same `client_msg_id` again returns the original message. 409 when the conversation is read-only. Also pushed to live WebSockets. |
| POST | `/conversations/{id}/read` | Marks the thread read up to `{up_to_seq}` or, with no body, everything so far. |
| PUT | `/conversations/{id}/mute` | `{until: <RFC 3339 time in the future> \| null}`; per business, purely a client hint (delivery continues). |
| PUT | `/conversations/{id}/archive` | `{archived: true\|false}`; per business. A new message un-archives it. |
| POST | `/messages/{id}/report` | `{reason: spam\|abuse\|fraud\|other, note?}` reports the other side's message for admin review. |
| POST | `/conversations/{id}/typing` | `{typing: true\|false}`: send `true` every couple of seconds while typing; it lapses after 5 s. |
| GET | `/conversations/{id}/typing` | `{typing}`: is the other person typing now? |
| GET | `/presence?ids=a,b,c` | `{online: {id: true}}` for up to 100 account ids (absent = not online). |
| GET | `/ws` | WebSocket for live events (`?access_token=`): `{type: "message"}` and `{type: "typing"}`. A client frame `{type: "typing", conversation_id, typing}` sets typing. |

**Messages** have `seq` (1, 2, 3 … per conversation), `kind` (`text`, `product`, `order`, `system`; `image` and `file` are in the schema but need an upload / signed-URL flow that does not exist yet) and `system` lines (`payload.event` = `connected`, `disconnected`, `reconnected`, `blocked`) that chat writes itself when the connection changes.

**Unread** is `last_seq − last_read_seq` for your business (`chat.participants`; it never moves backwards). Sending a message counts as having read everything before it. A conversation belongs to the two *businesses*; any account that acts for one of them (today its owner) sees it.

**Connection state.** A conversation is `active` while the connection is; once the seller removes or suspends the buyer it is `read_only` (history stays, sending answers 409) and it reopens on reconnect. Chat learns this from the API (`PUT /internal/v1/chat/bindings/{id}`, internal token only) because it cannot read the main database. The same token guards `POST /internal/v1/chat/bindings/{id}/orders` `{order_id, order_no, status, total, sender_business_id}`, which the API will use to post order progress into the thread (one card per order and status; allowed even when the thread is read-only). Nothing calls it yet: orders have no endpoints.

## Errors you will see

| HTTP | `error.code` | Typical cause |
| --- | --- | --- |
| 400 | `InvalidInput` | `details[]` lists `{field, issue}` per bad field |
| 401 | `Unauthorized` / `InvalidToken` | missing or bad token |
| 403 | `Forbidden` | no business, buyer-only, inactive, store not verifiable |
| 404 | `NotFound` | no such id (also: someone else's id) |
| 409 | `Conflict` | duplicate code/SKU/section, wrong state (posted receipt), stock still present |
| 409 | `InsufficientStock` | an adjustment would dip into reserved stock |

## Not built yet

`Reserve` / `Release` / `Consume` for orders (they belong to the commerce module), the `low_stock_alert` and `inventory_reconcile` jobs, transfers between warehouses, batches and expiry, product media, and delivering invites by SMS or email (an invite is found when the person signs in, or by its shared code).

## Testing

```
go test ./...                       unit tests (no database)
PLATFORM_TEST_DATABASE_URL='postgres://main_svc:<pw>@localhost:5438/main_db?sslmode=disable' \
  go test ./internal/api -run 'Seller|Overselling|Concurrent' -v
```

The integration tests drive the real router against Postgres: the full seller flow, tenant isolation (a second seller gets 404 on every id of the first), and concurrent requests for the same stock. They leave their rows behind (the ledger is append-only), so use a development or CI database.
