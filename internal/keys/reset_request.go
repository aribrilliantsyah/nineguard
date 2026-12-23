package keys

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"nineguard/internal/timeutil"
	"nineguard/internal/traffic"
)

const maxListResetRequests = 200

// QuotaResetRequest represents a key holder's request to reset an exhausted quota row (ADR 0017).
type QuotaResetRequest struct {
	ID        int64      `json:"id"`
	KeyID     string     `json:"key_id"`
	KeyName   string     `json:"key_name,omitempty"`
	Scope     string     `json:"scope"`
	ModelID   string     `json:"model_id"`
	Period    string     `json:"quota_period"`
	WindowEnd time.Time  `json:"window_end"`
	UsageAt   int64      `json:"usage_at"`
	Limit     int64      `json:"quota_limit"`
	Note      string     `json:"note"`
	Status    string     `json:"status"`
	Reason    string     `json:"reason"`
	Expired   bool       `json:"expired"`
	CreatedAt time.Time  `json:"created_at"`
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	DecidedBy string     `json:"decided_by,omitempty"`
	// SelfService: granted at once from the row's allowance (ADR 0018).
	SelfService bool `json:"self_service"`
}

var (
	ErrNotExhausted   = errors.New("not_exhausted")
	ErrAlreadyPending = errors.New("already_pending")
	ErrRequestClosed  = errors.New("request_closed")
)

type resolvedQuotaRow struct {
	scope       string
	modelID     string
	period      string
	limit       int64
	usage       int64
	windowStart time.Time
	windowEnd   time.Time
}

func (m *Manager) cachedKeysByID() map[string]*KeyInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]*KeyInfo, len(m.cache))
	for _, ki := range m.cache {
		c := *ki
		c.ModelQuotas = append([]ModelQuota(nil), ki.ModelQuotas...)
		out[ki.ID] = &c
	}
	return out
}

func quotaRowExists(ki *KeyInfo, scope, modelID string) bool {
	if ki == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case traffic.ResetScopeKey:
		return hasKeyQuota(ki)
	case traffic.ResetScopeModel:
		return ki.EnforcesModelQuotas() && ki.ModelQuotaFor(modelID) != nil
	default:
		return false
	}
}

func (m *Manager) expirePendingRequest(id int64) error {
	_, err := m.db.Exec(
		`UPDATE quota_reset_requests SET status = 'expired' WHERE id = ? AND status = 'pending'`,
		id,
	)
	if err != nil {
		return fmt.Errorf("expire reset request: %w", err)
	}
	return nil
}

func parseResetTime(raw string) (time.Time, error) {
	norm := timeutil.NormalizeSQLiteTime(raw)
	if norm == "" {
		return time.Time{}, fmt.Errorf("invalid timestamp %q", raw)
	}
	t, err := time.Parse(time.RFC3339, norm)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse timestamp %q: %w", raw, err)
	}
	return t.UTC(), nil
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") || strings.Contains(msg, "constraint failed: unique")
}

