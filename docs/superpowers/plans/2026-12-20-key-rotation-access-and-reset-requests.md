# Key Rotation, Key Access Hardening, and Reset Requests on Quotas Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Admins can rotate a client API key's secret in place, key management and raw keys become admin-only on the server, and pending quota reset requests can be approved or rejected on their row in Quotas & limits.

**Architecture:**
- `keys.Manager.RotateKey` replaces `key`/`prefix` on the same `api_keys` row and evicts the old secret from the in-memory cache.
- A new admin route exposes it, and Endpoints & Keys gets a "Rotate key…" action.
- Key mutation handlers gain an admin check; list/get handlers blank `raw_key` for non-admins.
- `quotas.js` loads pending reset requests and matches them to rows through a new pure helper in `quotareset.js`.

**Tech Stack:** Go 1.27 (stdlib, modernc SQLite with one connection), vanilla JS (`h()` from `ui.js`), `node --test` for JS helpers.

**Spec:** `docs/superpowers/specs/2026-12-20-key-rotation-access-and-reset-requests-design.md`

## Global Constraints

- Build order: Part 1 (rotate), then Part 2 (access hardening), then Part 3 (reset requests on Quotas).
- Rotation keeps the key ID. It never creates a row or copies settings.
- The old secret stops validating immediately, cached or not, with no restart.
- Rotate route: `POST /api/v1/keys/{id}/rotate`. Non-admin: 403 `"Only administrators can rotate API keys"`. Unknown id: 404. Audit action `key.rotate`, target = key id, details = key name, never a secret.
- New secrets come from `generateSecureToken("sk-ng-")` (`internal/keys/keys.go:353`), like `CreateKeyWithOptions`.
- Auth disabled: the middleware injects an admin user (`internal/auth/auth.go:504`), so admin checks pass unchanged. Do not special-case it.
- Admin check style: `user := auth.UserFromContext(r.Context()); if user == nil || user.Role != "admin" { jsonError(w, http.StatusForbidden, "<msg>"); return }`, as in `handler.go:499`.
- SQLite has one connection: read and close before the next query; inside a transaction use only `tx`.
- CRLF working files; keep diffs minimal. Register routes in `cmd/nineguard/main.go`.
- After each UI edit: `node --check` the file, rebuild and restart (files are embedded) before checking in a browser.

## Review Focus

- **A key validated just before rotation** sits in `m.cache[oldRaw]`. After `RotateKey`, `ValidateClientKey(oldRaw)` must return false (Task 1 test).
- **Rotating a disabled key** keeps it disabled. The new secret must also be rejected until the key is re-enabled (Task 1 test).
- **The paged key list** (`GET /api/v1/keys?page=1`) is a second response path. Operators must get no `raw_key` there either (Task 3 test).
- **A model-scope request whose `model_id` differs in case** from the quota row (`Claude-Opus-5-5` vs `claude-opus-5-5`) must still match its row. Expired requests match nothing (Task 4 test).
- **A request for a quota row no longer configured** (the model quota was removed after the request) must not crash the page. It shows on the key's head row count only (Task 4 test, `requestsForKey` counts it).

---

### Task 1: `RotateKey` in the keys manager

**Files:**
- Modify: `internal/keys/keys.go` (new method near `DeleteKey`, around line 863)
- Test: `internal/keys/rotate_test.go` (new)

**Interfaces:**
- Produces: `func (m *Manager) RotateKey(id string) (*KeyInfo, error)`. It returns the key as `GetKey` would, with `RawKey` set to the new secret. On an unknown id it returns an error that wraps `sql.ErrNoRows`, so `errors.Is(err, sql.ErrNoRows)` is true.

- [ ] **Step 1: Write the failing tests** in `internal/keys/rotate_test.go` (package `keys_test`; DB via `db.InitDB(filepath.Join(t.TempDir(), "test.db"))`, manager via `keys.NewManager(database, "")`):
  - `TestRotateKeyKeepsIdentity`
    - Create the key with `CreateKeyWithOptions("Rot", keys.CreateKeyOptions{ModelAccessMode: "custom", AllowedModels: []string{"gpt-4o"}, QuotaMode: "model", ModelQuotas: []keys.ModelQuota{{ModelID: "gpt-4o", QuotaLimit: 1000, QuotaPeriod: "weekly"}}})`.
    - Call `ValidateClientKey(old.RawKey)` once, to fill the cache.
    - Call `RotateKey(old.ID)`, then assert:
      - `rot.ID == old.ID`, `rot.Name == "Rot"`;
      - `rot.RawKey != old.RawKey` and starts with `"sk-ng-"`;
      - `ValidateClientKey(old.RawKey)` returns `ok == false`;
      - `ValidateClientKey(rot.RawKey)` returns `ok == true` and the same ID;
      - `GetModelQuotas(old.ID)` still has one row, `gpt-4o` / 1000.
  - `TestRotateKeyDisabledStaysDisabled`: create a key, `ToggleKey(id, false)`, rotate. `ValidateClientKey(new)` is false. After `ToggleKey(id, true)` it is true.
  - `TestRotateKeyUnknown`: `RotateKey("nope")` returns an error with `errors.Is(err, sql.ErrNoRows)`.

