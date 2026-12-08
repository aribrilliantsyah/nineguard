// Package maintenance keeps the SQLite database small: Period Backups of chosen months,
// years or date ranges, and Retention Prunes of Traffic Explorer and Log Explorer rows.
package maintenance

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"nineguard/internal/db"
	"nineguard/internal/rollup"
)

const tsLayout = "2006-01-02 15:04:05"

// Manager runs backups and prunes against the live database.
type Manager struct {
	db *db.DB
}

func NewManager(d *db.DB) *Manager { return &Manager{db: d} }

// dataDir is the directory of the database file ("" for an in-memory database).
func (m *Manager) dataDir() (string, error) {
	var seq int
	var name, file string
	if err := m.db.QueryRow("PRAGMA database_list").Scan(&seq, &name, &file); err != nil {
		return "", err
	}
	if file == "" {
		return "", fmt.Errorf("in-memory database")
	}
	return filepath.Dir(file), nil
}

// TempDir creates a scratch directory next to the database file. /tmp is often a small
// RAM-backed tmpfs (or private to the service), so backups are built on the data disk.
func (m *Manager) TempDir() (string, error) {
	dir, _ := m.dataDir()
	return os.MkdirTemp(dir, ".nineguard-backup-")
}

// TableStats describes one log table.
type TableStats struct {
	Rows   int64  `json:"rows"`
	Oldest string `json:"oldest,omitempty"` // UTC "YYYY-MM-DD HH:MM:SS"; empty when the table is empty
	Newest string `json:"newest,omitempty"`
}

// Stats is the storage overview shown on the Database page.
type Stats struct {
	SizeBytes        int64      `json:"size_bytes"`
	ReclaimableBytes int64      `json:"reclaimable_bytes"` // free pages a VACUUM would return to the OS
	DiskFreeBytes    int64      `json:"disk_free_bytes,omitempty"`
	DiskTotalBytes   int64      `json:"disk_total_bytes,omitempty"`
	Traffic          TableStats `json:"traffic"`
	Payloads         int64      `json:"payloads"`
	SystemLogs       TableStats `json:"system_logs"`
	// PayloadBytes is the stored request+response body size. length() on a BLOB reads only the
	// record header, so this stays fast on a multi-GB table (dbstat would read every page).
	PayloadBytes int64 `json:"payload_bytes"`
	// Rollup describes the Traffic Rollup: summarized history of deleted traffic.
	Rollup RollupStats `json:"rollup"`
}

// RollupStats summarizes traffic_rollup.
type RollupStats struct {
	Rows      int64  `json:"rows"`
	Requests  int64  `json:"requests"`
	OldestDay string `json:"oldest_day,omitempty"`
	NewestDay string `json:"newest_day,omitempty"`
}

func (m *Manager) Stats() (Stats, error) {
	var s Stats
	var pageCount, pageSize, freePages int64
	if err := m.db.QueryRow("PRAGMA page_count").Scan(&pageCount); err != nil {
		return s, err
	}
	if err := m.db.QueryRow("PRAGMA page_size").Scan(&pageSize); err != nil {
		return s, err
	}
	if err := m.db.QueryRow("PRAGMA freelist_count").Scan(&freePages); err != nil {
		return s, err
	}
	s.SizeBytes = pageCount * pageSize
	s.ReclaimableBytes = freePages * pageSize
	if dir, err := m.dataDir(); err == nil {
		s.DiskFreeBytes, s.DiskTotalBytes, _ = diskSpace(dir)
	}
	var err error
	if s.Traffic, err = m.tableStats("traffic_logs"); err != nil {
		return s, err
	}
	if s.SystemLogs, err = m.tableStats("system_logs"); err != nil {
		return s, err
	}
	if err = m.db.QueryRow("SELECT COUNT(*), COALESCE(SUM(COALESCE(length(request_body), 0) + COALESCE(length(response_body), 0)), 0) FROM traffic_payloads").
		Scan(&s.Payloads, &s.PayloadBytes); err != nil {
		return s, err
	}
	var oldest, newest sql.NullString
	if err = m.db.QueryRow("SELECT COUNT(*), COALESCE(SUM(requests), 0), MIN(day), MAX(day) FROM traffic_rollup").
		Scan(&s.Rollup.Rows, &s.Rollup.Requests, &oldest, &newest); err != nil {
		return s, err
	}
	s.Rollup.OldestDay, s.Rollup.NewestDay = oldest.String, newest.String
	return s, nil
}

