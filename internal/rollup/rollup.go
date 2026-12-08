// Package rollup summarizes traffic before it is deleted (ADR 0016). A traffic row is either
// raw (traffic_logs) or summarized (traffic_rollup), never both, so history readers add the two.
package rollup

import (
	"fmt"
	"time"

	"nineguard/internal/db"
	"nineguard/internal/timeutil"
)

// Batch bounds one summarize-and-delete transaction so the WAL stays small on a full disk.
const Batch = 20000

const defaultZone = "Asia/Jakarta"

// Location is the timezone that defines summary days (setting rollup_timezone).
func Location(d *db.DB) *time.Location {
	var name string
	_ = d.QueryRow("SELECT value FROM settings WHERE key = 'rollup_timezone'").Scan(&name)
	if name == "" {
		name = defaultZone
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.UTC
}

// DeleteResult reports a summarizing delete.
type DeleteResult struct {
	TrafficDeleted  int64
	PayloadsDeleted int64
	SummarizedDays  int64 // distinct days that received summary rows
}

// DeleteTraffic summarizes and then deletes every traffic row with timestamp < before, with the
// payloads of those rows. Each batch commits summary and delete together, so a crash never
// loses or double counts a request; batches committed before an error stay done.
func DeleteTraffic(d *db.DB, before time.Time) (DeleteResult, error) {
	var res DeleteResult
	loc := Location(d)
	cutoff := timeutil.SQLiteTime(before)
	days := map[string]bool{}
	for {
		n, err := deleteBatch(d, loc, cutoff, days, &res)
		if err != nil {
			return res, err
		}
		_, _ = d.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
		if n < Batch {
			break
		}
	}
	res.SummarizedDays = int64(len(days))
	return res, nil
}

func deleteBatch(d *db.DB, loc *time.Location, cutoff string, days map[string]bool, res *DeleteResult) (int64, error) {
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	stmts := []string{
		"CREATE TEMP TABLE IF NOT EXISTS rollup_batch (id INTEGER PRIMARY KEY)",
		"CREATE TEMP TABLE IF NOT EXISTS rollup_days (day TEXT PRIMARY KEY, start TEXT NOT NULL, stop TEXT NOT NULL)",
		"DELETE FROM rollup_batch",
		"DELETE FROM rollup_days",
	}
	for _, s := range stmts {
		if _, err := tx.Exec(s); err != nil {
			return 0, err
		}
	}
	r, err := tx.Exec("INSERT INTO rollup_batch (id) SELECT id FROM traffic_logs WHERE timestamp < datetime(?) ORDER BY id LIMIT ?", cutoff, Batch)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return 0, tx.Commit()
	}

	// Day boundaries are computed in Go (DST-safe) for the batch's span and joined in SQL.
	var minTS, maxTS string
	if err := tx.QueryRow("SELECT MIN(t.timestamp), MAX(t.timestamp) FROM traffic_logs t JOIN rollup_batch b ON b.id = t.id").Scan(&minTS, &maxTS); err != nil {
		return 0, err
	}
	lo, err1 := parseTS(minTS)
	hi, err2 := parseTS(maxTS)
	if err1 != nil || err2 != nil {
		return 0, fmt.Errorf("unreadable traffic timestamps %q..%q", minTS, maxTS)
	}
	l := lo.In(loc)
	for day := time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, loc); !day.After(hi); day = day.AddDate(0, 0, 1) {
		next := day.AddDate(0, 0, 1)
		if _, err := tx.Exec("INSERT INTO rollup_days (day, start, stop) VALUES (?, ?, ?)",
			day.Format("2006-01-02"), timeutil.SQLiteTime(day), timeutil.SQLiteTime(next)); err != nil {
			return 0, err
		}
	}

	if _, err := tx.Exec(upsertSQL); err != nil {
		return 0, fmt.Errorf("summarize: %w", err)
	}
	rows, err := tx.Query(`SELECT DISTINCT dd.day FROM traffic_logs t JOIN rollup_batch b ON b.id = t.id
		JOIN rollup_days dd ON t.timestamp >= dd.start AND t.timestamp < dd.stop`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var day string
		if err := rows.Scan(&day); err != nil {
			rows.Close()
			return 0, err
		}
		days[day] = true
	}
	rows.Close()

	p, err := tx.Exec("DELETE FROM traffic_payloads WHERE traffic_id IN (SELECT id FROM rollup_batch)")
	if err != nil {
		return 0, err
	}
	pn, _ := p.RowsAffected()
	if _, err := tx.Exec("DELETE FROM traffic_logs WHERE id IN (SELECT id FROM rollup_batch)"); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	res.TrafficDeleted += n
	res.PayloadsDeleted += pn
	return n, nil
}