func (m *Manager) resolveRowUsage(ki *KeyInfo, scope, modelID string, now time.Time) (resolvedQuotaRow, error) {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case traffic.ResetScopeKey:
		if !hasKeyQuota(ki) {
			return resolvedQuotaRow{}, ErrNoQuotaRow
		}
		usage, windowEnd, err := traffic.GetQuotaUsage(m.db, ki.ID, ki.QuotaPeriod, ki.ResetRule, now)
		if err != nil {
			return resolvedQuotaRow{}, err
		}
		start, _ := traffic.CalcQuotaWindow(ki.QuotaPeriod, ki.ResetRule, now)
		return resolvedQuotaRow{
			windowStart: start,
			scope:       traffic.ResetScopeKey,
			period:      ki.QuotaPeriod,
			limit:       ki.QuotaLimit,
			usage:       usage,
			windowEnd:   windowEnd.UTC().Truncate(time.Second),
		}, nil

	case traffic.ResetScopeModel:
		if !ki.EnforcesModelQuotas() {
			return resolvedQuotaRow{}, ErrNoQuotaRow
		}
		mq := ki.ModelQuotaFor(modelID)
		if mq == nil {
			return resolvedQuotaRow{}, ErrNoQuotaRow
		}
		start, windowEnd := traffic.CalcQuotaWindow(mq.QuotaPeriod, ki.ResetRule, now)
		usageByModel, err := traffic.GetModelUsageSince(m.db, ki.ID, start)
		if err != nil {
			return resolvedQuotaRow{}, err
		}
		return resolvedQuotaRow{
			windowStart: start,
			scope:       traffic.ResetScopeModel,
			modelID:     strings.ToLower(mq.ModelID),
			period:      mq.QuotaPeriod,
			limit:       mq.QuotaLimit,
			usage:       usageByModel[strings.ToLower(mq.ModelID)],
			windowEnd:   windowEnd.UTC().Truncate(time.Second),
		}, nil

	default:
		return resolvedQuotaRow{}, ErrNoQuotaRow
	}
}

func scanResetRequest(rows *sql.Rows, nowUTC time.Time) (QuotaResetRequest, error) {
	var r QuotaResetRequest
	var windowEndStr, createdAtStr string
	var decidedAt sql.NullString
	var decidedBy sql.NullString
	if err := rows.Scan(
		&r.ID, &r.KeyID, &r.Scope, &r.ModelID, &r.Period,
		&windowEndStr, &r.UsageAt, &r.Limit, &r.Note, &r.Status, &r.Reason,
		&createdAtStr, &decidedAt, &decidedBy, &r.SelfService,
	); err != nil {
		return QuotaResetRequest{}, fmt.Errorf("scan reset request: %w", err)
	}
	var err error
	r.WindowEnd, err = parseResetTime(windowEndStr)
	if err != nil {
		return QuotaResetRequest{}, err
	}
	r.CreatedAt, err = parseResetTime(createdAtStr)
	if err != nil {
		return QuotaResetRequest{}, err
	}
	if decidedAt.Valid && decidedAt.String != "" {
		t, err := parseResetTime(decidedAt.String)
		if err != nil {
			return QuotaResetRequest{}, err
		}
		r.DecidedAt = &t
	}
	if decidedBy.Valid {
		r.DecidedBy = decidedBy.String
	}
	if r.Status == "expired" || (r.Status == "pending" && !r.WindowEnd.After(nowUTC)) {
		r.Status = "expired"
		r.Expired = true
	}
	return r, nil
}

