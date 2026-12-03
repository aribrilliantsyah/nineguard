# Manual Quota Reset and Reset Requests Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Dashboard users can reset one quota row (or all rows of a key) inside the running window, every reset is recorded and counted, and key holders can request a reset from the portal.

**Architecture:** A reset is an append-only `quota_resets` row whose instant becomes a floor for that row's usage query (`max(window start, latest reset_at)`), applied inside the existing `internal/traffic` usage SQL so every caller agrees. `internal/keys` owns reset and request logic; dashboard routes live in `internal/handler`, the key-holder route in the proxy next to `GET /v1/quota`.

**Tech Stack:** Go (net/http, SQLite via `internal/db`), vanilla JS dashboard and portal.

**Spec:** `docs/superpowers/specs/2026-12-02-quota-reset-design.md` (ADR 0016).

## Global Constraints

- Branch `feat/quota-reset`; one squashed commit to `main` (AGENTS.md 1.1). Conventional Commits, scope `keys` for Go, `ui` for web.
- SQLite has one open connection: never query while `rows` is open; inside a tx use only `tx`.
- Migrations idempotent in `internal/db/db.go` `migrate()`; schema exactly as in the spec's Data section.
- Timestamps stored UTC in `timeutil.SQLiteLayout` (`2006-01-02 15:04:05`).
- Window math only via `traffic.CalcQuotaWindow(period, rule, now)`; the floor never changes `reset_at`.
- `model_id` in both tables is lowercased; compare Model IDs case-insensitively.
- Notes and reasons: trimmed, max 500 characters; longer is rejected (`ErrNoteTooLong`, HTTP 400).
- Don't change access/disabled checks. No real domains in docs or tests.
- Gates: `CGO_ENABLED=0 go test -tags server ./...`, `CGO_ENABLED=0 go build -tags server ./...`, `node --test web/jstest/*.mjs`, `node --check` on edited JS; rebuild and restart before browser checks (embedded web files).

## Review Focus

1. Reset from a previous window must not lower usage in the current one (floor ≤ window start is ignored) — test in Task 1.
2. Model ID case: a reset stored for `claude-opus-5-5` must apply to traffic logged as `Claude-Opus-5-5` — test in Task 1.
3. Two pending requests for the same row (double click / two tabs) → second gets 409 `already_pending`, not a 500 from the unique index — test in Task 3.
4. A pending request from last week must not block a new request this week and must not be approvable — test in Task 3.
5. Approving a request whose Model Quota row was deleted meanwhile → 409, no reset written — test in Task 3.

---

### Task 1: Schema and reset floor in usage queries

**Files:**
- Modify: `internal/db/db.go` (`migrate()`: both tables and indexes from the spec)
- Modify: `internal/traffic/quota.go` (`GetQuotaUsage`), `internal/traffic/modelquota.go` (`GetModelQuotaUsage`, `GetModelUsageSince`)
- Create: `internal/traffic/quota_reset.go`
- Test: `internal/traffic/quota_reset_test.go`

**Interfaces:**
- Produces: `traffic.ResetScopeKey = "key"`, `traffic.ResetScopeModel = "model"`;
  `func ResetTimes(d *db.DB, keyID string) (map[string][]time.Time, error)` — map key is `"key"` or `"model:"+lower(modelID)`, values ascending UTC;
  `func ResetScopeID(scope, modelID string) string` builds that map key;
  `func CountResets(times []time.Time, windowStart time.Time) (inWindow, total int)`.

- [ ] **Step 1: Write failing tests** (reuse `insertTokens`, `rule`, `sched`, `ts` helpers from `quota_schedule_test.go`; add `insertReset(t, d, keyID, scope, modelID, at string)`)
  - `TestKeyQuotaUsageCountsFromReset`: default rule, now `2026-12-02T12:00:00Z` (weekly window starts Mon 2026-11-30 00:00); tokens 500 at `2026-11-30 10:00:00`, 300 at `2026-12-02 11:00:00`; reset `key` at `2026-12-02 10:00:00` → `GetQuotaUsage` = 300, `resetAt` = `2026-12-07T00:00:00Z`.
  - `TestResetFromPreviousWindowIgnored`: reset at `2026-11-25 10:00:00`, tokens 500 at `2026-11-30 10:00:00` → usage 500.
  - `TestModelResetIsPerModelAndCaseInsensitive`: reset `model`/`claude-opus-5-5` at `2026-12-02 10:00:00`; tokens Opus (`model_id` `Claude-Opus-5-5`) 400 before, 100 after; Sonnet 700 before → `GetModelQuotaUsage(opus)` = 100, `GetModelQuotaUsage(sonnet)` = 700; `GetModelUsageSince(windowStart)` = `{"claude-opus-5-5":100,"claude-sonnet-5-5":700}`.
  - `TestKeyResetDoesNotAffectModelRows` and vice versa: a `key` reset leaves model usage unchanged.
  - `TestCountResets`: times `[2026-11-25 10:00, 2026-12-01 09:00, 2026-12-02 10:00]`, window start `2026-11-30` → `(2, 3)`.
