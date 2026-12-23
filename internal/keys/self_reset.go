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
