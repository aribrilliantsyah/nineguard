package keys

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"nineguard/internal/timeutil"
	"nineguard/internal/traffic"
)

const (
	maxResetNoteRunes   = 500
	defaultResetsLimit  = 100
)

var (
	ErrNoQuotaRow  = errors.New("no such quota row")
	ErrNoteTooLong = errors.New("note exceeds 500 characters")
)

// QuotaReset is one append-only reset record for a Key Quota or Model Quota row (ADR 0017).
type QuotaReset struct {
	ID          int64     `json:"id"`
	KeyID       string    `json:"key_id"`
	Scope       string    `json:"scope"`
	ModelID     string    `json:"model_id"`
	Period      string    `json:"quota_period"`
	Limit       int64     `json:"quota_limit"`
	UsageBefore int64     `json:"usage_before"`
	ResetAt     time.Time `json:"reset_at"`
	ResetBy     string    `json:"reset_by"`
	RequestID   *int64    `json:"request_id,omitempty"`
	SelfService bool      `json:"self_service"`
	Note        string    `json:"note"`
}

func normalizeNote(s string) (string, error) {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxResetNoteRunes {
		return "", ErrNoteTooLong
	}
	return s, nil
}

func hasKeyQuota(ki *KeyInfo) bool {
	return ki != nil && !ki.EnforcesModelQuotas() && ki.QuotaLimit > 0 && ki.QuotaPeriod != "" && ki.QuotaPeriod != "none"
}

func (m *Manager) cachedKeyByID(keyID string) *KeyInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ki := range m.cache {
		if ki.ID == keyID {
			c := *ki
			c.ModelQuotas = append([]ModelQuota(nil), ki.ModelQuotas...)
			return &c
		}
	}
	return nil
}