func (m *Manager) tableStats(table string) (TableStats, error) {
	var t TableStats
	var oldest, newest sql.NullString
	err := m.db.QueryRow("SELECT COUNT(*), MIN(timestamp), MAX(timestamp) FROM "+table).Scan(&t.Rows, &oldest, &newest)
	t.Oldest, t.Newest = normalizeTS(oldest.String), normalizeTS(newest.String)
	return t, err
}

// normalizeTS turns the driver's rendering of a DATETIME column back into tsLayout.
func normalizeTS(v string) string {
	for _, layout := range []string{tsLayout, time.RFC3339Nano, "2006-01-02T15:04:05Z"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t.UTC().Format(tsLayout)
		}
	}
	return v
}

// PruneResult reports what a prune or clear removed.
type PruneResult struct {
	TrafficDeleted  int64 `json:"traffic_deleted"`
	PayloadsDeleted int64 `json:"payloads_deleted"`
	LogsDeleted     int64 `json:"logs_deleted"`
	SummarizedDays  int64 `json:"summarized_days,omitempty"` // days whose deleted traffic was added to the Traffic Rollup
	SizeBefore      int64 `json:"size_before"`
	SizeAfter       int64 `json:"size_after"`
	// Compacted is true when VACUUM shrank the file. When false, CompactSkipped explains why;
	// the deleted rows are gone either way and their space is reused by new rows.
	Compacted      bool   `json:"compacted"`
	CompactSkipped string `json:"compact_skipped,omitempty"`
}

// deleteBatch bounds one delete transaction. In WAL mode every deleted page is written to the
// WAL first, so one huge DELETE can need gigabytes of free disk; batches plus a checkpoint keep
// the WAL small.
const deleteBatch = 20000

// PruneTraffic summarizes, then deletes, traffic rows (and their payloads) older than cutoff,
// so reports, usage summaries and lifetime quotas keep their numbers (ADR 0016).
func (m *Manager) PruneTraffic(cutoff time.Time) (PruneResult, error) {
	return m.prune(func(r *PruneResult) error {
		res, err := rollup.DeleteTraffic(m.db, cutoff)
		r.TrafficDeleted, r.PayloadsDeleted, r.SummarizedDays = res.TrafficDeleted, res.PayloadsDeleted, res.SummarizedDays
		if err != nil {
			return err
		}
		// foreign_keys is off, so payloads of rows deleted outside this path linger; drop them.
		n, err := m.deleteInBatches(`DELETE FROM traffic_payloads WHERE rowid IN (SELECT p.rowid FROM traffic_payloads p
			LEFT JOIN traffic_logs t ON t.id = p.traffic_id WHERE t.id IS NULL LIMIT ?)`)
		r.PayloadsDeleted += n
		return err
	})
}

// PrunePayloads deletes every recorded request/response body. Traffic rows, reports and
// quotas are untouched: payloads are only kept for inspection and replay.
func (m *Manager) PrunePayloads() (PruneResult, error) {
	return m.prune(func(r *PruneResult) error {
		var err error
		r.PayloadsDeleted, err = m.deleteInBatches(`DELETE FROM traffic_payloads WHERE rowid IN (SELECT rowid FROM traffic_payloads LIMIT ?)`)
		return err
	})
}

// PruneLogs deletes system log rows older than cutoff. The zero cutoff clears every row.
func (m *Manager) PruneLogs(cutoff time.Time) (PruneResult, error) {
	return m.prune(func(r *PruneResult) error {
		var err error
		if cutoff.IsZero() {
			r.LogsDeleted, err = m.deleteInBatches(`DELETE FROM system_logs WHERE id IN (SELECT id FROM system_logs LIMIT ?)`)
		} else {
			r.LogsDeleted, err = m.deleteInBatches(`DELETE FROM system_logs WHERE id IN (SELECT id FROM system_logs WHERE timestamp < datetime(?) LIMIT ?)`, cutoff.UTC().Format(tsLayout))
		}
		return err
	})
}

