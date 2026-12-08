package keys

import (
	"time"

	"nineguard/internal/traffic"
)

// QuotaRetentionFloor returns the earliest start of any active resetting Quota Window (Key Quota
// or Model Quota, Effective Reset Schedule and Transitional Windows included). Traffic at or
// after floor is still counted by some quota and must survive a prune; the zero floor means no
// key has a resetting quota. lifetime lists keys with a "total" quota, whose usage a prune lowers.
func (m *Manager) QuotaRetentionFloor(now time.Time) (floor time.Time, lifetime []string, err error) {
	// Model Quotas first, closed before the next query: the database has one connection.
	quotaRows, err := loadModelQuotaRows(m.db, "")
	if err != nil {
		return floor, nil, err
	}
	rows, err := m.db.Query(`SELECT id, name, COALESCE(quota_limit, 0), COALESCE(quota_period, 'none'),
		COALESCE(quota_mode, 'key'), COALESCE(quota_reset_schedule, ''), COALESCE(quota_window_pins, '')
		FROM api_keys ORDER BY name`)
	if err != nil {
		return floor, nil, err
	}
	defer rows.Close()

	global := m.globalSchedule()
	for rows.Next() {
		var ki KeyInfo
		var ownSched, rawPins string
		if err := rows.Scan(&ki.ID, &ki.Name, &ki.QuotaLimit, &ki.QuotaPeriod, &ki.QuotaMode, &ownSched, &rawPins); err != nil {
			return floor, nil, err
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
		isLifetime := false
		for _, p := range periods {
			switch p {
			case "daily", "weekly", "monthly":
				start, _ := traffic.CalcQuotaWindow(p, ki.ResetRule, now)
				if floor.IsZero() || start.Before(floor) {
					floor = start
				}
			case "total":
				isLifetime = true
			}
		}
		if isLifetime {
			lifetime = append(lifetime, ki.Name)
		}
	}
	return floor, lifetime, rows.Err()
}