- [ ] **Step 2: Run to verify they fail**
  Run: `CGO_ENABLED=0 go test ./internal/keys/ -run RotateKey -v`
  Expected: build failure, `mgr.RotateKey undefined`.

- [ ] **Step 3: Implement `RotateKey`**
  1. Read the old secret with `SELECT key FROM api_keys WHERE id = ?`; wrap `sql.ErrNoRows`.
  2. Get the new pair from `generateSecureToken("sk-ng-")`.
  3. Run `UPDATE api_keys SET key = ?, prefix = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`.
  4. Under `m.mu.Lock()`, `delete(m.cache, oldRaw)`.
  5. Return `m.GetKey(id)`.

- [ ] **Step 4: Run to verify they pass**
  Run: `CGO_ENABLED=0 go test ./internal/keys/ -v -run RotateKey` and then `CGO_ENABLED=0 go test ./internal/keys/`
  Expected: PASS.

- [ ] **Step 5: Commit**: `git add internal/keys/keys.go internal/keys/rotate_test.go` then `git commit -m "feat(keys): rotate a client key's secret in place"`

### Task 2: Rotate route and Endpoints & Keys action

**Files:**
- Modify: `internal/handler/handler.go` (new `RotateKey` handler after `ToggleKey`, around line 1648)
- Modify: `cmd/nineguard/main.go` (route next to `POST /api/v1/keys/{id}/toggle`, line 365)
- Modify: `web/static/js/views/endpoints.js` (key menu around line 348; dialog helper next to `showGeneratedKeyModal` around line 1094)
- Modify: `GLOSSARY.md`, `README.md` (features table and API list), `docs/ARCHITECTURE.md` (Indonesian)
- Test: `internal/handler/key_rotate_test.go` (new)

**Interfaces:**
- Consumes: `keys.Manager.RotateKey(id string) (*keys.KeyInfo, error)` from Task 1.
- Produces: `func (h *Handler) RotateKey(w http.ResponseWriter, r *http.Request)`, which answers 200 with the `KeyInfo` JSON (including `raw_key`).

- [ ] **Step 1: Write the failing test** `TestRotateKeyHandler` in `internal/handler/key_rotate_test.go`. Use `setupTestHandler(t)`, `contextWithUser` and `httptest`. Requests go straight to `h.RotateKey` with `req.SetPathValue("id", ...)`.
  - An operator gets 403, and the key's secret is unchanged (`h.keys.GetKey(id)` has the old `RawKey`).
  - An admin with id `"nope"` gets 404.
  - An admin with a real id gets 200. The JSON `raw_key` differs from the old one, and `id` is equal.
  - `SELECT COUNT(*) FROM audit_logs WHERE action = 'key.rotate' AND target = ?` is 1. Before writing this query, check the audit table and column names in `internal/db/db.go`.

- [ ] **Step 2: Run to verify it fails**
  Run: `CGO_ENABLED=0 go test -tags server ./internal/handler/ -run TestRotateKeyHandler -v`
  Expected: build failure, `h.RotateKey undefined`.

- [ ] **Step 3: Implement the handler and route**
  - Use the admin check from Global Constraints with message `"Only administrators can rotate API keys"`.
  - `errors.Is(err, sql.ErrNoRows)` gives 404 `"API key not found"`; any other error gives 500 `"Failed to rotate API key"` and is logged with `slog`.
  - Call `h.logAudit(r, user.ID, user.Username, "key.rotate", id, "success", "name="+k.Name)`.
  - Register `mux.HandleFunc("POST /api/v1/keys/{id}/rotate", h.RotateKey)`. Go 1.22+ mux: the more specific pattern beats `POST /api/v1/keys/{id}`; confirm by the browser step.

- [ ] **Step 4: Run to verify it passes**
  Run: `CGO_ENABLED=0 go test -tags server ./internal/handler/ -run TestRotateKeyHandler -v`
  Expected: PASS.