// latestResetID is the newest quota_resets id of one row, 0 when it was never reset.
func latestResetID(q rowQuerier, keyID, scope, modelID string) (int64, error) {
	var id int64
	err := q.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM quota_resets WHERE api_key_id = ? AND scope = ? AND model_id = ?`,
		keyID, scope, modelID).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("read latest quota reset: %w", err)
	}
	return id, nil
}

// CreateResetRequest files a reset request for an exhausted quota row. While the row has
// Self-Service Reset allowance left in its window the request is approved at once with a linked
// reset (ADR 0018); otherwise it is pending until an admin decides.
// Any stale pending request for the same key and row is marked expired in the same transaction.
func (m *Manager) CreateResetRequest(keyID, scope, modelID, note string, now time.Time) (*QuotaResetRequest, error) {
	cleanNote, err := normalizeNote(note)
	if err != nil {
		return nil, err
	}

	ki := m.cachedKeyByID(keyID)
	if ki == nil {
		return nil, ErrNoQuotaRow
	}
	// Read before usage and compared inside the transaction: a reset that lands in between
	// already cleared this exhaustion, so a second submit must not spend another one.
	normScope := strings.ToLower(strings.TrimSpace(scope))
	normModel := ""
	if normScope == traffic.ResetScopeModel {
		if mq := ki.ModelQuotaFor(modelID); mq != nil {
			normModel = strings.ToLower(mq.ModelID)
		}
	}
	seenReset, err := latestResetID(m.db, ki.ID, normScope, normModel)
	if err != nil {
		return nil, err
	}
	row, err := m.resolveRowUsage(ki, scope, modelID, now)
	if err != nil {
		return nil, err
	}
	if row.usage < row.limit {
		return nil, ErrNotExhausted
	}

	nowUTC := now.UTC().Truncate(time.Second)
	nowStr := timeutil.SQLiteTime(nowUTC)
	windowEndStr := timeutil.SQLiteTime(row.windowEnd)

	tx, err := m.db.Begin() // only tx inside: SQLite has a single open connection
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	latest, err := latestResetID(tx, ki.ID, row.scope, row.modelID)
	if err != nil {
		return nil, err
	}
	if latest != seenReset {
		return nil, ErrNotExhausted
	}

	if _, err := tx.Exec(
		`UPDATE quota_reset_requests
		 SET status = 'expired'
		 WHERE api_key_id = ? AND scope = ? AND model_id = ? AND status = 'pending' AND window_end <= ?`,
		ki.ID, row.scope, row.modelID, nowStr,
	); err != nil {
		return nil, fmt.Errorf("expire stale reset requests: %w", err)
	}

	res, err := tx.Exec(
		`INSERT INTO quota_reset_requests
		 (api_key_id, scope, model_id, quota_period, window_end, usage_at, quota_limit, note, status, reason, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', '', ?)`,
		ki.ID, row.scope, row.modelID, row.period, windowEndStr, row.usage, row.limit, cleanNote, nowStr,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return nil, ErrAlreadyPending
		}
		return nil, fmt.Errorf("insert reset request: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("last insert id: %w", err)
	}

	// Inserted as pending first, so the one-pending index still rejects a duplicate.
	_, allowance, err := selfResetAllowance(tx, ki.ID)
	if err != nil {
		return nil, err
	}
	var used int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM quota_resets
		WHERE api_key_id = ? AND scope = ? AND model_id = ? AND self_service = 1 AND reset_at >= ?`,
		ki.ID, row.scope, row.modelID, timeutil.SQLiteTime(row.windowStart)).Scan(&used); err != nil {
		return nil, fmt.Errorf("count self-service resets: %w", err)
	}
	status, decidedBy := "pending", ""
	var decidedAt *time.Time
	if used < allowance {
		status, decidedBy, decidedAt = "approved", selfResetActor, &nowUTC
		if _, err := tx.Exec(`UPDATE quota_reset_requests SET status = 'approved', decided_at = ?, decided_by = ? WHERE id = ?`,
			nowStr, selfResetActor, id); err != nil {
			return nil, fmt.Errorf("approve self-service reset: %w", err)
		}
		if _, err := m.resetQuotaTx(tx, ki, row.scope, row.modelID, row.usage, selfResetActor, cleanNote, &id, true, now); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &QuotaResetRequest{
		SelfService: status == "approved",
		DecidedAt:   decidedAt,
		DecidedBy:   decidedBy,
		ID:          id,
		KeyID:       ki.ID,
		KeyName:     ki.Name,
		Scope:       row.scope,
		ModelID:     row.modelID,
		Period:      row.period,
		WindowEnd:   row.windowEnd,
		UsageAt:     row.usage,
		Limit:       row.limit,
		Note:        cleanNote,
		Status:      status,
		CreatedAt:   nowUTC,
	}, nil
}

// ListResetRequests returns reset requests for active (non-deleted) keys, newest first, up to 200.
// An empty status returns all statuses; pending requests whose window_end <= now read as "expired".
func (m *Manager) ListResetRequests(status string, now time.Time) ([]QuotaResetRequest, error) {
	keysByID := m.cachedKeysByID()
	nowUTC := now.UTC()
	nowStr := timeutil.SQLiteTime(nowUTC)

	query := `SELECT id, api_key_id, scope, model_id, quota_period, window_end, usage_at, quota_limit,
	                 note, status, reason, created_at, decided_at, decided_by,
		        EXISTS (SELECT 1 FROM quota_resets qr WHERE qr.request_id = quota_reset_requests.id AND qr.self_service = 1)
	          FROM quota_reset_requests`
	var args []any

	normStatus := strings.ToLower(strings.TrimSpace(status))
	switch normStatus {
	case "", "all":
	case "pending":
		query += ` WHERE status = 'pending' AND window_end > ?`
		args = append(args, nowStr)
	case "expired":
		query += ` WHERE (status = 'expired' OR (status = 'pending' AND window_end <= ?))`
		args = append(args, nowStr)
	default:
		query += ` WHERE status = ?`
		args = append(args, normStatus)
	}
	query += ` ORDER BY created_at DESC, id DESC`

	rows, err := m.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("query reset requests: %w", err)
	}
	defer rows.Close()

	out := []QuotaResetRequest{}
	for rows.Next() {
		r, err := scanResetRequest(rows, nowUTC)
		if err != nil {
			return nil, err
		}
		ki, ok := keysByID[r.KeyID]
		if !ok {
			continue
		}
		if r.Status == "pending" && !quotaRowExists(ki, r.Scope, r.ModelID) {
			continue
		}
		r.KeyName = ki.Name
		out = append(out, r)
		if len(out) >= maxListResetRequests {
			break
		}
	}
	return out, rows.Err()
}

// ApproveResetRequest approves a pending non-expired request and records a linked quota reset.
func (m *Manager) ApproveResetRequest(id int64, by string, now time.Time) (*QuotaReset, error) {
	var keyID, scope, modelID, windowEndStr, status, note string
	err := m.db.QueryRow(
		`SELECT api_key_id, scope, model_id, window_end, status, note
		 FROM quota_reset_requests WHERE id = ?`,
		id,
	).Scan(&keyID, &scope, &modelID, &windowEndStr, &status, &note)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRequestClosed
	}
	if err != nil {
		return nil, fmt.Errorf("load reset request: %w", err)
	}

	windowEnd, err := parseResetTime(windowEndStr)
	if err != nil {
		return nil, err
	}
	if status != "pending" || !windowEnd.After(now.UTC()) {
		return nil, ErrRequestClosed
	}

	ki := m.cachedKeyByID(keyID)
	if ki == nil {
		return nil, ErrRequestClosed
	}
	row, err := m.resolveRowUsage(ki, scope, modelID, now)
	if errors.Is(err, ErrNoQuotaRow) {
		if expErr := m.expirePendingRequest(id); expErr != nil {
			return nil, expErr
		}
		return nil, ErrRequestClosed
	}
	if err != nil {
		return nil, err
	}
	if !row.windowEnd.UTC().Truncate(time.Second).Equal(windowEnd.UTC().Truncate(time.Second)) {
		if expErr := m.expirePendingRequest(id); expErr != nil {
			return nil, expErr
		}
		return nil, ErrRequestClosed
	}

	nowUTC := now.UTC().Truncate(time.Second)
	nowStr := timeutil.SQLiteTime(nowUTC)

	tx, err := m.db.Begin() // only tx inside: SQLite has a single open connection
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(
		`UPDATE quota_reset_requests
		 SET status = 'approved', decided_at = ?, decided_by = ?
		 WHERE id = ? AND status = 'pending' AND window_end > ?`,
		nowStr, by, id, nowStr,
	)
	if err != nil {
		return nil, fmt.Errorf("approve reset request: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("approve rows affected: %w", err)
	}
	if n == 0 {
		return nil, ErrRequestClosed
	}

	reset, err := m.resetQuotaTx(tx, ki, row.scope, row.modelID, row.usage, by, note, &id, false, now)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &reset, nil
}

// RejectResetRequest marks a pending non-expired request as rejected with an optional reason.
func (m *Manager) RejectResetRequest(id int64, by, reason string, now time.Time) error {
	cleanReason, err := normalizeNote(reason)
	if err != nil {
		return err
	}

	var keyID string
	err = m.db.QueryRow(`SELECT api_key_id FROM quota_reset_requests WHERE id = ?`, id).Scan(&keyID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRequestClosed
	}
	if err != nil {
		return fmt.Errorf("load reset request: %w", err)
	}
	if m.cachedKeyByID(keyID) == nil {
		return ErrRequestClosed
	}

	nowStr := timeutil.SQLiteTime(now.UTC().Truncate(time.Second))
	res, err := m.db.Exec(
		`UPDATE quota_reset_requests
		 SET status = 'rejected', reason = ?, decided_at = ?, decided_by = ?
		 WHERE id = ? AND status = 'pending' AND window_end > ?`,
		cleanReason, nowStr, by, id, nowStr,
	)
	if err != nil {
		return fmt.Errorf("reject reset request: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("reject rows affected: %w", err)
	}
	if n == 0 {
		return ErrRequestClosed
	}
	return nil
}

// LatestResetRequests returns the newest non-expired reset request in the current window per ResetScopeID.
func (m *Manager) LatestResetRequests(keyID string, now time.Time) (map[string]QuotaResetRequest, error) {
	out := map[string]QuotaResetRequest{}
	ki := m.cachedKeyByID(keyID)
	if ki == nil {
		return out, nil
	}

	nowUTC := now.UTC()
	nowStr := timeutil.SQLiteTime(nowUTC)
	rows, err := m.db.Query(
		`SELECT id, api_key_id, scope, model_id, quota_period, window_end, usage_at, quota_limit,
		        note, status, reason, created_at, decided_at, decided_by,
		        EXISTS (SELECT 1 FROM quota_resets qr WHERE qr.request_id = quota_reset_requests.id AND qr.self_service = 1)
		 FROM quota_reset_requests
		 WHERE api_key_id = ? AND status != 'expired' AND window_end > ?
		 ORDER BY created_at DESC, id DESC`,
		keyID, nowStr,
	)
	if err != nil {
		return nil, fmt.Errorf("query latest reset requests: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		r, err := scanResetRequest(rows, nowUTC)
		if err != nil {
			return nil, err
		}
		scopeID := traffic.ResetScopeID(r.Scope, r.ModelID)
		if _, seen := out[scopeID]; seen {
			continue
		}

		var period string
		switch r.Scope {
		case traffic.ResetScopeKey:
			if !hasKeyQuota(ki) {
				continue
			}
			period = ki.QuotaPeriod
		case traffic.ResetScopeModel:
			if !ki.EnforcesModelQuotas() {
				continue
			}
			mq := ki.ModelQuotaFor(r.ModelID)
			if mq == nil {
				continue
			}
			period = mq.QuotaPeriod
		default:
			continue
		}
		start, _ := traffic.CalcQuotaWindow(period, ki.ResetRule, now)
		if r.CreatedAt.Before(start) {
			continue
		}
		r.KeyName = ki.Name
		out[scopeID] = r
	}
	return out, rows.Err()
}

// PendingRequestCount returns the number of non-expired pending requests for active keys.
func (m *Manager) PendingRequestCount(now time.Time) (int, error) {
	keysByID := m.cachedKeysByID()
	nowStr := timeutil.SQLiteTime(now.UTC())
	rows, err := m.db.Query(
		`SELECT api_key_id, scope, model_id FROM quota_reset_requests WHERE status = 'pending' AND window_end > ?`,
		nowStr,
	)
	if err != nil {
		return 0, fmt.Errorf("count pending reset requests: %w", err)
	}
	defer rows.Close()

	count := 0
	for rows.Next() {
		var keyID, scope, modelID string
		if err := rows.Scan(&keyID, &scope, &modelID); err != nil {
			return 0, fmt.Errorf("scan pending request key: %w", err)
		}
		if ki := keysByID[keyID]; ki != nil && quotaRowExists(ki, scope, modelID) {
			count++
		}
	}
	return count, rows.Err()
}
