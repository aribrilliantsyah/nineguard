package keys

import (
	"time"

	"nineguard/internal/traffic"
)

// QuotaRetentionFloor returns the earliest start of any active resetting Quota Window (Key Quota
// or Model Quota, Effective Reset Schedule and Transitional Windows included). A prune keeps raw
// traffic at or after floor, so active windows keep per-request detail; the zero floor means no
// key has a resetting quota. Lifetime quotas need no floor: they read summarized traffic too.
func (m *Manager) QuotaRetentionFloor(now time.Time) (floor time.Time, err error) {
	// Model Quotas first, closed before the next query: the database has one connection.
	quotaRows, err := loadModelQuotaRows(m.db, "")
	if err != nil {
		return floor, err
	}
	rows, err := m.db.Query(`SELECT id, COALESCE(quota_limit, 0), COALESCE(quota_period, 'none'),
		COALESCE(quota_mode, 'key'), COALESCE(quota_reset_schedule, ''), COALESCE(quota_window_pins, '')
		FROM api_keys`)
	if err != nil {
		return floor, err
	}
	defer rows.Close()

	global := m.globalSchedule()
	for rows.Next() {
		var ki KeyInfo
		var ownSched, rawPins string
		if err := rows.Scan(&ki.ID, &ki.QuotaLimit, &ki.QuotaPeriod, &ki.QuotaMode, &ownSched, &rawPins); err != nil {
			return floor, err
		}
		applyResetSchedule(&ki, ownSched, rawPins, global)
		periods := []string{}
		if ki.QuotaMode == QuotaModeModel {
			for _, mq := range quotaRows[ki.ID] {
				periods = append(periods, mq.QuotaPeriod)
			}
		} else if ki.QuotaLimit > 0 {
			periods = append(periods, ki.QuotaPeriod)
		}
		for _, p := range periods {
			if p == "daily" || p == "weekly" || p == "monthly" {
				start, _ := traffic.CalcQuotaWindow(p, ki.ResetRule, now)
				if floor.IsZero() || start.Before(floor) {
					floor = start
				}
			}
		}
	}
	return floor, rows.Err()
}