- [ ] **Step 5: UI**
  - In the key menu (`endpoints.js` ~348), for admins only (`isAdminUser()` from `../quotareset.js`), add `{ icon: 'refresh', text: 'Rotate key…', onClick: () => confirmRotateKey(k) }` before Delete.
  - `confirmRotateKey(k)`:
    - `confirmDialog({ title: \`Rotate key "${k.name}"?\`, body: 'The current key stops working immediately. Apps using it will fail until they use the new key.', danger: true, confirmText: 'Rotate key' })`;
    - then `api.post(\`/keys/${encodeURIComponent(k.id)}/rotate\`)`;
    - then a result dialog built like `showGeneratedKeyModal`, titled `'API key rotated'`, with the note `'Send this new key to the key holder. It is shown once here.'` and a Copy button;
    - then reload the list.
  - Run `node --check web/static/js/views/endpoints.js`.

- [ ] **Step 6: Docs**
  - `GLOSSARY.md` gains **Key Rotation**: replacing a client key's secret in place; the ID, settings, quotas and history stay; the old secret stops working at once.
  - `README.md`: one features-table line and the route in the API list.
  - `docs/ARCHITECTURE.md`: one Indonesian sentence in the keys section.

- [ ] **Step 7: Browser check** (rebuild, restart)
  - As admin: rotate a key. `curl -H "Authorization: Bearer <old>" http://127.0.0.1:<port>/v1/models` gives 401; the new key gives 200.
  - The key's name, quotas and Usage still show.

- [ ] **Step 8: Commit** `feat(keys): admin key rotation route and Endpoints action`

### Task 3: Key access hardening

**Files:**
- Modify: `internal/handler/handler.go`: `ListKeys` (1396), `CreateKey` (1456), `UpdateKey` (1530), `ToggleKey` (1620), `DeleteKey` (1649)
- Modify: `internal/handler/modelquota.go`: `GetKey` (63)
- Modify: `web/static/js/views/plugins.js` (probe card around line 1172)
- Test: `internal/handler/key_access_test.go` (new)

**Interfaces:**
- Produces: `func stripRawKeys(r *http.Request, list []keys.KeyInfo)`. It blanks `RawKey` on every element unless the caller is an admin. It is used by `ListKeys` (both paths) and by `GetKey`, the latter through a one-element slice or the same check inline.

- [ ] **Step 1: Write the failing tests** in `key_access_test.go`:
  - `TestKeyMutationsAdminOnly`: for each of `CreateKey`, `UpdateKey`, `ToggleKey` and `DeleteKey`, an operator request gets 403, and the key's state in the DB is unchanged (name, `is_active`, still exists). An admin request on the same handler succeeds, which is a regression guard.
  - `TestRawKeyAdminOnly`:
    - As operator: the `GET /api/v1/keys` body (no page), the `GET /api/v1/keys?page=1&limit=10` body and the `GET /api/v1/keys/{id}` body contain no `"raw_key"`, but still contain the masked `"key"`.
    - As admin: all three contain `"raw_key"`.

- [ ] **Step 2: Run to verify they fail**
  Run: `CGO_ENABLED=0 go test -tags server ./internal/handler/ -run 'TestKeyMutationsAdminOnly|TestRawKeyAdminOnly' -v`
  Expected: FAIL. The operator gets 200, and `raw_key` is present.

- [ ] **Step 3: Implement**
  - Add the Global Constraints admin check at the top of the four mutation handlers, with message `"Only administrators can manage API keys"`.
  - Add `stripRawKeys` and call it on the unpaged list, `pageRes.Keys`, and `GetKey`. `RawKey` already has `omitempty`, so blanking it drops the field.
  - The quota-reset routes already check roles; leave them alone.

- [ ] **Step 4: Run to verify they pass**
  Run: the command from Step 2, then `CGO_ENABLED=0 go test -tags server ./...`
  Expected: PASS everywhere. If existing tests call these handlers without a user, give them an admin context. Do not loosen the check.

- [ ] **Step 5: UI for operators**
  - In the plugin probe (`plugins.js` ~1172), when `!isAdminUser()`, replace the key select and Run button with the note `'Running the probe needs an administrator, because it sends a real API key.'`.
  - Endpoints & Keys needs no change: operators already lack the edit actions (`canManage`), and `k.raw_key || k.key` falls back to the masked key.
  - Run `node --check web/static/js/views/plugins.js`.

- [ ] **Step 6: Browser check** (rebuild, restart; create an operator in Users)
  - As operator: Endpoints & Keys shows masked keys only, and the Network tab's `/api/v1/keys` response has no `raw_key`; the probe shows the note.
  - As admin: everything works as before.

- [ ] **Step 7: Commit** `fix(keys): admin-only key management and raw keys`

### Task 4: Reset requests on Quotas & limits