- [ ] **Step 2: Run** `CGO_ENABLED=0 go test -tags server ./internal/traffic -run 'Reset' -v` → FAIL (table missing / usage unchanged).
- [ ] **Step 3: Implement.** In each usage query replace the start bound with the floor, keeping one statement:
  - Key: `AND timestamp >= MAX(?, COALESCE((SELECT MAX(reset_at) FROM quota_resets WHERE api_key_id = ? AND scope = 'key' AND model_id = ''), ''))`.
  - Model (single): same with `scope = 'model' AND model_id = lower(?)`.
  - `GetModelUsageSince`: `LEFT JOIN (SELECT model_id AS mid, MAX(reset_at) AS floor FROM quota_resets WHERE api_key_id = ? AND scope = 'model' GROUP BY model_id) f ON f.mid = lower(t.model_id)` and `AND (f.floor IS NULL OR t.timestamp >= f.floor)`.
  - Add the schema to `migrate()`.
- [ ] **Step 4: Run** the same command plus `CGO_ENABLED=0 go test -tags server ./internal/traffic ./internal/keys ./internal/proxy` → PASS.
- [ ] **Step 5: Commit** `feat(keys): reset floor for quota usage`.

### Task 2: Direct Quota Reset, history and Reset Count

**Files:**
- Create: `internal/keys/quota_reset.go`
- Modify: `internal/keys/modelquota.go` (`ModelQuota` fields, `AnnotateModelQuotas`), `internal/keys/overview.go` (counts on key_quota object and model rows, `OverviewSummary.PendingRequests`)
- Test: `internal/keys/quota_reset_test.go`

**Interfaces:**
- Consumes: Task 1 `ResetTimes`, `ResetScopeID`, `CountResets`.
- Produces:
  ```go
  type QuotaReset struct {
      ID int64 `json:"id"`; KeyID string `json:"key_id"`; Scope string `json:"scope"`; ModelID string `json:"model_id"`
      Period string `json:"quota_period"`; Limit int64 `json:"quota_limit"`; UsageBefore int64 `json:"usage_before"`
      ResetAt time.Time `json:"reset_at"`; ResetBy string `json:"reset_by"`; RequestID *int64 `json:"request_id,omitempty"`; Note string `json:"note"`
  }
  var ErrNoQuotaRow = errors.New("no such quota row")
  func (m *Manager) ResetQuota(keyID, scope, modelID, by, note string, now time.Time) ([]QuotaReset, error) // scope "key"|"model"|"all"
  func (m *Manager) resetQuotaTx(tx *sql.Tx, ki *KeyInfo, scope, modelID string, usageBefore int64, by, note string, requestID *int64, now time.Time) (QuotaReset, error) // writes only via tx; never reads usage
  func (m *Manager) ListQuotaResets(keyID string, limit int) ([]QuotaReset, error) // newest first
  ```
  `ModelQuota` gains `ResetCount int json:"reset_count"`, `ResetTotal int json:"reset_total"`, `PendingRequestID *int64 json:"pending_request_id,omitempty"`. `OverviewSummary` gains `PendingRequests int json:"pending_requests"`.

- [ ] **Step 1: Write failing tests**
  - `TestResetQuotaModelRow`: model-mode key, Opus 1000 weekly, 1000 used → `ResetQuota(id,"model","Claude-Opus-5-5","admin","deadline",now)` returns one reset with `ModelID "claude-opus-5-5"`, `UsageBefore 1000`, `Limit 1000`; annotated row then has `Usage 0`, `Status "ok"`, `ResetCount 1`, `ResetTotal 1`.
  - `TestResetQuotaAll`: model-mode key with Opus and Sonnet + one inactive row → 2 resets (inactive skipped).
  - `TestResetQuotaKeyMode`: key-mode key → scope `key`, overview `key_quota.reset_count == 1`.
  - `TestResetQuotaUnknownRow`: `scope "model"` for a model with no quota → `ErrNoQuotaRow`; unknown key id → `ErrNoQuotaRow`.
  - `TestResetCountPerWindow`: resets last week and this week → `ResetCount 1`, `ResetTotal 2`.
  - `TestListQuotaResetsNewestFirst`.
