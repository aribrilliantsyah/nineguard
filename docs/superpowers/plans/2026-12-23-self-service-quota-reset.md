# Self-Service Quota Resets Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A key holder can reset an exhausted quota row without admin approval, up to a configurable number of times per Quota Window (default 1). Beyond that, the request waits for an admin as it does today.

**Architecture:**
- `keys.Manager.CreateResetRequest` decides inside its transaction. While allowance is left it writes an approved request plus a linked `quota_resets` row with `self_service = 1`; otherwise it writes a pending request.
- The allowance is read on demand from `api_keys.quota_self_resets`, else the `quota_self_resets` setting. It is not added to the key cache or the key list queries.
- Quota views expose counts and the allowance. The portal, Quotas, Dashboard, history dialog and key form show and edit them.

**Tech Stack:** Go (stdlib, modernc SQLite with one connection), vanilla JS (`h()` from `ui.js`), `node --test`.

**Spec:** `docs/superpowers/specs/2026-12-23-self-service-quota-reset-design.md`

## Global Constraints

- The name is "self-service" everywhere. Never "automatic" or "auto" in UI text, JSON fields, columns or audit actions.
- Allowance values are whole numbers from 0 to 100. The global default is 1, also for existing databases.
- SQLite has one connection: finish and close a query before starting the next, and inside a transaction use only `tx`.
- Admin check style: `user := auth.UserFromContext(r.Context()); if user == nil || user.Role != "admin" { jsonError(w, http.StatusForbidden, "<msg>"); return }`. Do not change any existing access check.
- Existing JSON fields keep their names and meaning; new fields are additive.
- Never write an API key to a log, audit row or test fixture. Use fake keys.
- Working files are CRLF. Keep diffs minimal, do not reformat whole files, and add paths explicitly (never `git add -A`).
- Do not push, tag, or edit `internal/version/version.go`.
- Rebuild and restart before any browser check, because the web files are embedded.

## Review Focus

- One exhaustion must never spend two resets, even with parallel submits and allowance left.
- Updating a key without `quota_self_resets` must keep its stored override.
- With an allowance of 0, the portal and API must behave exactly as before.

---

### Task 1: Schema, allowance and the self-service decision

**Files:** create `internal/keys/self_reset.go` and `internal/keys/self_reset_test.go`; modify `internal/db/db.go`, `internal/traffic/quota_reset.go`, `internal/keys/quota_reset.go`, `internal/keys/reset_request.go`, `internal/keys/reset_request_test.go`, `internal/handler/quota_reset_test.go`, `internal/proxy/quota_reset_request_test.go`.

**Produces:** `keys.SelfResetsChange`, `keys.ValidateSelfResets`, `Manager.GlobalSelfResets`, `Manager.SetGlobalSelfResets`, `Manager.SelfResetUsage` (`Own`, `Limit`, `Count`, `Left`), `traffic.SelfResetTimes`, and the `SelfService` field on `QuotaReset` and `QuotaResetRequest`.

This task's code was run in a scratch copy of the repo: the `keys`, `handler`, `proxy`, `traffic` and `db` packages pass. With the `latest != seenReset` guard disabled, `TestSelfResetParallelSubmits` fails with 2 to 5 resets.

- [ ] **Step 1: Write the failing tests** in `internal/keys/self_reset_test.go`:

