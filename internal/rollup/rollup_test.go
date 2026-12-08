package rollup_test

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"nineguard/internal/db"
	"nineguard/internal/rollup"
)

func openDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.InitDB(filepath.Join(t.TempDir(), "ng.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func mustExec(t *testing.T, d *db.DB, q string, args ...any) {
	t.Helper()
	if _, err := d.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

type summary struct {
	day, dayStart               string
	requests, ok, errs, blocked int64
	total, okTotal, unpriced    int64
	cost                        sql.NullFloat64
}

func readSummary(t *testing.T, d *db.DB) []summary {
	t.Helper()
	rows, err := d.Query(`SELECT day, day_start, requests, ok_requests, error_requests, blocked_requests,
		total_tokens, ok_total_tokens, unpriced_requests, cost_usd FROM traffic_rollup ORDER BY day`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []summary
	for rows.Next() {
		var s summary
		if err := rows.Scan(&s.day, &s.dayStart, &s.requests, &s.ok, &s.errs, &s.blocked, &s.total, &s.okTotal, &s.unpriced, &s.cost); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func count(t *testing.T, d *db.DB, q string) int64 {
	t.Helper()
	var n int64
	if err := d.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDeleteTrafficSummarizes(t *testing.T) {
	d := openDB(t)
	mustExec(t, d, `INSERT INTO traffic_logs (id, timestamp, api_key_id, model, model_id, status_code, total_tokens, cost_usd) VALUES
		(1, '2026-11-10 03:00:00', 'k1', 'a', 'p/a', 200, 100, 0.1),
		(2, '2026-11-10 04:00:00', 'k1', 'a', 'p/a', 200, 50, NULL),
		(3, '2026-11-10 05:00:00', 'k1', 'a', 'p/a', 500, 7, NULL),
		(4, '2026-11-10 06:00:00', 'k1', 'a', 'p/a', 403, 0, NULL),
		(5, '2026-12-01 06:00:00', 'k1', 'a', 'p/a', 200, 9, NULL);
		INSERT INTO traffic_payloads (traffic_id, request_body) VALUES (1, 'x'), (5, 'y');`)
	res, err := rollup.DeleteTraffic(d, time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if res.TrafficDeleted != 4 || res.PayloadsDeleted != 1 || res.SummarizedDays != 1 {
		t.Fatalf("result %+v", res)
	}
	got := readSummary(t, d)
	if len(got) != 1 {
		t.Fatalf("summary rows %+v", got)
	}
	s := got[0]
	if s.requests != 4 || s.ok != 2 || s.errs != 1 || s.blocked != 1 || s.total != 157 || s.okTotal != 150 || s.unpriced != 1 || !s.cost.Valid || s.cost.Float64 != 0.1 {
		t.Errorf("summary %+v", s)
	}
	if n := count(t, d, "SELECT COUNT(*) FROM traffic_logs"); n != 1 {
		t.Errorf("raw left %d", n)
	}
	if n := count(t, d, "SELECT COUNT(*) FROM traffic_payloads WHERE traffic_id = 5"); n != 1 {
		t.Errorf("kept payload missing")
	}
}

func TestDeleteTrafficMergesSameDay(t *testing.T) {
	d := openDB(t)
	cut := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	mustExec(t, d, `INSERT INTO traffic_logs (timestamp, api_key_id, model, status_code, total_tokens, cost_usd) VALUES ('2026-11-10 03:00:00', 'k1', 'a', 200, 10, NULL)`)
	if _, err := rollup.DeleteTraffic(d, cut); err != nil {
		t.Fatal(err)
	}
	if s := readSummary(t, d); s[0].cost.Valid {
		t.Fatalf("NULL + nothing must stay NULL: %+v", s)
	}
	mustExec(t, d, `INSERT INTO traffic_logs (timestamp, api_key_id, model, status_code, total_tokens, cost_usd) VALUES ('2026-11-10 09:00:00', 'k1', 'a', 200, 5, NULL)`)
	if _, err := rollup.DeleteTraffic(d, cut); err != nil {
		t.Fatal(err)
	}
	if s := readSummary(t, d); len(s) != 1 || s[0].requests != 2 || s[0].total != 15 || s[0].cost.Valid {
		t.Fatalf("NULL + NULL: %+v", s)
	}
	mustExec(t, d, `INSERT INTO traffic_logs (timestamp, api_key_id, model, status_code, total_tokens, cost_usd) VALUES ('2026-11-10 10:00:00', 'k1', 'a', 200, 1, 0.2)`)
	if _, err := rollup.DeleteTraffic(d, cut); err != nil {
		t.Fatal(err)
	}
	if s := readSummary(t, d); s[0].requests != 3 || !s[0].cost.Valid || s[0].cost.Float64 != 0.2 {
		t.Fatalf("NULL + 0.2: %+v", s)
	}
}

func TestDayBucketUsesRollupTimezone(t *testing.T) {
	d := openDB(t)
	mustExec(t, d, `INSERT INTO traffic_logs (timestamp, api_key_id, model, status_code) VALUES ('2026-11-30 18:00:00', 'k1', 'a', 200)`)
	if _, err := rollup.DeleteTraffic(d, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	s := readSummary(t, d)
	if len(s) != 1 || s[0].day != "2026-12-01" || s[0].dayStart != "2026-11-30 17:00:00" {
		t.Fatalf("got %+v", s)
	}
}

func TestDeleteTrafficManyBatches(t *testing.T) {
	d := openDB(t)
	mustExec(t, d, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 45001)
		INSERT INTO traffic_logs (timestamp, api_key_id, model, status_code, total_tokens)
		SELECT datetime('2026-10-01', '+' || (i % 40) || ' days'), 'k' || (i % 3), 'm' || (i % 5), 200, i % 100 FROM n`)
	want := count(t, d, "SELECT SUM(total_tokens) FROM traffic_logs")
	res, err := rollup.DeleteTraffic(d, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || res.TrafficDeleted != 45001 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := count(t, d, "SELECT SUM(total_tokens) FROM traffic_rollup"); got != want {
		t.Errorf("tokens %d, want %d", got, want)
	}
	if got := count(t, d, "SELECT SUM(requests) FROM traffic_rollup"); got != 45001 {
		t.Errorf("requests %d", got)
	}
}

func TestRollupMigrationKeepsExistingPayloadSetting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ng.db")
	d, err := db.InitDB(path)
	if err != nil {
		t.Fatal(err)
	}
	var v string
	_ = d.QueryRow("SELECT value FROM settings WHERE key='record_payloads'").Scan(&v)
	if v != "errors_only" {
		t.Errorf("fresh default %q", v)
	}
	mustExec(t, d, "UPDATE settings SET value='all' WHERE key='record_payloads'")
	d.Close()
	d, err = db.InitDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	_ = d.QueryRow("SELECT value FROM settings WHERE key='record_payloads'").Scan(&v)
	if v != "all" {
		t.Errorf("existing value overwritten: %q", v)
	}
	if n := count(t, d, "SELECT COUNT(*) FROM settings WHERE key IN ('rollup_timezone','payload_retention_hours')"); n != 2 {
		t.Errorf("settings missing")
	}
}