- [ ] **Step 2: Run** `CGO_ENABLED=0 go test -tags server ./internal/keys -run 'ResetQuota|ResetCount|ListQuotaResets' -v` → FAIL.
- [ ] **Step 3: Implement.** `ResetQuota` loads the key from cache, computes each row's current usage with the Task 1 functions **before** opening the tx, then writes all rows in one tx via `resetQuotaTx`. Notes: trim; more than 500 runes returns `ErrNoteTooLong` (declare it next to `ErrNoQuotaRow`). Counts: one `ResetTimes` call per key in `AnnotateModelQuotas` and the overview key-quota path; window start from `traffic.CalcQuotaWindow`.
- [ ] **Step 4: Run** the step 2 command and `CGO_ENABLED=0 go test -tags server ./internal/keys` → PASS.
- [ ] **Step 5: Commit** `feat(keys): manual quota reset with reset count`.

### Task 3: Quota Reset Requests

**Files:**
- Create: `internal/keys/reset_request.go`
- Test: `internal/keys/reset_request_test.go`

**Interfaces:**
- Consumes: Task 2 `resetQuotaTx`, `ErrNoQuotaRow`.
- Produces:
  ```go
  type QuotaResetRequest struct {
      ID int64 `json:"id"`; KeyID string `json:"key_id"`; KeyName string `json:"key_name,omitempty"`; Scope string `json:"scope"`; ModelID string `json:"model_id"`
      Period string `json:"quota_period"`; WindowEnd time.Time `json:"window_end"`; UsageAt int64 `json:"usage_at"`; Limit int64 `json:"quota_limit"`
      Note string `json:"note"`; Status string `json:"status"`; Reason string `json:"reason"`; Expired bool `json:"expired"`
      CreatedAt time.Time `json:"created_at"`; DecidedAt *time.Time `json:"decided_at,omitempty"`; DecidedBy string `json:"decided_by,omitempty"`
  }
  var ErrNotExhausted, ErrAlreadyPending, ErrRequestClosed = errors.New("not_exhausted"), errors.New("already_pending"), errors.New("request_closed")
  func (m *Manager) CreateResetRequest(keyID, scope, modelID, note string, now time.Time) (*QuotaResetRequest, error)
  func (m *Manager) ListResetRequests(status string, now time.Time) ([]QuotaResetRequest, error) // "" = all, newest first, max 200
  func (m *Manager) ApproveResetRequest(id int64, by string, now time.Time) (*QuotaReset, error)
  func (m *Manager) RejectResetRequest(id int64, by, reason string, now time.Time) error
  func (m *Manager) LatestResetRequests(keyID string, now time.Time) (map[string]QuotaResetRequest, error) // by ResetScopeID, current window only
  func (m *Manager) PendingRequestCount(now time.Time) (int, error) // excludes expired
  ```
  `Status` returned is `"expired"` when stored `pending` and `WindowEnd <= now`; `Expired` mirrors it.

- [ ] **Step 1: Write failing tests**
  - `TestCreateRequestOnlyWhenExhausted`: usage 999/1000 → `ErrNotExhausted`; 1000/1000 → pending request with `WindowEnd` = row's `reset_at`.
  - `TestCreateRequestDuplicatePending`: second create → `ErrAlreadyPending` (map the unique-index error; no raw SQL error escapes).
  - `TestStalePendingExpiresOnNewRequest`: pending request with `window_end` in the past; new create at a later `now` succeeds and the old one reads `status "expired"`.
  - `TestApproveCreatesLinkedReset`: approve → reset with `RequestID` = request id, `ResetBy` = approver; request `approved`, `DecidedBy` set; row usage 0.
  - `TestApproveExpiredOrClosed`: approve after `window_end` → `ErrRequestClosed`, no `quota_resets` row; approve twice → `ErrRequestClosed`; reject an approved request → `ErrRequestClosed`.
  - `TestApproveAfterRowDeleted`: delete the Model Quota row, approve → `ErrRequestClosed`, no reset.
  - `TestRejectStoresReason`, `TestPendingRequestCountExcludesExpired`.
  - `TestDeletedKeyRequestHiddenAndClosed`: delete the key → not listed; approve → `ErrRequestClosed`.