```go
package keys_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"nineguard/internal/keys"
)

const opus = "Claude-Opus-5-5"

func TestSelfResetGrantedThenPending(t *testing.T) {
	d, _ := newKeysDB(t)
	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	if err := mgr.SetGlobalSelfResets(1); err != nil {
		t.Fatal(err)
	}
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-12-02T10:00:00Z"))
	r, err := mgr.CreateResetRequest(ki.ID, "model", opus, "n", tsUTC("2026-12-02T12:00:00Z"))
	if err != nil || r.Status != "approved" || !r.SelfService {
		t.Fatalf("first = %+v, %v; want a granted self-service reset", r, err)
	}
	if _, err := mgr.CreateResetRequest(ki.ID, "model", opus, "", tsUTC("2026-12-02T12:01:00Z")); !errors.Is(err, keys.ErrNotExhausted) {
		t.Fatalf("after reset err = %v, want ErrNotExhausted", err)
	}
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-12-03T10:00:00Z"))
	r, err = mgr.CreateResetRequest(ki.ID, "model", "claude-opus-5-5", "", tsUTC("2026-12-03T12:00:00Z"))
	if err != nil || r.Status != "pending" || r.SelfService {
		t.Fatalf("second = %+v, %v; want pending", r, err)
	}
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-12-08T10:00:00Z"))
	r, err = mgr.CreateResetRequest(ki.ID, "model", opus, "", tsUTC("2026-12-08T12:00:00Z"))
	if err != nil || r.Status != "approved" {
		t.Fatalf("next window = %+v, %v; want approved", r, err)
	}
	hist, err := mgr.ListQuotaResets(ki.ID, 0)
	if err != nil || len(hist) != 2 || !hist[0].SelfService || hist[0].ResetBy != "system" || hist[0].RequestID == nil {
		t.Fatalf("history = %+v, %v", hist, err)
	}
}

func TestSelfResetAdminResetDoesNotCount(t *testing.T) {
	d, _ := newKeysDB(t)
	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	if err := mgr.SetGlobalSelfResets(1); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ResetQuota(ki.ID, "model", opus, "admin", "", tsUTC("2026-12-01T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-12-02T10:00:00Z"))
	r, err := mgr.CreateResetRequest(ki.ID, "model", opus, "", tsUTC("2026-12-02T12:00:00Z"))
	if err != nil || r.Status != "approved" {
		t.Fatalf("r = %+v, %v; want approved", r, err)
	}
}

func TestSelfResetGlobalZeroAndTotal(t *testing.T) {
	d, _ := newKeysDB(t)
	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "total")
	if err := mgr.SetGlobalSelfResets(1); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetGlobalSelfResets(101); err == nil {
		t.Fatal("101 accepted")
	}
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-01-02T10:00:00Z"))
	if r, err := mgr.CreateResetRequest(ki.ID, "model", opus, "", tsUTC("2026-01-03T00:00:00Z")); err != nil || r.Status != "approved" {
		t.Fatalf("total first = %+v, %v", r, err)
	}
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-11-02T10:00:00Z"))
	if r, err := mgr.CreateResetRequest(ki.ID, "model", opus, "", tsUTC("2026-11-03T00:00:00Z")); err != nil || r.Status != "pending" {
		t.Fatalf("total second = %+v, %v; want pending", r, err)
	}
	mgr2, k2 := setupModelQuotaKey(t, d, "zero", 1000, "weekly")
	if err := mgr2.SetGlobalSelfResets(0); err != nil {
		t.Fatal(err)
	}
	insertTrafficAt(t, d, k2.ID, opus, 1000, tsUTC("2026-12-02T10:00:00Z"))
	if r, err := mgr2.CreateResetRequest(k2.ID, "model", opus, "", tsUTC("2026-12-02T12:00:00Z")); err != nil || r.Status != "pending" {
		t.Fatalf("global 0 = %+v, %v; want pending", r, err)
	}
}

// Two submits on one exhaustion must spend one reset, even with allowance for more.
func TestSelfResetParallelSubmits(t *testing.T) {
	d, _ := newKeysDB(t)
	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	if err := mgr.SetGlobalSelfResets(1); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetGlobalSelfResets(5); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	insertTrafficAt(t, d, ki.ID, opus, 1000, now.Add(-time.Second))
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = mgr.CreateResetRequest(ki.ID, "model", opus, "", now) }()
	}
	wg.Wait()
	if hist, err := mgr.ListQuotaResets(ki.ID, 0); err != nil || len(hist) != 1 {
		t.Fatalf("resets = %d, %v; want 1", len(hist), err)
	}
}
```

- [ ] **Step 2: Run** `CGO_ENABLED=0 go test -tags server ./internal/keys`. Expected: the build fails on `SetGlobalSelfResets` and `SelfService`.
- [ ] **Step 3: Create** `internal/keys/self_reset.go`:

```go
package keys

import (
	"database/sql"
	"fmt"
	"strconv"
	"time"

	"nineguard/internal/traffic"
)

// Self-Service Resets (ADR 0018): how many times per Quota Window a key holder may reset an
// exhausted quota row without admin approval.
const (
	MaxSelfResets     = 100
	defaultSelfResets = 1
	selfResetActor    = "system" // reset_by / decided_by; quota_resets.self_service identifies the reset
)

// SelfResetsChange says what a key update does to the key's own allowance. A nil
// *SelfResetsChange leaves it untouched; a nil Value makes the key follow the global setting.
type SelfResetsChange struct{ Value *int }

type rowQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
}

func ValidateSelfResets(n int) error {
	if n < 0 || n > MaxSelfResets {
		return fmt.Errorf("quota_self_resets must be between 0 and %d", MaxSelfResets)
	}
	return nil
}

// selfResetAllowance reads the key's own allowance (nil = follows the global one) and the one in
// effect. It is read on demand, not cached: only reset requests and quota views need it.
func selfResetAllowance(q rowQuerier, keyID string) (own *int, effective int, err error) {
	var ownVal sql.NullInt64
	var global sql.NullString
	if err := q.QueryRow(`SELECT (SELECT quota_self_resets FROM api_keys WHERE id = ?),
		(SELECT value FROM settings WHERE key = 'quota_self_resets')`, keyID).Scan(&ownVal, &global); err != nil {
		return nil, 0, fmt.Errorf("read self-service reset allowance: %w", err)
	}
	effective = defaultSelfResets
	if n, err := strconv.Atoi(global.String); err == nil && ValidateSelfResets(n) == nil {
		effective = n
	}
	if ownVal.Valid {
		n := int(ownVal.Int64)
		return &n, n, nil
	}
	return nil, effective, nil
}

// GlobalSelfResets is the allowance of every key without its own.
func (m *Manager) GlobalSelfResets() (int, error) {
	_, n, err := selfResetAllowance(m.db, "")
	return n, err
}

func (m *Manager) SetGlobalSelfResets(n int) error {
	if err := ValidateSelfResets(n); err != nil {
		return err
	}
	_, err := m.db.Exec(`INSERT INTO settings (key,value,updated_at) VALUES ('quota_self_resets',?,CURRENT_TIMESTAMP)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=CURRENT_TIMESTAMP`, strconv.Itoa(n))
	return err
}

// SelfResetUsage is one key's allowance plus its Self-Service Reset instants per quota row.
type SelfResetUsage struct {
	Own   *int
	Limit int
	times map[string][]time.Time
}

func (m *Manager) SelfResetUsage(keyID string) (SelfResetUsage, error) {
	own, limit, err := selfResetAllowance(m.db, keyID)
	if err != nil {
		return SelfResetUsage{}, err
	}
	times, err := traffic.SelfResetTimes(m.db, keyID)
	if err != nil {
		return SelfResetUsage{}, err
	}
	return SelfResetUsage{Own: own, Limit: limit, times: times}, nil
}

// Count is how many Self-Service Resets a row got since windowStart; Left is what remains.
func (u SelfResetUsage) Count(scopeID string, windowStart time.Time) int {
	n, _ := traffic.CountResets(u.times[scopeID], windowStart)
	return n
}

func (u SelfResetUsage) Left(scopeID string, windowStart time.Time) int {
	return max(0, u.Limit-u.Count(scopeID, windowStart))
}
```