// deleteInBatches runs query (whose last parameter is the batch LIMIT) until it deletes
// nothing, checkpointing the WAL after each batch. Rows deleted before a failure stay deleted.
func (m *Manager) deleteInBatches(query string, args ...any) (int64, error) {
	var total int64
	args = append(args, deleteBatch)
	for {
		res, err := m.db.Exec(query, args...)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
		_, _ = m.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
		if n < deleteBatch {
			return total, nil
		}
	}
}

// prune deletes, then VACUUMs so the file shrinks, but only when the disk has room: VACUUM
// rebuilds the live data in a temp file and writes it back through the WAL, about twice the
// live size. Without room it is skipped instead of failing half way.
func (m *Manager) prune(del func(*PruneResult) error) (PruneResult, error) {
	var r PruneResult
	var err error
	if r.SizeBefore, err = m.fileSize(); err != nil {
		return r, err
	}
	if err := del(&r); err != nil {
		r.SizeAfter, _ = m.fileSize()
		return r, err
	}
	r.Compacted, r.CompactSkipped = m.compact()
	r.SizeAfter, err = m.fileSize()
	return r, err
}

// compactHeadroom keeps the disk from being filled to the last byte by a VACUUM.
const compactHeadroom = 256 << 20

func (m *Manager) compact() (bool, string) {
	var pages, freePages, pageSize int64
	if err := m.db.QueryRow("PRAGMA page_count").Scan(&pages); err != nil {
		return false, err.Error()
	}
	_ = m.db.QueryRow("PRAGMA freelist_count").Scan(&freePages)
	_ = m.db.QueryRow("PRAGMA page_size").Scan(&pageSize)
	if freePages == 0 {
		return false, "nothing to compact"
	}
	live := (pages - freePages) * pageSize
	need := 2*live + compactHeadroom
	if dir, err := m.dataDir(); err == nil {
		if free, _, ok := diskSpace(dir); ok && free < need {
			return false, fmt.Sprintf("needs %s free disk to shrink the file, only %s free; the freed %s is reused by new rows",
				humanBytes(need), humanBytes(free), humanBytes(freePages*pageSize))
		}
	}
	if _, err := m.db.Exec("VACUUM"); err != nil {
		_, _ = m.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
		return false, err.Error()
	}
	_, _ = m.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	return true, ""
}

func humanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

func (m *Manager) fileSize() (int64, error) {
	var pages, size int64
	if err := m.db.QueryRow("PRAGMA page_count").Scan(&pages); err != nil {
		return 0, err
	}
	err := m.db.QueryRow("PRAGMA page_size").Scan(&size)
	return pages * size, err
}

