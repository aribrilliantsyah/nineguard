# Self-Service Quota Resets

- Date: 2026-12-23
- Status: Implemented
- ADR: 0018 (to be written with the implementation); amends ADR 0017 Decision 5 ("key holders cannot reset") and Decision 8 ("no auto-approve")
- Builds on: `2026-12-02-quota-reset-design.md`

## Problem

Every Quota Reset Request waits for an admin, even the first one in a window. Admins want the ordinary case to need no one: a key holder gets a small number of resets per window at once, and only requests beyond that number wait for approval.

## Decisions (agreed with the user)

- A **Self-Service Reset** is a Quota Reset granted immediately when a key holder files a Quota Reset Request and the row still has allowance. The holder still has to ask: nothing resets by itself when a quota runs out. That is why the name does not say "automatic".
- The **Self-Service Reset Allowance** is the number of Self-Service Resets one quota row may get per Quota Window. The default is 1. `0` turns Self-Service Resets off, which is today's behavior.
- The allowance is counted **per quota row**: the Key Quota, or each Model Quota separately. It renews with that row's own window, following the Effective Reset Schedule and Transitional Windows. A `total` period has one endless window, so its allowance is for the life of the key.
- Only Self-Service Resets use up the allowance. Admin resets and approved requests do not.
- There is one global value, and each key may override it.
- Beyond the allowance, the request becomes pending and an admin decides, exactly as now.
- No new history page. Self-Service Resets show in the existing per-key history dialog and in the audit log.

## Behavior

```text
CreateResetRequest(key, row, note)
  row missing                      -> no_such_quota_row
  usage < limit                    -> not_exhausted
  tx
    a reset of this row landed since usage was read -> not_exhausted
    expire stale pending request of this row
    pending request exists         -> already_pending
    used = Self-Service Resets of this row with reset_at >= window start
    used < allowance  -> insert request (approved) + linked reset (self_service = 1)
    else              -> insert request (pending)
```

- **One transaction.** The count, the request and the reset are written together, so parallel requests cannot exceed the allowance.
- **Double submit.** Usage is read before the transaction, because SQLite has a single connection. Two parallel submits could therefore both see an exhausted row and spend two resets on one exhaustion. To prevent this, the newest `quota_resets.id` of the row is read before usage and compared inside the transaction. If it changed, the second submit gets `not_exhausted`.
- **Existing pending requests stay pending** when the allowance is raised or the server is upgraded. An admin decides them.
- **Lowering the allowance** never undoes a reset. A row that has used more than the new value has 0 left.
- **Key rotation** keeps the key id, so it does not renew the allowance.
- **Removing and re-adding a Model Quota** in the same window does not renew it either, because reset history is kept.
- **Admin edits** that move the row to a different window (another Quota Period) count Self-Service Resets inside the new window.

## Data

Idempotent migrations in `internal/db/db.go`:

| Where | Change | Meaning |
|---|---|---|
| `quota_resets` | `self_service INTEGER NOT NULL DEFAULT 0` | 1 for a Self-Service Reset. Existing rows stay 0. |
| `api_keys` | `quota_self_resets INTEGER` | Per-key override. `NULL` follows the global value. |
| `settings` | `quota_self_resets` = `1`, `INSERT OR IGNORE` | Global value. |

- Both values must be whole numbers from 0 to 100.
- For a Self-Service Reset, `reset_by` and `decided_by` are `system`. The `self_service` column is what identifies it, since a dashboard user could also be named `system`.
- The effective value is resolved from the key override, else the global setting.

## API