- [ ] **Step 4: Apply this change** to the existing files:

```diff
--- a/internal/db/db.go
+++ b/internal/db/db.go
@@ -349,6 +349,11 @@
 		return fmt.Errorf("create quota reset tables: %w", err)
 	}
 
+	// Self-Service Resets (ADR 0018): NULL on a key follows the global setting.
+	_, _ = d.Exec("ALTER TABLE quota_resets ADD COLUMN self_service INTEGER NOT NULL DEFAULT 0")
+	_, _ = d.Exec("ALTER TABLE api_keys ADD COLUMN quota_self_resets INTEGER")
+	_, _ = d.Exec("INSERT OR IGNORE INTO settings (key, value) VALUES ('quota_self_resets', '1')")
+
 	// Upstream quotas (ADR 0009)
 	_, _ = d.Exec("ALTER TABLE providers ADD COLUMN quota_type TEXT DEFAULT 'disabled'")
 	_, _ = d.Exec("ALTER TABLE providers ADD COLUMN quota_auth_secret TEXT DEFAULT ''")
--- a/internal/traffic/quota_reset.go
+++ b/internal/traffic/quota_reset.go
@@ -24,13 +24,22 @@
 
 // ResetTimes returns all quota reset instants for keyID grouped by ResetScopeID, ascending in UTC.
 func ResetTimes(d *db.DB, keyID string) (map[string][]time.Time, error) {
+	return resetTimes(d, keyID, false)
+}
+
+// SelfResetTimes is ResetTimes for Self-Service Resets only (ADR 0018).
+func SelfResetTimes(d *db.DB, keyID string) (map[string][]time.Time, error) {
+	return resetTimes(d, keyID, true)
+}
+
+func resetTimes(d *db.DB, keyID string, selfOnly bool) (map[string][]time.Time, error) {
 	out := map[string][]time.Time{}
 	if d == nil {
 		return out, nil
 	}
 	rows, err := d.Query(
-		`SELECT scope, model_id, reset_at FROM quota_resets WHERE api_key_id = ? ORDER BY reset_at ASC, id ASC`,
-		keyID,
+		`SELECT scope, model_id, reset_at FROM quota_resets WHERE api_key_id = ? AND (self_service = 1 OR NOT ?) ORDER BY reset_at ASC, id ASC`,
+		keyID, selfOnly,
 	)
 	if err != nil {
 		return nil, fmt.Errorf("query quota resets: %w", err)
--- a/internal/keys/quota_reset.go
+++ b/internal/keys/quota_reset.go
@@ -34,6 +34,7 @@
 	ResetAt     time.Time `json:"reset_at"`
 	ResetBy     string    `json:"reset_by"`
 	RequestID   *int64    `json:"request_id,omitempty"`
+	SelfService bool      `json:"self_service"`
 	Note        string    `json:"note"`
 }
 
@@ -225,7 +226,7 @@
 				}
 			}
 		}
-		r, err := m.resetQuotaTx(tx, ki, tgt.scope, tgt.modelID, tgt.usageBefore, by, cleanNote, reqID, now)
+		r, err := m.resetQuotaTx(tx, ki, tgt.scope, tgt.modelID, tgt.usageBefore, by, cleanNote, reqID, false, now)
 		if err != nil {
 			return nil, err
 		}
@@ -238,7 +239,7 @@
 }
 
 // resetQuotaTx writes one quota_resets row via tx without reading usage or opening other queries.
-func (m *Manager) resetQuotaTx(tx *sql.Tx, ki *KeyInfo, scope, modelID string, usageBefore int64, by, note string, requestID *int64, now time.Time) (QuotaReset, error) {
+func (m *Manager) resetQuotaTx(tx *sql.Tx, ki *KeyInfo, scope, modelID string, usageBefore int64, by, note string, requestID *int64, selfService bool, now time.Time) (QuotaReset, error) {
 	cleanNote, err := normalizeNote(note)
 	if err != nil {
 		return QuotaReset{}, err
@@ -277,9 +278,9 @@
 	}
 
 	res, err := tx.Exec(
-		`INSERT INTO quota_resets (api_key_id, scope, model_id, quota_period, quota_limit, usage_before, reset_at, reset_by, request_id, note)
-		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
-		ki.ID, scope, normModelID, period, limit, usageBefore, timeutil.SQLiteTime(resetAt), by, reqID, cleanNote,
+		`INSERT INTO quota_resets (api_key_id, scope, model_id, quota_period, quota_limit, usage_before, reset_at, reset_by, request_id, note, self_service)
+		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
+		ki.ID, scope, normModelID, period, limit, usageBefore, timeutil.SQLiteTime(resetAt), by, reqID, cleanNote, selfService,
 	)
 	if err != nil {
 		return QuotaReset{}, fmt.Errorf("insert quota reset: %w", err)
@@ -300,6 +301,7 @@
 		ResetAt:     resetAt,
 		ResetBy:     by,
 		RequestID:   requestID,
+		SelfService: selfService,
 		Note:        cleanNote,
 	}, nil
 }
@@ -310,7 +312,7 @@
 		limit = defaultResetsLimit
 	}
 	rows, err := m.db.Query(
-		`SELECT id, api_key_id, scope, model_id, quota_period, quota_limit, usage_before, reset_at, reset_by, request_id, note
+		`SELECT id, api_key_id, scope, model_id, quota_period, quota_limit, usage_before, reset_at, reset_by, request_id, note, self_service
 		 FROM quota_resets
 		 WHERE api_key_id = ?
 		 ORDER BY reset_at DESC, id DESC
@@ -327,7 +329,7 @@
 		var r QuotaReset
 		var resetAtStr string
 		var reqID sql.NullInt64
-		if err := rows.Scan(&r.ID, &r.KeyID, &r.Scope, &r.ModelID, &r.Period, &r.Limit, &r.UsageBefore, &resetAtStr, &r.ResetBy, &reqID, &r.Note); err != nil {
+		if err := rows.Scan(&r.ID, &r.KeyID, &r.Scope, &r.ModelID, &r.Period, &r.Limit, &r.UsageBefore, &resetAtStr, &r.ResetBy, &reqID, &r.Note, &r.SelfService); err != nil {
 			return nil, fmt.Errorf("scan quota reset: %w", err)
 		}
 		norm := timeutil.NormalizeSQLiteTime(resetAtStr)
--- a/internal/keys/reset_request.go
+++ b/internal/keys/reset_request.go
@@ -31,6 +31,8 @@
 	CreatedAt time.Time  `json:"created_at"`
 	DecidedAt *time.Time `json:"decided_at,omitempty"`
 	DecidedBy string     `json:"decided_by,omitempty"`
+	// SelfService: granted at once from the row's allowance (ADR 0018).
+	SelfService bool `json:"self_service"`
 }
 
 var (
@@ -40,12 +42,13 @@
 )
 
 type resolvedQuotaRow struct {
-	scope     string
-	modelID   string
-	period    string
-	limit     int64
-	usage     int64
-	windowEnd time.Time
+	scope       string
+	modelID     string
+	period      string
+	limit       int64
+	usage       int64
+	windowStart time.Time
+	windowEnd   time.Time
 }
 
 func (m *Manager) cachedKeysByID() map[string]*KeyInfo {
@@ -115,12 +118,14 @@
 		if err != nil {
 			return resolvedQuotaRow{}, err
 		}
+		start, _ := traffic.CalcQuotaWindow(ki.QuotaPeriod, ki.ResetRule, now)
 		return resolvedQuotaRow{
-			scope:     traffic.ResetScopeKey,
-			period:    ki.QuotaPeriod,
-			limit:     ki.QuotaLimit,
-			usage:     usage,
-			windowEnd: windowEnd.UTC().Truncate(time.Second),
+			windowStart: start,
+			scope:       traffic.ResetScopeKey,
+			period:      ki.QuotaPeriod,
+			limit:       ki.QuotaLimit,
+			usage:       usage,
+			windowEnd:   windowEnd.UTC().Truncate(time.Second),
 		}, nil
 
 	case traffic.ResetScopeModel:
@@ -137,12 +142,13 @@
 			return resolvedQuotaRow{}, err
 		}
 		return resolvedQuotaRow{
-			scope:     traffic.ResetScopeModel,
-			modelID:   strings.ToLower(mq.ModelID),
-			period:    mq.QuotaPeriod,
-			limit:     mq.QuotaLimit,
-			usage:     usageByModel[strings.ToLower(mq.ModelID)],
-			windowEnd: windowEnd.UTC().Truncate(time.Second),
+			windowStart: start,
+			scope:       traffic.ResetScopeModel,
+			modelID:     strings.ToLower(mq.ModelID),
+			period:      mq.QuotaPeriod,
+			limit:       mq.QuotaLimit,
+			usage:       usageByModel[strings.ToLower(mq.ModelID)],
+			windowEnd:   windowEnd.UTC().Truncate(time.Second),
 		}, nil
 
 	default:
@@ -158,7 +164,7 @@
 	if err := rows.Scan(
 		&r.ID, &r.KeyID, &r.Scope, &r.ModelID, &r.Period,
 		&windowEndStr, &r.UsageAt, &r.Limit, &r.Note, &r.Status, &r.Reason,
-		&createdAtStr, &decidedAt, &decidedBy,
+		&createdAtStr, &decidedAt, &decidedBy, &r.SelfService,
 	); err != nil {
 		return QuotaResetRequest{}, fmt.Errorf("scan reset request: %w", err)
 	}
@@ -188,7 +194,20 @@
 	return r, nil
 }
 
-// CreateResetRequest files a pending reset request for an exhausted quota row.
+// latestResetID is the newest quota_resets id of one row, 0 when it was never reset.
+func latestResetID(q rowQuerier, keyID, scope, modelID string) (int64, error) {
+	var id int64
+	err := q.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM quota_resets WHERE api_key_id = ? AND scope = ? AND model_id = ?`,
+		keyID, scope, modelID).Scan(&id)
+	if err != nil {
+		return 0, fmt.Errorf("read latest quota reset: %w", err)
+	}
+	return id, nil
+}
+
+// CreateResetRequest files a reset request for an exhausted quota row. While the row has
+// Self-Service Reset allowance left in its window the request is approved at once with a linked
+// reset (ADR 0018); otherwise it is pending until an admin decides.
 // Any stale pending request for the same key and row is marked expired in the same transaction.
 func (m *Manager) CreateResetRequest(keyID, scope, modelID, note string, now time.Time) (*QuotaResetRequest, error) {
 	cleanNote, err := normalizeNote(note)
@@ -200,6 +219,19 @@
 	if ki == nil {
 		return nil, ErrNoQuotaRow
 	}
+	// Read before usage and compared inside the transaction: a reset that lands in between
+	// already cleared this exhaustion, so a second submit must not spend another one.
+	normScope := strings.ToLower(strings.TrimSpace(scope))
+	normModel := ""
+	if normScope == traffic.ResetScopeModel {
+		if mq := ki.ModelQuotaFor(modelID); mq != nil {
+			normModel = strings.ToLower(mq.ModelID)
+		}
+	}
+	seenReset, err := latestResetID(m.db, ki.ID, normScope, normModel)
+	if err != nil {
+		return nil, err
+	}
 	row, err := m.resolveRowUsage(ki, scope, modelID, now)
 	if err != nil {
 		return nil, err
@@ -218,6 +250,14 @@
 	}
 	defer tx.Rollback()
 
+	latest, err := latestResetID(tx, ki.ID, row.scope, row.modelID)
+	if err != nil {
+		return nil, err
+	}
+	if latest != seenReset {
+		return nil, ErrNotExhausted
+	}
+
 	if _, err := tx.Exec(
 		`UPDATE quota_reset_requests
 		 SET status = 'expired'
@@ -243,23 +283,50 @@
 	if err != nil {
 		return nil, fmt.Errorf("last insert id: %w", err)
 	}
+
+	// Inserted as pending first, so the one-pending index still rejects a duplicate.
+	_, allowance, err := selfResetAllowance(tx, ki.ID)
+	if err != nil {
+		return nil, err
+	}
+	var used int
+	if err := tx.QueryRow(`SELECT COUNT(*) FROM quota_resets
+		WHERE api_key_id = ? AND scope = ? AND model_id = ? AND self_service = 1 AND reset_at >= ?`,
+		ki.ID, row.scope, row.modelID, timeutil.SQLiteTime(row.windowStart)).Scan(&used); err != nil {
+		return nil, fmt.Errorf("count self-service resets: %w", err)
+	}
+	status, decidedBy := "pending", ""
+	var decidedAt *time.Time
+	if used < allowance {
+		status, decidedBy, decidedAt = "approved", selfResetActor, &nowUTC
+		if _, err := tx.Exec(`UPDATE quota_reset_requests SET status = 'approved', decided_at = ?, decided_by = ? WHERE id = ?`,
+			nowStr, selfResetActor, id); err != nil {
+			return nil, fmt.Errorf("approve self-service reset: %w", err)
+		}
+		if _, err := m.resetQuotaTx(tx, ki, row.scope, row.modelID, row.usage, selfResetActor, cleanNote, &id, true, now); err != nil {
+			return nil, err
+		}
+	}
 	if err := tx.Commit(); err != nil {
 		return nil, err
 	}
 
 	return &QuotaResetRequest{
-		ID:        id,
-		KeyID:     ki.ID,
-		KeyName:   ki.Name,
-		Scope:     row.scope,
-		ModelID:   row.modelID,
-		Period:    row.period,
-		WindowEnd: row.windowEnd,
-		UsageAt:   row.usage,
-		Limit:     row.limit,
-		Note:      cleanNote,
-		Status:    "pending",
-		CreatedAt: nowUTC,
+		SelfService: status == "approved",
+		DecidedAt:   decidedAt,
+		DecidedBy:   decidedBy,
+		ID:          id,
+		KeyID:       ki.ID,
+		KeyName:     ki.Name,
+		Scope:       row.scope,
+		ModelID:     row.modelID,
+		Period:      row.period,
+		WindowEnd:   row.windowEnd,
+		UsageAt:     row.usage,
+		Limit:       row.limit,
+		Note:        cleanNote,
+		Status:      status,
+		CreatedAt:   nowUTC,
 	}, nil
 }
 
@@ -271,7 +338,8 @@
 	nowStr := timeutil.SQLiteTime(nowUTC)
 
 	query := `SELECT id, api_key_id, scope, model_id, quota_period, window_end, usage_at, quota_limit,
-	                 note, status, reason, created_at, decided_at, decided_by
+	                 note, status, reason, created_at, decided_at, decided_by,
+		        EXISTS (SELECT 1 FROM quota_resets qr WHERE qr.request_id = quota_reset_requests.id AND qr.self_service = 1)
 	          FROM quota_reset_requests`
 	var args []any
 
@@ -388,7 +456,7 @@
 		return nil, ErrRequestClosed
 	}
 
-	reset, err := m.resetQuotaTx(tx, ki, row.scope, row.modelID, row.usage, by, note, &id, now)
+	reset, err := m.resetQuotaTx(tx, ki, row.scope, row.modelID, row.usage, by, note, &id, false, now)
 	if err != nil {
 		return nil, err
 	}
@@ -449,7 +517,8 @@
 	nowStr := timeutil.SQLiteTime(nowUTC)
 	rows, err := m.db.Query(
 		`SELECT id, api_key_id, scope, model_id, quota_period, window_end, usage_at, quota_limit,
-		        note, status, reason, created_at, decided_at, decided_by
+		        note, status, reason, created_at, decided_at, decided_by,
+		        EXISTS (SELECT 1 FROM quota_resets qr WHERE qr.request_id = quota_reset_requests.id AND qr.self_service = 1)
 		 FROM quota_reset_requests
 		 WHERE api_key_id = ? AND status != 'expired' AND window_end > ?
 		 ORDER BY created_at DESC, id DESC`,
```

- [ ] **Step 5: Keep the admin-flow tests on the admin flow** by setting the allowance to 0 in their setup:

```diff
--- a/internal/keys/reset_request_test.go
+++ b/internal/keys/reset_request_test.go
@@ -25,6 +25,9 @@
 	if err != nil {
 		t.Fatal(err)
 	}
+	if err := mgr.SetGlobalSelfResets(0); err != nil { // these tests cover the admin flow
+		t.Fatal(err)
+	}
 	return mgr, ki
 }
 
@@ -74,6 +77,9 @@
 	defer d.Close()
 
 	mgr := keys.NewManager(d, "")
+	if err := mgr.SetGlobalSelfResets(0); err != nil {
+		t.Fatal(err)
+	}
 	ki, err := mgr.CreateKeyWithOptions("bot", keys.CreateKeyOptions{
 		QuotaMode:   "key",
 		QuotaLimit:  500,
@@ -409,6 +415,9 @@
 	defer d.Close()
 
 	mgr := keys.NewManager(d, "")
+	if err := mgr.SetGlobalSelfResets(0); err != nil {
+		t.Fatal(err)
+	}
 	kDaily, err := mgr.CreateKeyWithOptions("daily-key", keys.CreateKeyOptions{
 		QuotaMode:   "key",
 		QuotaLimit:  100,
--- a/internal/handler/quota_reset_test.go
+++ b/internal/handler/quota_reset_test.go
@@ -17,6 +17,9 @@
 
 func setupQuotaResetTestKey(t *testing.T, h *Handler, d *db.DB, name string, limit int64) *keys.KeyInfo {
 	t.Helper()
+	if err := h.keys.SetGlobalSelfResets(0); err != nil { // these tests cover the admin flow
+		t.Fatal(err)
+	}
 	if _, err := d.Exec(`INSERT OR IGNORE INTO models (id, name, provider_id, enabled) VALUES ('Claude-Opus-5-5', 'Opus 5.5', 'p', 1)`); err != nil {
 		t.Fatal(err)
 	}
--- a/internal/proxy/quota_reset_request_test.go
+++ b/internal/proxy/quota_reset_request_test.go
@@ -40,6 +40,9 @@
 	if err != nil {
 		t.Fatal(err)
 	}
+	if err := km.SetGlobalSelfResets(0); err != nil { // these tests cover the admin flow
+		t.Fatal(err)
+	}
 	return &resetReqTestEnv{p: p, km: km, tm: tm, d: d}
 }
 
```

- [ ] **Step 6: Run** `CGO_ENABLED=0 go test -tags server ./internal/db ./internal/traffic ./internal/keys ./internal/handler ./internal/proxy`. Expected: all `ok`. Also run `go test -tags server -count=20 -run Parallel ./internal/keys`.
- [ ] **Step 7: Add three tests** to `self_reset_test.go` and see them pass:
  - `GlobalSelfResets()` is 1 on a fresh database, and still the saved value after `db.InitDB` runs a second time on the same file;
  - two Model Quotas of one key each get their own reset;
  - with a Key Reset Schedule in `Asia/Jakarta`, the allowance renews at that schedule's window start, not at 00:00 UTC.
- [ ] **Step 8: Commit** `feat(keys): self-service quota resets within an allowance`

---

### Task 2: Per-key override and global setting

**Files:** modify `internal/keys/keys.go`, `internal/keys/modelquota.go`, `internal/handler/handler.go`, `cmd/nineguard/main.go`; create `internal/handler/self_reset.go`, `internal/handler/self_reset_test.go`.

- [ ] **Step 1: Write failing handler tests**, reusing `setupTestHandler` and the admin/operator contexts in `quota_reset_test.go`:
  - create with `"quota_self_resets": 3` returns 3, and `GET /keys/{id}` returns 3;
  - an update without the field keeps 3, `0` stores 0, and `null` returns null;
  - `-1`, `101`, `1.5` and `"2"` give 400 on create, update and the global setting, and store nothing;
  - `GET /settings/quota-self-resets` returns 1 on a fresh database; an admin `POST` of 2 returns 2; an operator `POST` gives 403 and leaves 2;
  - a body without `quota_self_resets` on the global `POST` gives 400.
- [ ] **Step 2: Keys package.**
  - `KeyInfo`: add ``QuotaSelfResets *int `json:"quota_self_resets"` `` after `ResetRule`, commented "own allowance; nil = follows the global setting. Filled on single-key reads only."
  - `GetKey`: after `ki.ModelQuotas, _ = m.GetModelQuotas(id)`, set it from `selfResetAllowance(m.db, id)` and return its error.
  - `CreateKeyOptions`: add `SelfResets *int`. Add the column to the `INSERT INTO api_keys` statement, and set the field on the returned `KeyInfo`.
  - `KeyUpdate`: add `SelfResets *SelfResetsChange // nil leaves the key's own allowance alone (ADR 0018)`. In `UpdateKeyAll`, beside the `CostVisibility` block and using `tx`:

```go
	if u.SelfResets != nil {
		if _, err := tx.Exec(`UPDATE api_keys SET quota_self_resets = ? WHERE id = ?`, u.SelfResets.Value, id); err != nil {
			return nil, err
		}
	}
```

- [ ] **Step 3: Handler.** In `internal/handler/self_reset.go`:

```go
// parseSelfResets reads quota_self_resets: absent = nil, null = follow the global setting.
func parseSelfResets(raw json.RawMessage) (*keys.SelfResetsChange, error) {
	if raw == nil {
		return nil, nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return &keys.SelfResetsChange{}, nil
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil, fmt.Errorf("quota_self_resets must be a whole number or null")
	}
	if err := keys.ValidateSelfResets(n); err != nil {
		return nil, err
	}
	return &keys.SelfResetsChange{Value: &n}, nil
}
```

  - Add ``SelfResets json.RawMessage `json:"quota_self_resets"` `` to the `CreateKey` and `UpdateKey` bodies. Parse it next to `parseOptSchedule`, with 400 on error.
  - `GetGlobalSelfResets` returns `{"quota_self_resets": n}`.
  - `SetGlobalSelfResets` checks for admin ("Only administrators can change self-service resets"), rejects an absent or null value with 400, saves, audits `quota.self_resets.set` with target `global` and details `value=<n>`, and returns the saved value.
  - Register `GET` and `POST /api/v1/settings/quota-self-resets` beside the reset-schedule routes in `main.go`.
- [ ] **Step 4: Run** the `keys` and `handler` tests. Expected: `ok`.
- [ ] **Step 5: Commit** `feat(keys): per-key and global self-service reset allowance`

---

### Task 3: Quota views and audit

**Files:** modify `internal/keys/modelquota.go`, `internal/keys/overview.go`, `internal/upstream/types.go`, `internal/proxy/proxy.go`, `cmd/nineguard/main.go`; test in `internal/keys/self_reset_test.go` and `internal/proxy/quota_reset_request_test.go`.

- [ ] **Step 1: Write failing tests:**
  - after one self-service reset, `QuotaOverview` shows `self_reset_count` 1 and `self_resets_limit` 1 on the row, for a Key Quota key and a Model Quota key;
  - `GET /v1/quota` shows `self_resets_limit` 1 with `self_resets_left` 1 before the reset and 0 after, in both modes;
  - `POST /v1/quota/reset-requests` returns 201 with `request.status` `approved`, and the next proxied quota check admits the key;
  - it produces exactly one audit entry `key.quota.reset_self`, a pending request produces none, and the raw key is not in the entry.
- [ ] **Step 2: Dashboard rows.** Add to `ModelQuota`: ``SelfResetCount int `json:"self_reset_count"` `` and ``SelfResetsLimit int `json:"self_resets_limit"` ``. Fill both in `AnnotateModelQuotas` and in the Key Quota branch of `QuotaOverview`, from one `m.SelfResetUsage(ki.ID)` call per key, made while no rows are open. Add ``QuotaSelfResets *int `json:"quota_self_resets"` `` to `OverviewKey` from `usage.Own`.
- [ ] **Step 3: Key holder rows.** Add ``SelfResetsLimit int `json:"self_resets_limit"` `` and ``SelfResetsLeft int `json:"self_resets_left"` `` to `ClientKeyBudget` and `ModelQuotaSummary` in `internal/upstream/types.go`. Fill them in the `/v1/quota` handler next to `CountResets`, using the same `start`.
- [ ] **Step 4: Audit.** Add an `audit func(syslog.AuditEntry)` field and `SetAudit(fn)` to `Proxy`, and call `revProxy.SetAudit(syslogMgr.RecordAudit)` in `main.go`. In `handleCreateResetRequest`, when `req.SelfService` and `p.audit != nil`, record: action `key.quota.reset_self`, username `portal`, target `key:<id>`, status `success`, details `<scope> <model id>` trimmed, and the client IP. `ServeHTTP` already computes `clientIP` (`proxy.go:189`), so pass it to `handleCreateResetRequest` as a new argument.
- [ ] **Step 5: Run** the `keys`, `proxy` and `handler` tests, then `go build -tags server ./...`.
- [ ] **Step 6: Commit** `feat(proxy): show and audit self-service resets`

---

### Task 4: Portal

**Files:** modify `web/static/js/portalhelpers.js`, `web/static/js/portal.js`; test in `web/jstest/portalhelpers.test.mjs`.

- [ ] **Step 1: Write failing tests** for `budgetSummary` carrying `selfLimit` and `selfLeft` in both modes (missing fields give 0), and for the new pure helper:

```js
// What the reset control says for an exhausted row (ADR 0018).
export function resetControlText(row) {
  const limit = row?.selfLimit || 0;
  const left = row?.selfLeft || 0;
  const span = row?.period === 'total' ? 'for this key' : 'this window';
  if (limit > 0 && left > 0) {
    return { self: true, open: 'Reset now', submit: 'Reset now', hint: `${left} of ${limit} self-service resets left ${span}` };
  }
  return {
    self: false, open: 'Request reset', submit: 'Send request',
    hint: limit > 0 ? 'No self-service resets left. An admin has to approve.' : '',
  };
}
```

- [ ] **Step 2: Use it** in `renderResetRequestControl`:
  - the open and submit buttons take their labels from it, and `hint` shows as `pt-sub` text when it is not empty;
  - when `self`, the open form also shows "Next scheduled reset: in <formatResetIn(row.resetAt)>", or nothing for a `total` quota;
  - the toast follows the response, not the button: `request.status === 'approved'` gives "Quota reset.", anything else "Reset request sent.";
  - a `not_exhausted` error reloads the portal data, because another tab may already have reset the row;
  - the pending and rejected states stay as they are.
- [ ] **Step 3: Run** `node --test web/jstest/*.mjs` and `node --check` on both files.
- [ ] **Step 4: Commit** `feat(ui): self-service reset in the portal`

---

### Task 5: Dashboard UI

**Files:** modify `web/static/js/quotareset.js`, `web/static/js/views/quotas.js`, `web/static/js/views/dashboard.js`, `web/static/js/views/keyquota.js`; create `web/static/js/views/selfresets.js`; test in `web/jstest/quotareset.test.mjs`.

- [ ] **Step 1: Write failing tests, then the helpers** in `quotareset.js`:
  - `resetLabel({reset_count: 2, self_reset_count: 1})` is `Reset 2× this window (1 self-service)`; without self-service resets it stays `Reset 2× this window`;
  - `resetSource(r)` returns `Self-service` when `self_service`, `Request` when `request_id`, else `Admin`. The history dialog uses it;
  - `recentSelfResets(requests, now)` counts entries with `self_service` whose `decided_at` is within the last 24 hours, and ignores bad dates.
- [ ] **Step 2: Dashboard card.** Also load `/quota-reset-requests?status=approved`, with the same `.catch` fallback as the pending call. When `recentSelfResets` is above 0, append one muted line "N self-service reset(s) in the last 24 hours" with a link to Quotas, using the correct singular. Show the card when there are items or this line. Do not change the nav badge.
- [ ] **Step 3: Global dialog.** `selfresets.js` exports `openSelfResetsDialog({ onChanged })`, built on `formDialog` like `globalschedule.js`:
  - title "Self-service resets" and one number input (0 to 100, step 1);
  - help text "How many times per window a key holder can reset an exhausted quota without admin approval. 0 turns this off.";
  - warning text "Each self-service reset can add up to one more full quota per window. Keys with their own value are not affected.";
  - it saves to `/settings/quota-self-resets`.
  
  In `quotas.js`, add a "Self-service resets" button beside `scheduleBtn`. Only admins see it, and it hides with the Upstream tab the same way.
- [ ] **Step 4: Key form.** In `keyquota.js`, below the schedule controls and shown whenever the key has any quota, including `total`:
  - a "Self-service resets" segment: "Use global (N)" or "Custom", the latter with a 0 to 100 number input;
  - N comes from `GET /settings/quota-self-resets`, and the stored value from the `GET /keys/{id}` this section already makes;
  - `payload()` sends `quota_self_resets` as null or a number, and leaves it out until the stored value has loaded, like `model_quotas`;
  - `problem()` reports a custom value that is empty, not whole, or out of range.
- [ ] **Step 5: Run** the JS tests and `node --check` on every edited file.
- [ ] **Step 6: Commit** `feat(ui): manage and show self-service resets`

---

### Task 6: Docs

- [ ] **ADR** `docs/adr/0018-self-service-quota-resets.md`, in the format of 0017: context, options (allowance per row, per key, or raising limits), decision, and consequences including "usage per window can reach limit × (1 + allowance)". Mark ADR 0017 Decisions 5 and 8 as amended in its `Status` line.
- [ ] **`GLOSSARY.md`**: add **Self-Service Reset** and **Self-Service Reset Allowance**; update **Quota Reset** and **Quota Reset Request**, which currently say a dashboard user always decides.
- [ ] **`README.md`** and **`README.id.md`**: the manual reset feature row and the endpoint list. State that existing keys get the default of 1 on upgrade and that 0 restores approval for every reset.
- [ ] **`docs/ARCHITECTURE.md`** (Indonesian): the quota reset section, if it describes requests.
- [ ] Spec: `Status: Implemented`.
- [ ] **Commit** `docs: self-service quota resets (ADR 0018)`

---

### Task 7: Final verification

- [ ] `CGO_ENABLED=0 go vet -tags server ./...`, `go test -tags server ./...` and `go build -tags server ./...`
- [ ] `node --test web/jstest/*.mjs`, and `node --check` on every edited JS file
- [ ] `git grep -n -i "auto_reset\|automatic reset\|auto reset" -- internal web` returns nothing new
- [ ] In a browser, with a scratch data directory, auth on, an admin and an operator, at desktop and 390px widths, in dark and light themes:
  - portal: exhaust a row, use "Reset now", exhaust it again, and see "Request reset" and then the pending state;
  - admin: the Quotas label, history source, dashboard line, global dialog and key form all work, and the saved values survive a reload;
  - operator: no "Self-service resets" button;
  - no console errors and no horizontal overflow.
- [ ] Report the commit hashes, the real gate output, and anything not verified.

---

## Deviations recorded during implementation

- Task 1: the override decision (key 0 above global 1, key 3) is tested in `self_reset_test.go` too, because Task 2's tests only cover storage.
- Task 2: tests and code were written together, so no separate red run.
- Task 3: `ListKeys` annotates with an empty allowance (it only returns the summary), and `QuotaOverview` passes one `SelfResetUsage` to a new `annotateModelQuotas`. The proxy test adds a mock provider, without which Model Quota enforcement is never reached.
- Task 4: `fetchJSON` keeps the error code (`err.code`) so the portal can recognise `not_exhausted`. The hint sits on its own line (`fix(ui)` commit).
- Task 5: the key form disables the number input while it is unused or hidden, so it cannot block Save.
- Task 6: `docs/FUTURE_PLANNED_FEATURES.md` was updated too (AGENTS.md 1.4).
