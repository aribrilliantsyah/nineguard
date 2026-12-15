package traffic

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type PayloadEntry struct {
	TrafficID    int64     `json:"traffic_id"`
	RequestBody  string    `json:"request_body"`
	ResponseBody string    `json:"response_body"`
	CreatedAt    time.Time `json:"created_at"`
}

const maxPayloadBytes = 512 * 1024 // 512KB cap per body

func clampBytes(b []byte) []byte {
	if len(b) <= maxPayloadBytes {
		return b
	}

	trimmed := bytes.TrimLeft(b, " \t\r\n")
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return b[:maxPayloadBytes]
	}

	// Try parsing as JSON object
	var obj map[string]interface{}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&obj); err == nil {
		if msgs, ok := obj["messages"].([]interface{}); ok && len(msgs) > 2 {
			marker := map[string]interface{}{
				"role":    "system",
				"content": fmt.Sprintf("[... %d messages truncated by NineGuard (original payload %d bytes > 512KB cap) ...]", len(msgs)-2, len(b)),
			}
			obj["messages"] = []interface{}{msgs[0], marker, msgs[len(msgs)-1]}
			obj["_truncated"] = true
			obj["_original_bytes"] = len(b)
			if data, err := json.Marshal(obj); err == nil && len(data) <= maxPayloadBytes {
				return data
			}
		}
	}

	// Wrapper JSON fallback guaranteed to be <= maxPayloadBytes
	previewLen := maxPayloadBytes - 256
	if previewLen > len(b) {
		previewLen = len(b)
	}
	for previewLen >= 0 {
		preview := strings.ToValidUTF8(string(b[:previewLen]), "")
		wrapper := map[string]interface{}{
			"_truncated":      true,
			"_original_bytes": len(b),
			"_preview":        preview,
		}
		data, err := json.Marshal(wrapper)
		if err == nil && len(data) <= maxPayloadBytes {
			return data
		}
		previewLen -= 1024
	}

	fallback, _ := json.Marshal(map[string]interface{}{
		"_truncated":      true,
		"_original_bytes": len(b),
	})
	return fallback
}

func (m *Manager) SavePayload(trafficID int64, reqBody, respBody []byte) error {
	if m == nil || m.db == nil || trafficID <= 0 {
		return nil
	}
	reqClamped := clampBytes(reqBody)
	respClamped := clampBytes(respBody)

	_, err := m.db.Exec(`
		INSERT INTO traffic_payloads (traffic_id, request_body, response_body, created_at)
		VALUES (?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(traffic_id) DO UPDATE SET
			request_body = excluded.request_body,
			response_body = excluded.response_body
	`, trafficID, reqClamped, respClamped)
	return err
}

func (m *Manager) GetPayload(trafficID int64) (*PayloadEntry, error) {
	if m == nil || m.db == nil {
		return nil, sql.ErrNoRows
	}
	var p PayloadEntry
	var reqBytes, respBytes []byte
	err := m.db.QueryRow(`
		SELECT traffic_id, request_body, response_body, created_at
		FROM traffic_payloads
		WHERE traffic_id = ?
	`, trafficID).Scan(&p.TrafficID, &reqBytes, &respBytes, &p.CreatedAt)
	if err != nil {
		return nil, err
	}
	p.RequestBody = string(reqBytes)
	p.ResponseBody = string(respBytes)
	return &p, nil
}

// PurgeOldPayloads deletes payloads older than maxAge in batches, so a large purge never
// needs WAL room for the whole delete.
func (m *Manager) PurgeOldPayloads(maxAge time.Duration) (int64, error) {
	if m == nil || m.db == nil {
		return 0, nil
	}
	cutoff := time.Now().UTC().Add(-maxAge).Format("2006-01-02 15:04:05")
	var total int64
	for {
		res, err := m.db.Exec("DELETE FROM traffic_payloads WHERE traffic_id IN (SELECT traffic_id FROM traffic_payloads WHERE created_at < datetime(?) LIMIT 2000)", cutoff)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
		_, _ = m.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
		if n < 2000 {
			return total, nil
		}
	}
}

// Payload Retention bounds, in hours: payloads exist for inspection and replay, not history.
const (
	MinPayloadRetentionHours     = 1
	MaxPayloadRetentionHours     = 168
	DefaultPayloadRetentionHours = 24
)

// GetPayloadRetentionHours returns how long recorded payloads are kept.
func (m *Manager) GetPayloadRetentionHours() int {
	if m == nil || m.db == nil {
		return DefaultPayloadRetentionHours
	}
	var v string
	_ = m.db.QueryRow("SELECT value FROM settings WHERE key = 'payload_retention_hours'").Scan(&v)
	if n, err := strconv.Atoi(v); err == nil && n >= MinPayloadRetentionHours && n <= MaxPayloadRetentionHours {
		return n
	}
	return DefaultPayloadRetentionHours
}

// SetPayloadRetentionHours stores the payload retention, 1 to 168 hours.
func (m *Manager) SetPayloadRetentionHours(h int) error {
	if h < MinPayloadRetentionHours || h > MaxPayloadRetentionHours {
		return fmt.Errorf("payload_retention_hours must be between %d and %d", MinPayloadRetentionHours, MaxPayloadRetentionHours)
	}
	_, err := m.db.Exec(`INSERT INTO settings (key, value, updated_at) VALUES ('payload_retention_hours', ?, CURRENT_TIMESTAMP)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = CURRENT_TIMESTAMP`, strconv.Itoa(h))
	return err
}

func (m *Manager) GetRecordPayloadsSetting() string {
	if m == nil || m.db == nil {
		return "disabled"
	}
	var val string
	err := m.db.QueryRow("SELECT value FROM settings WHERE key = 'record_payloads' LIMIT 1").Scan(&val)
	if err == nil && val != "" {
		return val
	}
	return "disabled"
}

func (m *Manager) SetRecordPayloadsSetting(val string) error {
	if m == nil || m.db == nil {
		return nil
	}
	_, err := m.db.Exec(`
		INSERT INTO settings (key, value, updated_at)
		VALUES ('record_payloads', ?, CURRENT_TIMESTAMP)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = CURRENT_TIMESTAMP
	`, val)
	return err
}
