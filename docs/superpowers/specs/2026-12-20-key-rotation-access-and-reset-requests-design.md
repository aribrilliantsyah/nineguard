# Key Rotation, Key Access Hardening, and Reset Requests on Quotas

- Date: 2026-12-20
- Status: Implemented
- Scope: three parts, built in this order. (1) An admin rotates a client API key's secret. (2) Key routes and raw keys become admin-only on the server. (3) Pending quota reset requests can be approved or rejected from the Quotas & limits page.

## Why

An admin suspects that one user's client API key (`sk-ng-…`) leaked. Today the only remedies are disabling the key, or deleting it and creating a new one. A new key gets a new ID, so its model access, quotas, model quotas, reset history and usage history start over and must be set up again by hand.

Investigating this turned up two gaps that could be the leak path:
- `GET /api/v1/keys` returns every key's full secret (`raw_key`) to any signed-in dashboard user, operators included.
- The key routes check no role on the server; only the UI (`canManage`) hides the actions from operators.

Separately, admins only see pending quota reset requests in the Dashboard's "Quotas needing attention" card, which shows a few rows. Quotas & limits, where admins manage quotas, does not show which rows have a pending request.

## Goals

- An admin can replace a key's secret in one action. The old secret stops working at once, and everything else about the key stays.
- Only admins can manage keys or see raw keys, enforced by the server.
- Admins can approve or reject a pending reset request on the quota row it is for, in Quotas & limits.

## Non-goals

- Storing keys hashed (separate future work: it needs a migration and makes keys viewable only once).
- A grace period during which the old key keeps working.
- Key holders rotating their own key from the portal. A thief holding a leaked key could rotate first and lock the owner out.
- Rotating upstream OAuth accounts (a separate topic).

## Anti-goals

- A rotated-out key that keeps working, from the in-memory cache or anywhere else, until a restart.
- Losing a key's settings, quotas or history on rotation.
- Breaking an admin's current workflow (copying a key, setup snippets, the plugin probe).

## Approaches (part 1)

1. **Replace the secret in place (chosen).** Update `key` and `prefix` on the same `api_keys` row and drop the old secret from the cache. The ID is unchanged, so settings, model quotas, reset history and traffic stay attached.
2. **New row with copied settings, old one disabled.** Rejected: the ID changes, so usage history and quota counts start over, which is the problem being solved.
3. **Switch to hashed storage now.** Rejected for this work: a large migration. Listed under non-goals.

## Part 1: Rotate key

- **Route:** `POST /api/v1/keys/{id}/rotate`, registered in `cmd/nineguard/main.go`.
  - Admins only. Others get 403 "Only administrators can rotate API keys".
  - Unknown id: 404.
  - Audited as `key.rotate`, target the key id, with the key's name and never a secret.
- **Keys manager:** `(m *Manager) RotateKey(id string) (*KeyInfo, error)`.
  - Generates the new secret with `generateSecureToken("sk-ng-")`, as `CreateKeyWithOptions` does.
  - Reads the old secret, then runs `UPDATE api_keys SET key = ?, prefix = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`. SQLite has one connection: read, close, then update.
  - Deletes the old secret's entry from `m.cache` under `m.mu`, the same way `DeleteKey` does.
  - Returns the key with the new `RawKey`.
- **Unchanged:** ID, name, active or disabled state, model access, quotas, model quotas, reset schedule and pins, reset history, pending reset requests, cost visibility, and traffic.
  - Past traffic rows keep the masked old key in `api_key`, which is correct: that key made those requests.
  - Reports group by `api_key_id`, so history stays continuous.
- **Old key:** rejected from the next request. A portal session using it gets the normal invalid-key response.
- **Response:** the key as `KeyInfo`, including the new `raw_key`.
- **UI (Endpoints & Keys):**
  - Admins get a "Rotate key…" action in each key's menu.
  - Confirm dialog, danger style: "The current key stops working immediately. Apps using it will fail until they use the new key."
  - A result dialog shows the new key once, with Copy, and reminds the admin to send it to the key holder.
  - The list then refreshes.