**Files:**
- Modify: `web/static/js/quotareset.js` (new exported helpers)
- Modify: `web/static/js/views/quotas.js` (`load` at 291, `modelRow` at 160, `keyRows` at 197)
- Modify: `web/static/styles/main.css` (one rule for the row buttons, next to `.qrow-reset-count`)
- Test: `web/jstest/quotareset.test.mjs` (extend it if it exists, else create it)

**Interfaces:**
- Produces, in `quotareset.js`:
  - `export function pendingRequestIndex(requests): Map<string, object>`. It maps `` `${key_id}\0${scope}\0${lowercased model_id or ''}` `` to the oldest pending, non-expired request for that row. It accepts an array or `{ requests: [...] }`, like `exhaustedItems`.
  - `export function requestForRow(index, keyId, scope, modelId): object | null`.
  - `export function requestsForKey(requests, keyId): number`. It counts pending, non-expired requests for the key, whatever their scope.
- Consumes: `approveResetRequest(req, onDone)` and `openRejectDialog(req, onDone)` from the same file. `openRejectDialog` reads `req.id`, `req.label` and `req.keyName`, so build that object as `exhaustedItems` does (`label: scope === 'key' ? 'all models' : model_id`).

- [ ] **Step 1: Write the failing tests** in `web/jstest/quotareset.test.mjs`. If `quotareset.js` imports browser-only modules that break `node --test`, put the three helpers in a new pure module `web/static/js/resetrequests.js`, have `quotareset.js` re-export them, and test that module; check how the existing jstests import first.
  - `requestForRow` finds a model-scope request when the row's model id differs in case.
  - It ignores `expired: true` requests and `status !== 'pending'`.
  - For a key-scope request, `requestForRow(index, k, 'key', '')` finds it and `requestForRow(index, k, 'model', 'x')` does not.
  - With two pending requests for one row, the older `created_at` wins.
  - `requestsForKey` counts a request whose model has no quota row any more.

- [ ] **Step 2: Run to verify they fail**
  Run: `node --test web/jstest/*.mjs`
  Expected: FAIL, the helpers are not exported.

- [ ] **Step 3: Implement the helpers**, reusing the filtering and order from `exhaustedItems` (pending, not expired, oldest `created_at` then `id`).

- [ ] **Step 4: Run to verify they pass**
  Run: `node --test web/jstest/*.mjs`
  Expected: PASS.

- [ ] **Step 5: Wire into `quotas.js`**
  - `load()`: fetch `/quotas` and `/quota-reset-requests?status=pending` together. On a failed requests fetch, treat it as empty (`.catch(() => ({ requests: [] }))`). Keep the list in `requests` and build the index once per load.
  - A row with a request (key-scope on the single key row; model-scope on `modelRow`):
    - append `h('span', { class: 'badge warn', title: <note + time> }, 'Reset requested')` to the name cell;
    - for admins, add to the actions cell `btn btn-sm btn-primary` `Approve` and `btn btn-sm` `Reject`, which call `approveResetRequest(req, load)` and `openRejectDialog(item, load)`. Each button's click handler calls `e.stopPropagation()`, so the head row does not toggle.
  - Per-model key head row:
    - append a `` `${n} reset request${n === 1 ? '' : 's'}` `` badge when `requestsForKey(...) > 0`;
    - change the default `open` to `... || requestsForKey(requests, k.id) > 0`, keeping `toggled` precedence.
  - Reject path: after `openRejectDialog` resolves, make sure `emit('refresh-pending-resets')` runs (check `openRejectDialog`; add the emit there if it is missing, so the dashboard benefits too).
  - CSS: `.qrow-actions .btn { margin-left: 4px; }` and, under the existing mobile breakpoint, let `.qrow-actions` wrap.
  - Run `node --check web/static/js/views/quotas.js web/static/js/quotareset.js`.

- [ ] **Step 6: Browser check** (rebuild, restart)
  - Create a key with a model quota, exhaust it, and send a reset request from `/portal`.
  - In Quotas: the key is open, the row shows the badge and the buttons.
  - Approve, and the badge goes away and the sidebar count drops. Do it again with Reject.
  - As operator: the badge shows, with no buttons.
  - A narrow viewport (390px) does not overflow.

- [ ] **Step 7: Commit** `feat(ui): approve or reject reset requests on their Quotas row`

### Task 5: Final gates and spec status

- [ ] Run `CGO_ENABLED=0 go test -tags server ./...`, `CGO_ENABLED=0 go build -tags server ./...` and `node --test web/jstest/*.mjs`. All must pass.
- [ ] Set the spec `Status: Implemented`, and commit `docs(plans): mark key rotation spec implemented`.
