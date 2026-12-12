# HLD: Bulk supplier onboarding + bulk/campaign messaging

**Status**: design only — nothing here is scaffolded yet, same as the rest of
`backend/`. This extends `auth-service` and `notification-service` (no new
service) and stays inside the existing Go + Gin + PostgreSQL constraint from
the top-level `README.md` — no queue, no Redis, no third-party SMS/push
provider, until a stated threshold below actually forces one.

## What this is for

Two related capabilities, both admin-triggered (not something an ordinary
wholesaler/retailer does from the app):

1. **Bulk supplier onboarding** — add many wholesale suppliers into the
   system at once (e.g. from a spreadsheet of businesses you've signed up
   offline), instead of each one going through the app's mobile+OTP signup
   themselves.
2. **Bulk / campaign messaging** — send one message to many users at once
   (e.g. "GST filing reminder" to every wholesaler, or "new feature" to
   everyone in Ahmedabad), instead of the one-notification-at-a-time model
   `notification-service` already has.

## Design principle for this whole document

**Built for 1000 users today, not rebuilt at 10,000.** The two things that
usually force a rewrite are (a) hardcoding "one row per request" logic that
can't be swapped for something async later, and (b) reaching for a message
queue on day one when Postgres alone is fine for years. This design avoids
both: every fan-out operation sits behind one interface so the *implementation*
can change from synchronous to background-job to queue-backed without the
HTTP layer or data model ever changing, and each stage below only exists
because a concrete, named threshold was crossed — not because it might be
needed someday.

## Where this lives

| Capability | Service | Why |
| --- | --- | --- |
| Bulk supplier import | `auth-service` | It already owns `users` + `wholesaler_profiles` — importing suppliers is just creating those rows in bulk, not a new domain |
| Campaigns (bulk messaging) | `notification-service` | It already owns the notification feed and its delivery/read tracking — a campaign is "one message, fanned out to many recipients," the same table shape with one extra column |

No fourth service. A dedicated "campaign service" or "import service" would
be premature at this scale and would just mean two more `go.mod`s to keep in
sync for no real isolation benefit yet.

## 1. Bulk supplier import (`auth-service`)

### Flow

```
Admin uploads CSV/JSON
        │
        ▼
POST /v1/admin/suppliers/bulk-import  (admin-authed)
        │
        ▼
Parse + validate every row FIRST (no partial parse-as-you-go)
        │
        ▼
Chunk into batches of 500 rows
        │
        ▼
Per batch: one multi-row INSERT ... ON CONFLICT DO NOTHING,
wrapped in a transaction (mobile_number is the natural dedupe key)
        │
        ▼
Return a report: { imported: N, skipped_duplicates: N, row_errors: [...] }
```

### Data model additions

```sql
-- users and wholesaler_profiles already exist per auth-service's own HLD.
-- Add two columns to distinguish a bulk-imported supplier from one who
-- signed up themselves:

ALTER TABLE users
  ADD COLUMN onboarding_source text NOT NULL DEFAULT 'self_signup',
    -- 'self_signup' | 'bulk_import'
  ADD COLUMN status text NOT NULL DEFAULT 'active';
    -- 'active' | 'pending_invite' — bulk-imported suppliers start
    -- 'pending_invite' until they actually verify OTP and log in once;
    -- this is what makes an import idempotent AND lets the dashboard show
    -- "invited, not yet active" separately from real usage.
```

### Row validation rules

- `mobile_number`: required, E.164-able 10-digit number, the dedupe key.
- `business_name`, `gstin`: required, same validation as the app's own
  signup form (reuse that validator — don't fork a second copy of the GSTIN
  regex).
- A row with an invalid GSTIN or a duplicate mobile number in the SAME file
  is reported as a `row_error`, not silently dropped and not aborting the
  whole batch — one bad row in a 1000-row CSV should not fail the other 999.

### Why this scales without changes

1000 rows chunked at 500/batch is two INSERT statements, each taking single-digit
milliseconds. At 100,000 rows (200 batches) the whole import still finishes
in well under a minute synchronously inside the HTTP request — **no background
job needed for import specifically**, because it's a one-off admin action, not
a hot path. If imports ever get large enough to worry about HTTP timeouts
(genuinely large files, rare), the fix is returning a `job_id` immediately and
polling `GET /v1/admin/suppliers/import-jobs/:id` — the same "async job" shape
described in the campaign section below, reused rather than invented twice.

## 2. Bulk / campaign messaging (`notification-service`)

### Data model additions

```sql
-- notifications table already exists per notification-service's own HLD.
-- Add:

CREATE TABLE campaigns (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  created_by    uuid NOT NULL,          -- admin user id
  title         text NOT NULL,
  message       text NOT NULL,
  audience      jsonb NOT NULL,         -- see "Audience targeting" below
  status        text NOT NULL DEFAULT 'draft',
    -- 'draft' | 'sending' | 'sent' | 'failed'
  recipient_count integer,               -- filled in once audience is resolved
  created_at    timestamptz NOT NULL DEFAULT now(),
  sent_at       timestamptz
);

-- Reuses the existing notifications table rather than inventing a parallel
-- "campaign_recipients" table — a campaign notification IS a notification,
-- just with a campaign_id so delivery/read stats can be queried per campaign.
ALTER TABLE notifications
  ADD COLUMN campaign_id uuid REFERENCES campaigns(id);

-- The idempotency guarantee for the whole design: fan-out can be retried
-- (a crashed worker, a redeployed pod) without ever double-inserting.
CREATE UNIQUE INDEX ON notifications (campaign_id, user_id)
  WHERE campaign_id IS NOT NULL;

CREATE INDEX ON notifications (campaign_id);
```