- [ ] **Step 2: Run** `CGO_ENABLED=0 go test -tags server ./internal/keys -run 'Request' -v` → FAIL.
- [ ] **Step 3: Implement.** Create: compute usage outside the tx, then tx: expire stale pending for that key+row, insert. Approve: read the request, check `window_end > now`, verify the row still exists on the cached key, and compute `usageBefore` with the Task 1 functions, all **before** the tx (one SQLite connection, AGENTS.md 4). Then one tx: `UPDATE quota_reset_requests SET status='approved', decided_at=?, decided_by=? WHERE id=? AND status='pending'`; 0 rows affected → `ErrRequestClosed` (also covers a concurrent double approve); then `resetQuotaTx(..., usageBefore, ..., &id, now)`. `ListResetRequests` omits requests whose key is no longer in the cache; approving one returns `ErrRequestClosed`.
- [ ] **Step 4: Run** step 2 command and `CGO_ENABLED=0 go test -tags server ./internal/keys` → PASS.
- [ ] **Step 5: Commit** `feat(keys): quota reset requests`.

### Task 4: Dashboard API routes

**Files:**
- Create: `internal/handler/quota_reset.go`
- Modify: `cmd/nineguard/main.go` (register the five routes from the spec next to `GET /api/v1/quotas`), `internal/handler/modelquota.go` (`GetQuotas` fills `Summary.PendingRequests` via `PendingRequestCount`)
- Test: `internal/handler/quota_reset_test.go`

**Interfaces:**
- Consumes: Tasks 2–3. User from `auth.UserFromContext(r.Context())`; `POST` handlers require `Role == "admin"` (403 `Only administrators can reset quotas`), same pattern as `handler.go:494`.
- Produces: `func (h *Handler) ResetKeyQuota`, `ListKeyQuotaResets`, `ListResetRequests`, `ApproveResetRequest`, `RejectResetRequest` (all `http.HandlerFunc` shape).

- [ ] **Step 1: Write failing tests** (pattern of `setupTestHandler` in `plugins_test.go`, user in context via `auth.ContextWithUser`): POST reset → 201 with `resets` length 1; unknown row → 400; unknown key → 404; approve pending → 200; approve again → 409; reject with reason → 200; operator user on each `POST` route → 403 and nothing written; operator `GET` → 200; list `?status=pending` returns `key_name`; `GET /api/v1/quotas` has `summary.pending_requests`.
- [ ] **Step 2: Run** `CGO_ENABLED=0 go test -tags server ./internal/handler -run 'QuotaReset|ResetRequest' -v` → FAIL.
- [ ] **Step 3: Implement** handlers mapping `ErrNoQuotaRow`→400 (404 when the key is unknown), `ErrRequestClosed`→409, others→500 with `slog.Error`.
- [ ] **Step 4: Run** step 2 command → PASS.
- [ ] **Step 5: Commit** `feat(handler): quota reset and request routes`.

### Task 5: Key-holder endpoint and `/v1/quota` fields

**Files:**
- Modify: `internal/proxy/proxy.go` (route `POST /v1/quota/reset-requests` beside the `GET /v1/quota` branch; fields in `buildUnifiedQuotaResponse`)
- Modify: `internal/upstream/types.go` (`ClientKeyBudget`, `ModelQuotaSummary`: `ResetCount int json:"reset_count"`, `ResetTotal int json:"reset_total"`, `Request *ResetRequestPublic json:"request,omitempty"`; new `ResetRequestPublic{ID int64; Status, Reason string; CreatedAt time.Time}`)
- Test: `internal/proxy/quota_reset_request_test.go`

**Interfaces:**
- Consumes: `CreateResetRequest`, `LatestResetRequests`, `traffic.ResetTimes`/`CountResets`.

- [ ] **Step 1: Write failing tests**: exhausted **key-mode** key (Key Quota at limit) → POST `{"scope":"key"}` 201 (the route must sit before Key Quota enforcement, next to the `GET /v1/quota` branch at `proxy.go:274`); exhausted model row → POST 201 with `request.status "pending"`; not exhausted → 409 body `{"error":{"code":"not_exhausted",...}}`; duplicate → 409 `already_pending`; bad JSON / unknown row → 400; `GET /v1/quota` then shows `request.status "pending"` on that row and `reset_count 0`; after a direct reset `reset_count 1`; response never contains `decided_by` or the admin username.
- [ ] **Step 2: Run** `CGO_ENABLED=0 go test -tags server ./internal/proxy -run 'ResetRequest' -v` → FAIL.
- [ ] **Step 3: Implement.** Body max 4 KB (`http.MaxBytesReader`). Errors use `writeProxyError(w, r, status, "invalid_request_error", code, msg, "")`.
- [ ] **Step 4: Run** step 2 command and the full Go suite → PASS.
- [ ] **Step 5: Commit** `feat(proxy): key holders can request a quota reset`.

### Task 6: Dashboard UI