func parseTS(s string) (time.Time, error) {
	v := timeutil.NormalizeSQLiteTime(s)
	if v == "" {
		return time.Time{}, fmt.Errorf("bad timestamp")
	}
	return time.Parse(time.RFC3339, v)
}

// addNullable keeps a summed cost NULL only while both parts are NULL (ADR 0012).
const addNullable = "CASE WHEN traffic_rollup.%[1]s IS NULL AND excluded.%[1]s IS NULL THEN NULL ELSE COALESCE(traffic_rollup.%[1]s, 0) + COALESCE(excluded.%[1]s, 0) END"

// Key columns are part of the primary key, where NULL would never conflict; a NULL in raw
// traffic is stored as char(0), which no real id or name contains, and readers map it back.
const NullKey = "\x00"

var upsertSQL = `
INSERT INTO traffic_rollup (
	day, day_start, api_key_id, api_key_name, api_key, model, model_id, provider_id,
	requests, ok_requests, error_requests, blocked_requests,
	prompt_tokens, completion_tokens, total_tokens,
	ok_prompt_tokens, ok_completion_tokens, ok_total_tokens,
	cache_read_tokens, cache_write_tokens, ok_cache_read_tokens, ok_cache_write_tokens, ok_reasoning_tokens,
	estimated_requests, tokens_saved, duration_ms_sum, cost_usd, ok_cost_usd, unpriced_requests,
	thinking_requested, thinking_delivered, thinking_lost, fallbacks, first_at, last_active_at)
SELECT
	dd.day, dd.start,
	COALESCE(t.api_key_id, char(0)), COALESCE(t.api_key_name, char(0)), MAX(COALESCE(t.api_key, '')),
	COALESCE(t.model, char(0)), COALESCE(t.model_id, char(0)), COALESCE(t.provider_id, char(0)),
	COUNT(*),
	SUM(CASE WHEN t.status_code < 400 THEN 1 ELSE 0 END),
	SUM(CASE WHEN t.status_code >= 400 AND t.status_code != 403 THEN 1 ELSE 0 END),
	SUM(CASE WHEN t.status_code = 403 THEN 1 ELSE 0 END),
	SUM(COALESCE(t.prompt_tokens, 0)), SUM(COALESCE(t.completion_tokens, 0)), SUM(COALESCE(t.total_tokens, 0)),
	SUM(CASE WHEN t.status_code < 400 THEN COALESCE(t.prompt_tokens, 0) ELSE 0 END),
	SUM(CASE WHEN t.status_code < 400 THEN COALESCE(t.completion_tokens, 0) ELSE 0 END),
	SUM(CASE WHEN t.status_code < 400 THEN COALESCE(t.total_tokens, 0) ELSE 0 END),
	SUM(COALESCE(t.cache_read_tokens, 0)), SUM(COALESCE(t.cache_write_tokens, 0)),
	SUM(CASE WHEN t.status_code < 400 THEN COALESCE(t.cache_read_tokens, 0) ELSE 0 END),
	SUM(CASE WHEN t.status_code < 400 THEN COALESCE(t.cache_write_tokens, 0) ELSE 0 END),
	SUM(CASE WHEN t.status_code < 400 THEN COALESCE(t.reasoning_tokens, 0) ELSE 0 END),
	SUM(CASE WHEN t.status_code < 400 AND t.usage_estimated = 1 THEN 1 ELSE 0 END),
	SUM(COALESCE(t.tokens_saved, 0)),
	SUM(COALESCE(t.duration_ms, 0)),
	SUM(t.cost_usd),
	SUM(CASE WHEN t.status_code < 400 THEN t.cost_usd END),
	SUM(CASE WHEN t.cost_usd IS NULL AND t.status_code < 400 THEN 1 ELSE 0 END),
	SUM(CASE WHEN t.thinking_requested = 1 THEN 1 ELSE 0 END),
	SUM(CASE WHEN t.thinking_delivered = 1 THEN 1 ELSE 0 END),
	SUM(CASE WHEN t.thinking_requested = 1 AND t.thinking_delivered = 0 THEN 1 ELSE 0 END),
	SUM(CASE WHEN t.model_fallback = 1 THEN 1 ELSE 0 END),
	MIN(t.timestamp), MAX(t.timestamp)
FROM traffic_logs t
JOIN rollup_batch b ON b.id = t.id
JOIN rollup_days dd ON t.timestamp >= dd.start AND t.timestamp < dd.stop
GROUP BY dd.day, COALESCE(t.api_key_id, char(0)), COALESCE(t.api_key_name, char(0)), COALESCE(t.model, char(0)), COALESCE(t.model_id, char(0)), COALESCE(t.provider_id, char(0))
ON CONFLICT (day, api_key_id, api_key_name, model, model_id, provider_id) DO UPDATE SET
	api_key = CASE WHEN excluded.api_key != '' THEN excluded.api_key ELSE traffic_rollup.api_key END,
	requests = traffic_rollup.requests + excluded.requests,
	ok_requests = traffic_rollup.ok_requests + excluded.ok_requests,
	error_requests = traffic_rollup.error_requests + excluded.error_requests,
	blocked_requests = traffic_rollup.blocked_requests + excluded.blocked_requests,
	prompt_tokens = traffic_rollup.prompt_tokens + excluded.prompt_tokens,
	completion_tokens = traffic_rollup.completion_tokens + excluded.completion_tokens,
	total_tokens = traffic_rollup.total_tokens + excluded.total_tokens,
	ok_prompt_tokens = traffic_rollup.ok_prompt_tokens + excluded.ok_prompt_tokens,
	ok_completion_tokens = traffic_rollup.ok_completion_tokens + excluded.ok_completion_tokens,
	ok_total_tokens = traffic_rollup.ok_total_tokens + excluded.ok_total_tokens,
	cache_read_tokens = traffic_rollup.cache_read_tokens + excluded.cache_read_tokens,
	cache_write_tokens = traffic_rollup.cache_write_tokens + excluded.cache_write_tokens,
	ok_cache_read_tokens = traffic_rollup.ok_cache_read_tokens + excluded.ok_cache_read_tokens,
	ok_cache_write_tokens = traffic_rollup.ok_cache_write_tokens + excluded.ok_cache_write_tokens,
	ok_reasoning_tokens = traffic_rollup.ok_reasoning_tokens + excluded.ok_reasoning_tokens,
	estimated_requests = traffic_rollup.estimated_requests + excluded.estimated_requests,
	tokens_saved = traffic_rollup.tokens_saved + excluded.tokens_saved,
	duration_ms_sum = traffic_rollup.duration_ms_sum + excluded.duration_ms_sum,
	cost_usd = ` + fmt.Sprintf(addNullable, "cost_usd") + `,
	ok_cost_usd = ` + fmt.Sprintf(addNullable, "ok_cost_usd") + `,
	unpriced_requests = traffic_rollup.unpriced_requests + excluded.unpriced_requests,
	thinking_requested = traffic_rollup.thinking_requested + excluded.thinking_requested,
	thinking_delivered = traffic_rollup.thinking_delivered + excluded.thinking_delivered,
	thinking_lost = traffic_rollup.thinking_lost + excluded.thinking_lost,
	fallbacks = traffic_rollup.fallbacks + excluded.fallbacks,
	first_at = MIN(traffic_rollup.first_at, excluded.first_at),
	last_active_at = MAX(traffic_rollup.last_active_at, excluded.last_active_at)`