- `POST /v1/quota/reset-requests`: unchanged request, still `201`. `request.status` is `approved` when a Self-Service Reset was granted, else `pending`.
- `GET /v1/quota`: each quota row gains `self_resets_limit` and `self_resets_left`.
- `GET /api/v1/quotas`: each quota row gains `self_reset_count` (this window) and `self_resets_limit`. Each key gains `quota_self_resets` (null when it follows the global value).
- Reset history and `GET /api/v1/quota-reset-requests`: each entry gains `self_service`.
- Create and update key: optional `quota_self_resets`. When updating, a missing field keeps the stored value, `null` returns the key to the global value, and a number sets the override. These endpoints are already admin-only.
- New `GET` and `POST /api/v1/settings/quota-self-resets`, body `{"quota_self_resets": 1}`. Any dashboard user can read it. Only admins can change it, audited as `quota.self_resets.set`.

All response fields are additive.

## Audit

A granted Self-Service Reset records `key.quota.reset_self` with target `key:<id>`, username `portal`, the client IP, and the row in the details. The proxy has no audit access today, so `main.go` passes it the existing syslog manager. A failed audit write does not undo the reset. The API key itself is never logged.

## UI

- **Portal, exhausted row:**
  - Allowance left: the button reads "Reset now", with "1 of 1 self-service resets left this window" ("for this key" on a lifetime quota). The form shows the next scheduled reset, so a holder does not spend the allowance minutes before it. After success, a toast says "Quota reset."
  - None left: the button reads "Request reset", with "No self-service resets left. An admin has to approve."
  - Allowance 0: exactly as today, with no mention of self-service resets.
- **Quotas page:**
  - The Reset Count label becomes "Reset 2× this window (1 self-service)" when there are any Self-Service Resets.
  - The toolbar gets an admin-only "Self-service resets" button beside "Reset schedule". Its dialog explains the value as "How many times per window a key holder can reset an exhausted quota without admin approval", edits the global value, and warns that each self-service reset can add up to one more full quota per window.
- **History dialog:** the Source column shows `Self-service`, `Request` or `Admin`.
- **Key form:** under Reset schedule, "Self-service resets" is either "Use global (1)" or "Custom" with a number.
- **Dashboard:** the "Quotas needing attention" card gains one muted line, "3 self-service resets in the last 24 hours", linking to Quotas. It has no action and does not add to the nav badge. The card also shows when this line is its only content.

## Impact on upgrade

With the default of 1, **every existing key with a quota can use up to twice its limit per window** as soon as this version runs. A daily quota gets this every day. The release notes and the PR must say so, and say that setting the global value to 0 restores the old behavior.

## Non-goals

- Resetting without the holder asking.
- Partial top-ups, carrying unused allowance into the next window, or a different allowance per Model Quota.
- Notifications outside the dashboard, chat commands, and a cross-key history page.

## Verification

- **Go tests, written first:**
  - the first request is granted, and the second in the same window is pending;
  - a new window renews the allowance, for a default and a custom schedule;
  - rows are counted separately, and model ids are case-insensitive;
  - admin resets and approvals do not count;
  - global 0, key override 0 above a global 1, and key override 3;
  - a `total` quota is granted once only;
  - parallel submits on one exhausted row produce exactly one reset;
  - updating a key without the field keeps the override, and `null` clears it;
  - an operator gets 403 on the settings `POST`, and out-of-range values get 400;
  - one audit row per Self-Service Reset, without the API key in it;
  - migrating an existing database twice.
- **JS tests:** portal state and labels, the Source label, the Reset Count label, and the 24-hour dashboard count.
- **Gates:** `go test`, `go build`, `node --test`, and `node --check`, as in `AGENTS.md`.
- **Browser**, with auth on, at desktop and 390px widths, in dark and light themes: the portal resets once and then asks for approval; the admin sees the history, the Quotas label and the dashboard line; the global and per-key settings save; an operator cannot change them.

## Docs

ADR 0018, ADR 0017 marked as amended, `GLOSSARY.md` (Self-Service Reset, Self-Service Reset Allowance, and the changed Quota Reset and Quota Reset Request entries), `README.md`, `README.id.md`, `docs/ARCHITECTURE.md`, and this spec's status.
