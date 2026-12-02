# Manual Quota Reset and Quota Reset Requests

- Date: 2026-12-02
- Status: Implemented
- ADR: [0016](../../adr/0016-manual-quota-reset.md)

## Problem

When a key holder exhausts a Key Quota or a Model Quota (e.g. 180M tokens weekly on Opus and on Sonnet), nothing short of waiting for the next reset gives the allowance back. Admins want to reset one quota row early, see how many times each row was reset, be reminded in the dashboard which quotas are exhausted, and let key holders ask for a reset from the portal.

## Decisions (agreed with the user)

- **Quota Reset** = usage of one quota row counts from the reset instant until the end of the running Quota Window. The next reset date does not move. No traffic or report data changes.
- Reset per row: Key Quota, or one Model Quota. A key-level action resets every active row of that key.
- Who resets: admins (dashboard role `admin`). Operators can see resets and requests but cannot reset, approve or reject. (Key editing has no role check today; resets are deliberately stricter.)
- Every reset is recorded, manual or from a request. **Reset Count** = resets of that row in the current window, plus all-time.
- No undo, no cap, no auto-approve, no outbound notifications (email/webhook), no chat command.
- **Quota Reset Request** from the portal, only for an exhausted row, at most one pending per key and row. Approve = Quota Reset now, linked to the request. Reject with optional reason. A pending request whose window ended shows as expired and cannot be approved.
- A direct reset of a row that has a pending request approves that request and links the reset to it.
- Key holders see their own Reset Count and request status, never the admin's name.

## Data

Migrations are idempotent in `internal/db/db.go` `migrate()`.

```sql
CREATE TABLE IF NOT EXISTS quota_resets (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  api_key_id    TEXT    NOT NULL,
  scope         TEXT    NOT NULL,            -- 'key' | 'model'
  model_id      TEXT    NOT NULL DEFAULT '', -- lowercased Model ID for scope 'model', '' for 'key'
  quota_period  TEXT    NOT NULL,
  quota_limit   INTEGER NOT NULL,
  usage_before  INTEGER NOT NULL,            -- usage of the row just before the reset
  reset_at      TEXT    NOT NULL,            -- UTC, timeutil.SQLiteLayout (the floor)
  reset_by      TEXT    NOT NULL,            -- dashboard username
  request_id    INTEGER,                     -- NULL for a direct reset
  note          TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_quota_resets_key ON quota_resets(api_key_id, scope, model_id, reset_at);

CREATE TABLE IF NOT EXISTS quota_reset_requests (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  api_key_id    TEXT    NOT NULL,
  scope         TEXT    NOT NULL,
  model_id      TEXT    NOT NULL DEFAULT '',
  quota_period  TEXT    NOT NULL,
  window_end    TEXT    NOT NULL,            -- UTC; request expires at this instant
  usage_at      INTEGER NOT NULL,
  quota_limit   INTEGER NOT NULL,
  note          TEXT    NOT NULL DEFAULT '', -- key holder's note, max 500 chars
  status        TEXT    NOT NULL,            -- 'pending' | 'approved' | 'rejected' | 'expired'
  reason        TEXT    NOT NULL DEFAULT '', -- rejection reason, max 500 chars
  created_at    TEXT    NOT NULL,
  decided_at    TEXT,
  decided_by    TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_qrr_one_pending
  ON quota_reset_requests(api_key_id, scope, model_id) WHERE status = 'pending';
```

Timestamps are UTC strings in `timeutil.SQLiteLayout`, the same layout as `traffic_logs.timestamp`, so string comparison orders them.

## Usage counting

All quota usage goes through the existing functions in `internal/traffic`; each one applies the floor in SQL, so the proxy, `/v1/quota`, the portal, `/quota` chat command, Quotas page and dashboard card agree without caller changes:

- `GetQuotaUsage` (Key Quota): rows with `timestamp >= max(window start, latest reset_at for (key, 'key', ''))`.
- `GetModelQuotaUsage` and `GetModelUsageSince` (Model Quotas): per Model ID, `timestamp >= max(window start, latest reset_at for (key, 'model', lower(model_id)))`.

Window start and next reset still come only from `traffic.CalcQuotaWindow` (ADR 0010); the floor never moves `reset_at`.

## API

Dashboard (session auth, registered in `cmd/nineguard/main.go`). `POST` routes return 403 for non-admin users; `GET` routes are open to every dashboard user:

| Method | Path | Body / result |
|---|---|---|
| `POST` | `/api/v1/keys/{id}/quota-resets` | `{"scope":"key"\|"model"\|"all","model_id":"...","note":"..."}` → `201 {"resets":[QuotaReset...]}`. `all` resets every active row. 404 unknown key, 400 unknown row or no quota. |
| `GET` | `/api/v1/keys/{id}/quota-resets` | History, newest first, max 100: `{"resets":[QuotaReset...]}` |
| `GET` | `/api/v1/quota-reset-requests?status=pending` | `{"requests":[QuotaResetRequest...]}`; `status` optional, default all, newest first, max 200. Each item carries `key_name` and `expired` (computed). Requests of deleted keys are omitted. |
| `POST` | `/api/v1/quota-reset-requests/{id}/approve` | `200 {"reset":QuotaReset}`. 409 if not pending or expired. |
| `POST` | `/api/v1/quota-reset-requests/{id}/reject` | `{"reason":"..."}` → `200`. 409 if not pending. |

Key holder (API key auth, handled in the proxy next to `GET /v1/quota`; covered by CORS for `/v1/*`):

| Method | Path | Body / result |
|---|---|---|
| `POST` | `/v1/quota/reset-requests` | `{"scope":"key"\|"model","model_id":"...","note":"..."}` → `201 {"request":QuotaResetRequestPublic}`. 409 `{"error":{"code":"not_exhausted"}}` when usage < limit; 409 `already_pending`; 400 unknown row. Stale pending rows of that key and row whose `window_end <= now` are set to `expired` in the same transaction before the insert. |

`QuotaResetRequestPublic` has no `decided_by`. Status values exposed: `pending`, `approved`, `rejected`, `expired` (`expired` also when stored `pending` and `window_end <= now`).

Existing responses gain fields:

- `keys.ModelQuota` (used for Model Quotas and the Key Quota object of the Quotas overview): `reset_count` (this window), `reset_total`.
- `/v1/quota` `ClientKeyBudget` and model rows: `reset_count`, `reset_total`, `request` (latest request of this row in the current window: `{id,status,reason,created_at}`, omitted when none).
- `QuotaOverview.Summary`: `pending_requests`.

## UI

Dashboard:

- **Dashboard → existing "Quotas near limit" card** (`loadQuotaCard` in `views/dashboard.js`), renamed **"Quotas needing attention"**: pending requests first (key, row, usage/limit, note, age, Approve / Reject), then exhausted rows without a request (Reset). Rows at the warn percent show as "near limit" without an action. The card stays hidden when there is nothing to show, as today. Approve / Reject / Reset buttons render only for admins.
- **Quotas page**: each row shows `Reset N× this window` (and `N total` in its tooltip) when N > 0; row menu gains **Reset quota…**; key row menu gains **Reset all quotas…**; a **History** dialog lists `quota_resets` (time, row, usage before, limit, by, source Admin / Request, note).
- **Confirmation dialog**: "Reset Opus 5.5 for <key>? Usage 180,000,000 / 180,000,000 this week. Counting restarts now; the next reset stays <date>." Optional note. Button: **Reset quota**.
- **Nav badge**: the Quotas nav item shows the count of pending requests (hidden at 0). There is no polling today: the count is fetched from `GET /api/v1/quota-reset-requests?status=pending` on route change, at most once per 60 s, and right after an approve or reject.

Portal:

- Each exhausted row shows **Request reset** (optional note, max 500 chars). Pending: "Reset requested · waiting for admin". Rejected: "Request declined" + reason, and the button returns. Approved: the row's normal meter after reset. Expired requests are not shown.
- Rows show `Reset N× this period` when N > 0.

Copy is English in the dashboard and portal, like the existing UI.

## Out of scope

Auto-approve rules, bonus/top-up allowance, outbound notifications, `/reset` chat command, undo.

## Verification

- `CGO_ENABLED=0 go test -tags server ./...`, `CGO_ENABLED=0 go build -tags server ./...`, `node --test web/jstest/*.mjs`, `node --check` on edited JS.
- Manual: key with weekly Model Quota at 100% → proxy returns 429 → portal Request reset → dashboard card shows it → Approve → next request admitted, Reset Count 1, history row with source Request. Second direct reset → count 2. Window rolls → count 0 this window, total 2.