- **Docs:** `GLOSSARY.md` gains **Key Rotation**; `README.md` (features and API list) and `docs/ARCHITECTURE.md` (Indonesian) get a line each.

## Part 2: Key access hardening

- **Admin-only key mutations.** These routes return 403 for non-admins:
  - `POST /api/v1/keys`
  - `PUT` and `POST /api/v1/keys/{id}`
  - `POST /api/v1/keys/{id}/toggle`
  - `DELETE /api/v1/keys/{id}`
  - the key quota and model quota update routes, if separate from `UpdateKey`
  
  Reads stay open to operators: list, get, usage, velocity, quotas.
- **Raw keys for admins only.** `ListKeys` (paged and unpaged) and `GetKey` clear `raw_key` from the response when the caller is not an admin. The masked `key` stays.
- **Auth disabled:** when `NINEGUARD_AUTH_ENABLED=false`, behaviour stays as today (no user, full access). The checks apply only when auth is on. Follow how `requireAdmin` and the other handlers treat a nil user with auth disabled, and keep that behaviour.
- **Effect on operators (accepted):**
  - They can no longer copy full keys.
  - Endpoints setup snippets and the plugin probe's key picker fall back to the masked key (`k.raw_key || k.key` already does this), so a probe run by an operator fails authentication.
  - The UI should say so: in the probe, operators see a note that running it needs an administrator. The builder may hide the probe for operators instead.
- **Tests:** a handler test per route for operator 403 and admin success, and a test that the operator list has no `raw_key`.

## Part 3: Reset requests on Quotas & limits

- **Data:** the page also loads `GET /api/v1/quota-reset-requests?status=pending`, as the dashboard does, and ignores expired ones (`exhaustedItems` already filters `expired`).
  - A request matches a row by `key_id`, `scope` (`key` or `model`) and `model_id`, compared case-insensitively.
- **Row with a pending request:**
  - a `Reset requested` badge; its tooltip holds the user's note and the request time;
  - for admins only, `Approve` and `Reject` buttons in the row, using `approveResetRequest` and `openRejectDialog` from `quotareset.js`.
  - Operators see the badge only.
- **Per-model keys:**
  - The key's head row shows a `N reset request(s)` badge.
  - The key opens by default when it has a pending request, as it already does for near and exhausted keys. A user's explicit toggle still wins.
- **Single-quota keys:** a request with scope `key` shows on the key's single row.
- **After approve or reject:** the page reloads its data, and the sidebar Quotas badge refreshes (`emit('refresh-pending-resets')`, which `approveResetRequest` already does; the reject path must do the same).
- **Layout:** the action buttons live in the row's action cell, next to the existing menu, and stay compact (`btn-sm`). They must not widen the table on narrow screens: on mobile they may wrap below the name.
- **Unchanged:** the Dashboard card keeps its buttons.

## Left to the builder

- Exact copy for dialogs and badges, within the meaning above.
- Whether the probe for operators shows a note or is hidden.
- Extracting a shared "pending requests by row" helper into `quotareset.js` with a unit test in `web/jstest/`. Recommended, since the matching rule is easy to get wrong.

## Testing

- Go:
  - `RotateKey`: the new secret validates; the old one fails at once, including after it was cached by a prior `ValidateClientKey`; the ID and settings are unchanged; model quotas are kept.
  - Handler: 403 for an operator, 404 for an unknown id, and an audit row.
- Go (part 2): operator 403 on each mutation route; operator list and get carry no `raw_key`; admin unchanged; auth-disabled unchanged.
- JS: the row-matching helper (key scope, model scope, case-insensitive model id, expired ignored).
- Browser, after rebuild and restart:
  - rotate as admin and see the old key fail through `/v1/models`;
  - as an operator, see no raw keys and no rotate action;
  - in Quotas, approve one request and reject another, and watch the sidebar badge update.
