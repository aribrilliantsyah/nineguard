// Package maintenance keeps the SQLite database small: Period Backups of chosen months,
// years or date ranges, and Retention Prunes of Traffic Explorer and Log Explorer rows.
package maintenance

import (
	"database/sql"
	"fmt"
	"os"
	"time"

	"nineguard/internal/db"
)

const tsLayout = "2006-01-02 15:04:05"

// Manager runs backups and prunes against the live database.
type Manager struct {
	db *db.DB
}

func NewManager(d *db.DB) *Manager { return &Manager{db: d} }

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
	Traffic          TableStats `json:"traffic"`
	Payloads         int64      `json:"payloads"`
	SystemLogs       TableStats `json:"system_logs"`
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
	var err error
	if s.Traffic, err = m.tableStats("traffic_logs"); err != nil {
		return s, err
	}
	if s.SystemLogs, err = m.tableStats("system_logs"); err != nil {
		return s, err
	}
	err = m.db.QueryRow("SELECT COUNT(*) FROM traffic_payloads").Scan(&s.Payloads)
	return s, err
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
	SizeBefore      int64 `json:"size_before"`
	SizeAfter       int64 `json:"size_after"`
}

// PruneTraffic deletes traffic rows (and their payloads) older than cutoff.
func (m *Manager) PruneTraffic(cutoff time.Time) (PruneResult, error) {
	return m.prune(func(tx *sql.Tx, r *PruneResult) error {
		ts := cutoff.UTC().Format(tsLayout)
		// foreign_keys is off, so ON DELETE CASCADE never fires: remove payloads explicitly,
		// including any orphans left by earlier deletes.
		res, err := tx.Exec(`DELETE FROM traffic_payloads WHERE traffic_id IN (SELECT id FROM traffic_logs WHERE timestamp < datetime(?))
			OR traffic_id NOT IN (SELECT id FROM traffic_logs)`, ts)
		if err != nil {
			return err
		}
		r.PayloadsDeleted, _ = res.RowsAffected()
		res, err = tx.Exec("DELETE FROM traffic_logs WHERE timestamp < datetime(?)", ts)
		if err != nil {
			return err
		}
		r.TrafficDeleted, _ = res.RowsAffected()
		return nil
	})
}

// PruneLogs deletes system log rows older than cutoff. The zero cutoff clears every row.
func (m *Manager) PruneLogs(cutoff time.Time) (PruneResult, error) {
	return m.prune(func(tx *sql.Tx, r *PruneResult) error {
		var res sql.Result
		var err error
		if cutoff.IsZero() {
			res, err = tx.Exec("DELETE FROM system_logs")
		} else {
			res, err = tx.Exec("DELETE FROM system_logs WHERE timestamp < datetime(?)", cutoff.UTC().Format(tsLayout))
		}
		if err != nil {
			return err
		}
		r.LogsDeleted, _ = res.RowsAffected()
		return nil
	})
}

// prune runs del in one transaction, then VACUUMs so the file actually shrinks.
func (m *Manager) prune(del func(*sql.Tx, *PruneResult) error) (PruneResult, error) {
	var r PruneResult
	var err error
	if r.SizeBefore, err = m.fileSize(); err != nil {
		return r, err
	}
	tx, err := m.db.Begin()
	if err != nil {
		return r, err
	}
	if err := del(tx, &r); err != nil {
		_ = tx.Rollback()
		return r, err
	}
	if err := tx.Commit(); err != nil {
		return r, err
	}
	if _, err := m.db.Exec("VACUUM"); err != nil {
		return r, fmt.Errorf("vacuum: %w", err)
	}
	_, _ = m.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	r.SizeAfter, err = m.fileSize()
	return r, err
}

func (m *Manager) fileSize() (int64, error) {
	var pages, size int64
	if err := m.db.QueryRow("PRAGMA page_count").Scan(&pages); err != nil {
		return 0, err
	}
	err := m.db.QueryRow("PRAGMA page_size").Scan(&size)
	return pages * size, err
}

// Backup writes a standalone SQLite copy to dst (which must not exist): every configuration
// table in full, and traffic, payloads and system logs only for [from, to).
// Login sessions are dropped so the file never carries live session tokens.
func (m *Manager) Backup(dst string, from, to time.Time) error {
	if _, err := m.db.Exec("VACUUM INTO ?", dst); err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	b, err := sql.Open("sqlite", dst)
	if err != nil {
		return err
	}
	defer b.Close()
	b.SetMaxOpenConns(1)
	f, t := from.UTC().Format(tsLayout), to.UTC().Format(tsLayout)
	stmts := []string{
		"DELETE FROM traffic_logs WHERE timestamp < datetime(?1) OR timestamp >= datetime(?2)",
		"DELETE FROM system_logs WHERE timestamp < datetime(?1) OR timestamp >= datetime(?2)",
		"DELETE FROM traffic_payloads WHERE traffic_id NOT IN (SELECT id FROM traffic_logs)",
		"DELETE FROM sessions",
	}
	for _, s := range stmts {
		if _, err := b.Exec(s, f, t); err != nil {
			return fmt.Errorf("filter backup: %w", err)
		}
	}
	if _, err := b.Exec("VACUUM"); err != nil {
		return fmt.Errorf("compact backup: %w", err)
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
