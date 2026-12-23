package traffic

import (
	"fmt"
	"strings"
	"time"

	"nineguard/internal/db"
	"nineguard/internal/timeutil"
)

const (
	ResetScopeKey   = "key"
	ResetScopeModel = "model"
)

// ResetScopeID builds the map key used by ResetTimes: "key" or "model:"+lower(modelID).
func ResetScopeID(scope, modelID string) string {
	if scope == ResetScopeKey {
		return ResetScopeKey
	}
	return scope + ":" + strings.ToLower(modelID)
}

// ResetTimes returns all quota reset instants for keyID grouped by ResetScopeID, ascending in UTC.
func ResetTimes(d *db.DB, keyID string) (map[string][]time.Time, error) {
	return resetTimes(d, keyID, false)
}

// SelfResetTimes is ResetTimes for Self-Service Resets only (ADR 0018).
func SelfResetTimes(d *db.DB, keyID string) (map[string][]time.Time, error) {
	return resetTimes(d, keyID, true)
}

func resetTimes(d *db.DB, keyID string, selfOnly bool) (map[string][]time.Time, error) {
	out := map[string][]time.Time{}
	if d == nil {
		return out, nil
	}
	rows, err := d.Query(
		`SELECT scope, model_id, reset_at FROM quota_resets WHERE api_key_id = ? AND (self_service = 1 OR NOT ?) ORDER BY reset_at ASC, id ASC`,
		keyID, selfOnly,
	)
	if err != nil {
		return nil, fmt.Errorf("query quota resets: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var scope, modelID, resetAtStr string
		if err := rows.Scan(&scope, &modelID, &resetAtStr); err != nil {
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
		k := ResetScopeID(scope, modelID)
		out[k] = append(out[k], t.UTC())
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate quota resets: %w", err)
	}
	return out, nil
}

// ResetTimes returns all quota reset instants for keyID grouped by ResetScopeID, ascending in UTC.
func (m *Manager) ResetTimes(keyID string) (map[string][]time.Time, error) {
	if m == nil || m.db == nil {
		return map[string][]time.Time{}, nil
	}
	return ResetTimes(m.db, keyID)
}

// CountResets returns how many reset instants fall inside [windowStart, ...) and the total count.
func CountResets(times []time.Time, windowStart time.Time) (inWindow, total int) {
	total = len(times)
	for _, t := range times {
		if !t.Before(windowStart) {
			inWindow++
		}
	}
	return inWindow, total
}