### Audience targeting

Keep this a **small fixed set of filters**, not a general query language —
every filter is a WHERE clause the fan-out query already knows how to build,
so there's no risk of an admin constructing something that full-table-scans:

```json
{
  "role": "wholesaler",        // optional: "wholesaler" | "retailer" | null (both)
  "city": "Ahmedabad",          // optional, exact match against the profile's city
  "status": "active",           // optional: excludes pending_invite by default
  "user_ids": ["uuid", "uuid"]  // optional: explicit list, overrides role/city if present
}
```

### Fan-out — the part that has to scale

```
POST /v1/admin/campaigns/:id/send
        │
        ▼
Resolve audience -> list of user_ids  (one SELECT against users + profiles)
        │
        ▼
campaigns.status = 'sending', recipient_count = len(user_ids)
        │
        ▼
CampaignSender.Send(campaignID, userIDs)   <-- the ONE interface that changes
        │                                       across the scaling stages below
        ▼
campaigns.status = 'sent', sent_at = now()
```

`CampaignSender` is a Go interface with one method:
`Send(ctx, campaignID uuid, recipientIDs []uuid) error`. The HTTP handler,
the `campaigns` table, and the RN app's notification feed **never change**
across the stages below — only which struct implements this interface does.

### Staged scaling — build stage 0 now, move up only when the trigger fires

| Stage | Trigger to move here | Implementation | New infra? |
| --- | --- | --- | --- |
| **0 — now** | Default. Up to a few thousand recipients per campaign, occasional sends. | `Send()` runs synchronously inside the HTTP request: chunk `recipientIDs` into batches of 1000, one multi-row `INSERT INTO notifications (...) VALUES (...), (...), ... ON CONFLICT DO NOTHING` per batch, whole thing in one transaction. A 1000-recipient campaign is one INSERT, finishes in milliseconds. | None — Postgres only |
| **1 — tens of thousands of recipients, or sends taking long enough to risk an HTTP timeout** | `Send()` instead does one `INSERT INTO campaign_jobs (campaign_id, status) VALUES (...)` and returns immediately; a goroutine ticker in the same service polls `campaign_jobs WHERE status = 'queued'` every few seconds and does the batched insert work from Stage 0 in the background. The API becomes "202 Accepted, poll for status" instead of synchronous. | None — still just Postgres, now with one extra table acting as a job queue |
| **2 — you run more than one instance of `notification-service`** | Same as Stage 1, but the poller claims a job with `SELECT ... FROM campaign_jobs WHERE status='queued' FOR UPDATE SKIP LOCKED LIMIT 1` so two instances never process the same campaign twice. | None — this row-locking pattern is a real, production-grade job queue built entirely out of Postgres; a huge fraction of companies never need to go past this stage |
| **3 — hundreds of thousands+ recipients per campaign, AND you've added an external channel (SMS/WhatsApp/push) with real per-second rate limits from the provider** | Only now does a real queue (SQS, Redis Streams, etc.) earn its place — because the problem has changed from "insert rows fast" (Postgres's job) to "throttle calls to a rate-limited third party" (a queue's job). | Yes — and only here |

**Do not build Stage 2 or 3 for 1000 users.** Stage 0 handles this app's
current scale with room to spare; the table above exists so that when growth
actually happens, the next engineer (possibly you, six months from now) has a
map instead of a rewrite.

### API endpoints

| Method | Path | Purpose |
| --- | --- | --- |
| `POST` | `/v1/admin/campaigns` | Create a campaign in `draft` status (title, message, audience filter) |
| `GET` | `/v1/admin/campaigns/:id` | Status, `recipient_count`, and read-rate (`count(read_at IS NOT NULL)` over `notifications WHERE campaign_id = :id`) |
| `POST` | `/v1/admin/campaigns/:id/send` | Resolves the audience and triggers fan-out (Stage 0: synchronous; Stage 1+: returns immediately, poll `GET` for status) |
| `GET` | `/v1/admin/campaigns` | List campaigns, newest first |

### Admin auth

Bulk-import and campaign endpoints are **not** reachable with a normal
wholesaler/retailer session token — they need their own admin auth, kept
deliberately minimal at this scale: a small `admin_users` table with its own
mobile+OTP or email+password login (reuse `auth-service`'s existing OTP
machinery — don't build a second login system), and a middleware that checks
`role = 'admin'` before any `/v1/admin/*` route. Never gate this on a shared
secret baked into the RN app — that secret would ship inside the client
binary and be trivially extractable.

## Testing priorities

1. **Audience-filter → SQL predicate** is a pure function (`jsonb` filter in,
   `WHERE` clause + args out) — table-test this heavily, since a bug here is
   "sent a campaign to the wrong 1000 people," not a cosmetic issue.
2. **Fan-out idempotency**: sending the same campaign's `Send()` twice (a
   retried request, a redeployed pod mid-job) must not create duplicate
   notifications — test this against the real `ON CONFLICT DO NOTHING` +
   unique index, not a mocked repository, since the guarantee lives in the
   SQL constraint.
3. **CSV row validation** is pure and framework-free — test malformed GSTIN,
   duplicate mobile numbers within one file, and duplicate mobile numbers
   against existing users, independently of the DB-writing code.
4. **Partial-failure reporting**: one bad row in a 1000-row import must not
   abort the other 999 — this is the single most important bulk-import
   behavior to get right and the easiest to accidentally regress.