**Files:**
- Create: `web/static/js/quotareset.js` (dialogs and pure helpers), `web/jstest/quotareset.test.mjs`
- Modify: `web/static/js/views/quotas.js`: `modelRow()` (:141) last empty `h('td')` and `keyRows()` (:174) `actions` cell (`.qrow-actions`, beside `editKeyBtn`) get a `menu()` button with **Reset quota…** / **Reset all quotas…** / **History**; the label goes after the usage text.
- Modify: `web/static/js/views/dashboard.js`: extend `loadQuotaCard()` (:129, title `Quotas needing attention`) to also fetch `GET /quota-reset-requests?status=pending` and render `exhaustedItems(...)`.
- Modify: `web/static/js/app.js`: `sideLink(href, label, icon, active, badge)` gains an optional badge; `renderSidebar()` (:114) passes the pending count for `quotas`; `refreshPendingResets()` fetches it on route change (throttled 60 s) and is exported for the dialogs to call after approve/reject.
- Modify: `web/static/styles/main.css` (only new classes needed)

**Interfaces:**
- Produces: `export function resetLabel(row)` → `''` when `reset_count` is 0, else `` `Reset ${n}× this window` ``; `export function exhaustedItems(overview, requests)` → pending requests first (oldest first), then exhausted rows without a pending request, then near rows; `export function openResetDialog(key, row, onDone)`; `export function openHistoryDialog(key)`.

- [ ] **Step 1: Write failing JS tests** for `resetLabel` (0 → `''`, 2 → `Reset 2× this window`) and `exhaustedItems` ordering and de-duplication (a row with a pending request appears once, as the request).
- [ ] **Step 2: Run** `node --test web/jstest/*.mjs` → FAIL.
- [ ] **Step 3: Implement** with existing components (`formDialog()`, `menu()`, `.card`, `.badge`, Lucide sprite icons; no emoji). Confirmation copy exactly as in the spec. Badge hidden at 0. Reset / Approve / Reject controls render only when the signed-in user's role is `admin` (the user object `app.js` already loads for the avatar).
- [ ] **Step 4: Verify** `node --check` on every edited file, `node --test web/jstest/*.mjs` PASS, rebuild + restart, browser pass at desktop and 390px, light and dark: reset a row, see count, history, approve/reject a request from the card.
- [ ] **Step 5: Commit** `feat(ui): quota reset actions, history and exhausted quotas card`.

### Task 7: Portal UI

**Files:**
- Modify: `web/static/js/portalhelpers.js`: `budgetSummary()` copies `reset_count` and `request` onto the key summary and each `rows[]` item.
- Modify: `web/static/js/portal.js`: `renderBudget()` (:265) key branch adds the request control under `resetLine(...)`; per-model branch adds it to each `li`'s `.pt-mq-foot`.
- Test: `web/jstest/portalhelpers.test.mjs`

**Interfaces:**
- Produces: `export function requestState(row)` → `'can_request' | 'pending' | 'rejected' | 'none'` (`can_request` when `used >= limit` and no pending request; `rejected` keeps the button visible).

- [ ] **Step 1: Write failing JS tests** for `requestState` on: not exhausted → `none`; exhausted, no request → `can_request`; pending → `pending`; rejected → `rejected`; inactive row → `none`.
- [ ] **Step 2: Run** `node --test web/jstest/*.mjs` → FAIL.
- [ ] **Step 3: Implement** the button, note field (max 500), states and `Reset N× this period` label per spec; POST to `/v1/quota/reset-requests` with the saved key, then reload portal data.
- [ ] **Step 4: Verify** as Task 6 step 4 on `/portal`.
- [ ] **Step 5: Commit** `feat(ui): request a quota reset from the portal`.

### Task 8: Docs

**Files:** `GLOSSARY.md` (Quota Reset, Reset Count, Quota Reset Request — added with the spec), `docs/adr/0016-manual-quota-reset.md` (Status `Accepted`), `docs/adr/0005-token-quotas-utc-windows.md` and `docs/adr/0010-quota-reset-schedule.md` (Status line: `Amended by 0016`), spec Status `Implemented`, `docs/ARCHITECTURE.md` (Indonesian: reset floor in the quota checks), `docs/FUTURE_PLANNED_FEATURES.md` (auto-approve and top-up as follow-ups), `README.md` / `README.id.md` features list.

- [ ] **Step 1:** Update the files; no real domains.
- [ ] **Step 2:** Run all gates from Global Constraints → PASS.
- [ ] **Step 3: Commit** `docs: manual quota reset`, then squash the branch into one commit before merging (AGENTS.md 1.1).