// ResetQuota records one or more manual quota resets inside the running window.
// Scope may be "key", "model", or "all" (every active quota row of the key).
func (m *Manager) ResetQuota(keyID, scope, modelID, by, note string, now time.Time) ([]QuotaReset, error) {
	cleanNote, err := normalizeNote(note)
	if err != nil {
		return nil, err
	}

	ki := m.cachedKeyByID(keyID)
	if ki == nil {
		return nil, ErrNoQuotaRow
	}

	type resetTarget struct {
		scope       string
		modelID     string
		usageBefore int64
	}
	var targets []resetTarget

	switch strings.ToLower(strings.TrimSpace(scope)) {
	case traffic.ResetScopeKey:
		if !hasKeyQuota(ki) {
			return nil, ErrNoQuotaRow
		}
		usage, _, err := traffic.GetQuotaUsage(m.db, ki.ID, ki.QuotaPeriod, ki.ResetRule, now)
		if err != nil {
			return nil, err
		}
		targets = append(targets, resetTarget{scope: traffic.ResetScopeKey, usageBefore: usage})

	case traffic.ResetScopeModel:
		if !ki.EnforcesModelQuotas() {
			return nil, ErrNoQuotaRow
		}
		mq := ki.ModelQuotaFor(modelID)
		if mq == nil {
			return nil, ErrNoQuotaRow
		}
		start, _ := traffic.CalcQuotaWindow(mq.QuotaPeriod, ki.ResetRule, now)
		usageByModel, err := traffic.GetModelUsageSince(m.db, ki.ID, start)
		if err != nil {
			return nil, err
		}
		targets = append(targets, resetTarget{
			scope:       traffic.ResetScopeModel,
			modelID:     mq.ModelID,
			usageBefore: usageByModel[strings.ToLower(mq.ModelID)],
		})

	case "all":
		if !ki.EnforcesModelQuotas() {
			if !hasKeyQuota(ki) {
				return nil, ErrNoQuotaRow
			}
			usage, _, err := traffic.GetQuotaUsage(m.db, ki.ID, ki.QuotaPeriod, ki.ResetRule, now)
			if err != nil {
				return nil, err
			}
			targets = append(targets, resetTarget{scope: traffic.ResetScopeKey, usageBefore: usage})
		} else {
			usageByPeriod := map[string]map[string]int64{}
			for _, mq := range ki.ModelQuotas {
				if m.InactiveReason(ki, mq.ModelID) != "" {
					continue
				}
				usageMap, ok := usageByPeriod[mq.QuotaPeriod]
				if !ok {
					start, _ := traffic.CalcQuotaWindow(mq.QuotaPeriod, ki.ResetRule, now)
					usageMap, err = traffic.GetModelUsageSince(m.db, ki.ID, start)
					if err != nil {
						return nil, err
					}
					if usageMap == nil {
						usageMap = map[string]int64{}
					}
					usageByPeriod[mq.QuotaPeriod] = usageMap
				}
				targets = append(targets, resetTarget{
					scope:       traffic.ResetScopeModel,
					modelID:     mq.ModelID,
					usageBefore: usageMap[strings.ToLower(mq.ModelID)],
				})
			}
			if len(targets) == 0 {
				return nil, ErrNoQuotaRow
			}
		}

	default:
		return nil, ErrNoQuotaRow
	}

	type pendingReq struct {
		id        int64
		windowEnd time.Time
	}
	pendingByRow := map[string]pendingReq{}
	rows, err := m.db.Query(
		`SELECT id, scope, model_id, window_end FROM quota_reset_requests WHERE api_key_id = ? AND status = 'pending'`,
		ki.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("query pending reset requests: %w", err)
	}
	for rows.Next() {
		var id int64
		var s, mid, wEndStr string
		if err := rows.Scan(&id, &s, &mid, &wEndStr); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan pending reset request: %w", err)
		}
		wEnd, err := parseResetTime(wEndStr)
		if err != nil {
			rows.Close()
			return nil, err
		}
		pendingByRow[traffic.ResetScopeID(s, mid)] = pendingReq{id: id, windowEnd: wEnd}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	nowUTC := now.UTC().Truncate(time.Second)
	nowStr := timeutil.SQLiteTime(nowUTC)

	tx, err := m.db.Begin() // only tx inside: SQLite has a single open connection
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	out := make([]QuotaReset, 0, len(targets))
	for _, tgt := range targets {
		var reqID *int64
		if pending, ok := pendingByRow[traffic.ResetScopeID(tgt.scope, tgt.modelID)]; ok {
			if pending.windowEnd.After(now.UTC()) {
				res, err := tx.Exec(
					`UPDATE quota_reset_requests
					 SET status = 'approved', decided_at = ?, decided_by = ?
					 WHERE id = ? AND status = 'pending'`,
					nowStr, by, pending.id,
				)
				if err != nil {
					return nil, fmt.Errorf("approve pending reset request: %w", err)
				}
				if n, err := res.RowsAffected(); err == nil && n > 0 {
					id := pending.id
					reqID = &id
				}
			} else {
				if _, err := tx.Exec(
					`UPDATE quota_reset_requests
					 SET status = 'expired'
					 WHERE id = ? AND status = 'pending'`,
					pending.id,
				); err != nil {
					return nil, fmt.Errorf("expire stale reset request: %w", err)
				}
			}
		}
		r, err := m.resetQuotaTx(tx, ki, tgt.scope, tgt.modelID, tgt.usageBefore, by, cleanNote, reqID, false, now)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// resetQuotaTx writes one quota_resets row via tx without reading usage or opening other queries.
func (m *Manager) resetQuotaTx(tx *sql.Tx, ki *KeyInfo, scope, modelID string, usageBefore int64, by, note string, requestID *int64, selfService bool, now time.Time) (QuotaReset, error) {
	cleanNote, err := normalizeNote(note)
	if err != nil {
		return QuotaReset{}, err
	}

	var period string
	var limit int64
	var normModelID string

	switch scope {
	case traffic.ResetScopeKey:
		if !hasKeyQuota(ki) {
			return QuotaReset{}, ErrNoQuotaRow
		}
		period = ki.QuotaPeriod
		limit = ki.QuotaLimit
	case traffic.ResetScopeModel:
		if !ki.EnforcesModelQuotas() {
			return QuotaReset{}, ErrNoQuotaRow
		}
		mq := ki.ModelQuotaFor(modelID)
		if mq == nil {
			return QuotaReset{}, ErrNoQuotaRow
		}
		period = mq.QuotaPeriod
		limit = mq.QuotaLimit
		normModelID = strings.ToLower(mq.ModelID)
	default:
		return QuotaReset{}, ErrNoQuotaRow
	}

	resetAt := now.UTC().Truncate(time.Second)
	var reqID sql.NullInt64
	if requestID != nil {
		reqID = sql.NullInt64{Int64: *requestID, Valid: true}
	}

	res, err := tx.Exec(
		`INSERT INTO quota_resets (api_key_id, scope, model_id, quota_period, quota_limit, usage_before, reset_at, reset_by, request_id, note, self_service)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ki.ID, scope, normModelID, period, limit, usageBefore, timeutil.SQLiteTime(resetAt), by, reqID, cleanNote, selfService,
	)
	if err != nil {
		return QuotaReset{}, fmt.Errorf("insert quota reset: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return QuotaReset{}, fmt.Errorf("last insert id: %w", err)
	}

	return QuotaReset{
		ID:          id,
		KeyID:       ki.ID,
		Scope:       scope,
		ModelID:     normModelID,
		Period:      period,
		Limit:       limit,
		UsageBefore: usageBefore,
		ResetAt:     resetAt,
		ResetBy:     by,
		RequestID:   requestID,
		SelfService: selfService,
		Note:        cleanNote,
	}, nil
}

// ListQuotaResets returns quota reset history for keyID, newest first.
func (m *Manager) ListQuotaResets(keyID string, limit int) ([]QuotaReset, error) {
	if limit <= 0 || limit > defaultResetsLimit {
		limit = defaultResetsLimit
	}
	rows, err := m.db.Query(
		`SELECT id, api_key_id, scope, model_id, quota_period, quota_limit, usage_before, reset_at, reset_by, request_id, note, self_service
		 FROM quota_resets
		 WHERE api_key_id = ?
		 ORDER BY reset_at DESC, id DESC
		 LIMIT ?`,
		keyID, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query quota resets: %w", err)
	}
	defer rows.Close()

	out := []QuotaReset{}
	for rows.Next() {
		var r QuotaReset
		var resetAtStr string
		var reqID sql.NullInt64
		if err := rows.Scan(&r.ID, &r.KeyID, &r.Scope, &r.ModelID, &r.Period, &r.Limit, &r.UsageBefore, &resetAtStr, &r.ResetBy, &reqID, &r.Note, &r.SelfService); err != nil {
			return nil, fmt.Errorf("scan quota reset: %w", err)
		}
		norm := timeutil.NormalizeSQLiteTime(resetAtStr)
		if norm == "" {
			return nil, fmt.Errorf("invalid reset_at %q", resetAtStr)
		}
		t, err := time.Parse(time.RFC3339, norm)
		if err != nil {
			return nil, fmt.Errorf("parse reset_at %q: %w", resetAtStr, err)
		}
		r.ResetAt = t.UTC()
		if reqID.Valid {
			v := reqID.Int64
			r.RequestID = &v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
