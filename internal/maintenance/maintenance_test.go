package maintenance_test

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"nineguard/internal/db"
	"nineguard/internal/maintenance"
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

func count(t *testing.T, q interface{ QueryRow(string, ...any) *sql.Row }, query string) int {
	t.Helper()
	var n int
	if err := q.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPruneTrafficRemovesOldRowsAndTheirPayloads(t *testing.T) {
	d := openDB(t)
	_, err := d.Exec(`
		INSERT INTO traffic_logs (id, model, status_code, timestamp) VALUES (1, 'a', 200, '2026-01-10 00:00:00'), (2, 'a', 200, '2026-03-10 00:00:00');
		INSERT INTO traffic_payloads (traffic_id, request_body) VALUES (1, 'old'), (2, 'new'), (99, 'orphan');`)
	if err != nil {
		t.Fatal(err)
	}
	r, err := maintenance.NewManager(d).PruneTraffic(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if r.TrafficDeleted != 1 || r.PayloadsDeleted != 2 {
		t.Fatalf("result %+v", r)
	}
	if n := count(t, d, "SELECT COUNT(*) FROM traffic_payloads WHERE traffic_id = 2"); n != 1 {
		t.Fatalf("kept payload missing")
	}
}

func TestPruneLogsZeroCutoffClearsAll(t *testing.T) {
	d := openDB(t)
	_, _ = d.Exec(`INSERT INTO system_logs (timestamp, level, source, message) VALUES ('2020-01-01 00:00:00','INFO','x','a'), (datetime('now'),'INFO','x','b')`)
	m := maintenance.NewManager(d)
	if r, err := m.PruneLogs(time.Now().AddDate(0, -1, 0)); err != nil || r.LogsDeleted != 1 {
		t.Fatalf("keep month: %+v %v", r, err)
	}
	if r, err := m.PruneLogs(time.Time{}); err != nil || r.LogsDeleted != 1 {
		t.Fatalf("clear all: %+v %v", r, err)
	}
}

func TestPruneDeletesAcrossManyBatchesAndCompacts(t *testing.T) {
	d := openDB(t)
	// 45,001 old rows span three delete batches (20,000 each), the last one partial.
	if _, err := d.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 45001)
		INSERT INTO system_logs (timestamp, level, source, message) SELECT '2020-01-01 00:00:00', 'INFO', 'x', 'm' FROM n;
		INSERT INTO system_logs (timestamp, level, source, message) VALUES (datetime('now'), 'INFO', 'x', 'keep')`); err != nil {
		t.Fatal(err)
	}
	r, err := maintenance.NewManager(d).PruneLogs(time.Now().AddDate(0, -1, 0))
	if err != nil || r.LogsDeleted != 45001 {
		t.Fatalf("%+v %v", r, err)
	}
	if !r.Compacted || r.SizeAfter >= r.SizeBefore {
		t.Errorf("file not compacted: %+v", r)
	}
	if n := count(t, d, "SELECT COUNT(*) FROM system_logs"); n != 1 {
		t.Errorf("rows left: %d", n)
	}
}

func TestBackupKeepsConfigAndOnlyThePeriod(t *testing.T) {
	d := openDB(t)
	_, err := d.Exec(`
		INSERT INTO traffic_logs (id, model, status_code, timestamp) VALUES (1,'a',200,'2026-01-31 23:59:59'), (2,'a',200,'2026-02-01 00:00:00'), (3,'a',200,'2026-02-28 23:59:59'), (4,'a',200,'2026-03-01 00:00:00');
		INSERT INTO traffic_payloads (traffic_id, request_body) VALUES (1,'x'), (2,'y');
		INSERT INTO system_logs (timestamp, level, source, message) VALUES ('2026-02-15 00:00:00','INFO','x','in'), ('2026-04-01 00:00:00','INFO','x','out');
		INSERT INTO settings (key, value) VALUES ('probe', 'kept');
		INSERT INTO sessions (token, user_id, expires_at) VALUES ('secret-token', 1, '2099-01-01');`)
	if err != nil {
		t.Fatal(err)
	}
	p, err := maintenance.ParsePeriod("month", "2026-02", "", "", "", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "b.db")
	if err := maintenance.NewManager(d).Backup(dst, p.Start, p.End); err != nil {
		t.Fatal(err)
	}
	b, err := sql.Open("sqlite", dst)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	checks := map[string]int{
		"SELECT COUNT(*) FROM traffic_logs WHERE id IN (2,3)": 2,
		"SELECT COUNT(*) FROM traffic_logs":                   2,
		"SELECT COUNT(*) FROM traffic_payloads":               1,
		"SELECT COUNT(*) FROM system_logs":                    1,
		"SELECT COUNT(*) FROM settings WHERE key = 'probe'":   1,
		"SELECT COUNT(*) FROM sessions":                       0,
	}
	for q, want := range checks {
		if got := count(t, b, q); got != want {
			t.Errorf("%s = %d, want %d", q, got, want)
		}
	}
	if n := count(t, d, "SELECT COUNT(*) FROM traffic_logs"); n != 4 {
		t.Fatalf("live db changed: %d", n)
	}
}

func TestParsePeriod(t *testing.T) {
	jkt := time.FixedZone("WIB", 7*3600)
	p, err := maintenance.ParsePeriod("range", "", "", "2026-03-01", "2026-03-01", jkt)
	if err != nil || !p.End.Equal(p.Start.AddDate(0, 0, 1)) || p.Start.UTC().Hour() != 17 {
		t.Fatalf("range: %+v %v", p, err)
	}
	if p, err := maintenance.ParsePeriod("year", "", "2025", "", "", time.UTC); err != nil || p.End.Year() != 2026 || p.Label != "2025" {
		t.Fatalf("year: %+v %v", p, err)
	}
	for _, c := range [][5]string{{"range", "", "", "2026-03-02", "2026-03-01"}, {"month", "2026-13"}, {"week"}} {
		if _, err := maintenance.ParsePeriod(c[0], c[1], c[2], c[3], c[4], time.UTC); err == nil {
			t.Errorf("%v: want error", c)
		}
	}
}