// Backup writes a standalone SQLite file to dst (which must not exist): every configuration
// table in full, and traffic, payloads and system logs only for [from, to). Only the chosen rows
// are copied, so a backup of one month never needs room for the whole database.
// Login sessions are left out so the file never carries live session tokens.
func (m *Manager) Backup(dst string, from, to time.Time) error {
	ctx := context.Background()
	// One connection for schema read, ATTACH, copy and DETACH: ATTACH is per connection.
	conn, err := m.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	type object struct{ typ, name, sql string }
	var objects []object
	rows, err := conn.QueryContext(ctx, `SELECT type, name, sql FROM sqlite_master
		WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' AND type IN ('table', 'index', 'trigger', 'view')
		ORDER BY CASE type WHEN 'table' THEN 0 WHEN 'index' THEN 1 ELSE 2 END, rowid`)
	if err != nil {
		return fmt.Errorf("read schema: %w", err)
	}
	for rows.Next() {
		var o object
		if err := rows.Scan(&o.typ, &o.name, &o.sql); err != nil {
			rows.Close()
			return err
		}
		objects = append(objects, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	// Tables only first; indexes after the copy so inserts stay fast.
	if err := execInFile(dst, objects, func(o object) bool { return o.typ == "table" }, func(o object) string { return o.sql }); err != nil {
		return fmt.Errorf("create backup schema: %w", err)
	}

	if _, err := conn.ExecContext(ctx, "ATTACH DATABASE ? AS bk", dst); err != nil {
		return fmt.Errorf("attach backup: %w", err)
	}
	copyErr := func() error {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		f, t := from.UTC().Format(tsLayout), to.UTC().Format(tsLayout)
		for _, o := range objects {
			if o.typ != "table" || o.name == "sessions" {
				continue
			}
			q := fmt.Sprintf(`INSERT INTO bk.%[1]q SELECT * FROM main.%[1]q`, o.name)
			var args []any
			switch o.name {
			case "traffic_logs", "system_logs":
				q += " WHERE timestamp >= datetime(?) AND timestamp < datetime(?)"
				args = []any{f, t}
			case "traffic_payloads":
				q += ` WHERE traffic_id IN (SELECT id FROM main.traffic_logs WHERE timestamp >= datetime(?) AND timestamp < datetime(?))`
				args = []any{f, t}
			}
			if _, err := tx.ExecContext(ctx, q, args...); err != nil {
				return fmt.Errorf("copy %s: %w", o.name, err)
			}
		}
		return tx.Commit()
	}()
	if _, err := conn.ExecContext(ctx, "DETACH DATABASE bk"); err != nil && copyErr == nil {
		copyErr = fmt.Errorf("detach backup: %w", err)
	}
	if copyErr != nil {
		return copyErr
	}

	if err := execInFile(dst, objects, func(o object) bool { return o.typ != "table" }, func(o object) string { return o.sql }); err != nil {
		return fmt.Errorf("create backup indexes: %w", err)
	}
	return nil
}

// execInFile runs the SQL of the selected objects against the SQLite file at path.
func execInFile[T any](path string, objects []T, keep func(T) bool, sqlOf func(T) string) error {
	b, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer b.Close()
	b.SetMaxOpenConns(1)
	for _, o := range objects {
		if !keep(o) {
			continue
		}
		if _, err := b.Exec(sqlOf(o)); err != nil {
			return err
		}
	}
	return nil
}

// Period is a resolved backup period: [Start, End) plus a filename label.
type Period struct {
	Start, End time.Time
	Label      string
}

// ParsePeriod resolves a backup scope on the viewer's calendar (loc):
// "month" with month=YYYY-MM, "year" with year=YYYY, or "range" with inclusive from/to=YYYY-MM-DD.
func ParsePeriod(scope, month, year, from, to string, loc *time.Location) (Period, error) {
	switch scope {
	case "month":
		t, err := time.ParseInLocation("2006-01", month, loc)
		if err != nil {
			return Period{}, fmt.Errorf("month must be YYYY-MM")
		}
		return Period{t, t.AddDate(0, 1, 0), t.Format("2006-01")}, nil
	case "year":
		t, err := time.ParseInLocation("2006", year, loc)
		if err != nil {
			return Period{}, fmt.Errorf("year must be YYYY")
		}
		return Period{t, t.AddDate(1, 0, 0), t.Format("2006")}, nil
	case "range":
		a, err1 := time.ParseInLocation("2006-01-02", from, loc)
		b, err2 := time.ParseInLocation("2006-01-02", to, loc)
		if err1 != nil || err2 != nil {
			return Period{}, fmt.Errorf("from and to must be YYYY-MM-DD")
		}
		if b.Before(a) {
			return Period{}, fmt.Errorf("from must not be after to")
		}
		return Period{a, b.AddDate(0, 0, 1), a.Format("2006-01-02") + "_" + b.Format("2006-01-02")}, nil
	}
	return Period{}, fmt.Errorf("scope must be month, year or range")
}

// RemoveBackup deletes a temporary backup file and its SQLite side files.
func RemoveBackup(path string) {
	for _, p := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
		_ = os.Remove(p)
	}
}
