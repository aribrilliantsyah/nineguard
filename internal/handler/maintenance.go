package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nineguard/internal/auth"
	"nineguard/internal/maintenance"
)

func (h *Handler) SetMaintenance(m *maintenance.Manager) {
	h.maintenance = m
}

// requireAdmin answers 403 unless the caller is an administrator (auth disabled injects one).
func requireAdmin(w http.ResponseWriter, r *http.Request) *auth.User {
	u := auth.UserFromContext(r.Context())
	if u == nil || u.Role != "admin" {
		jsonError(w, http.StatusForbidden, "Only administrators can manage the database")
		return nil
	}
	return u
}

// retentionCutoffs returns where "keep the last month" prunes: logs keep one calendar month
// back from now; traffic also keeps raw detail for every active resetting quota window.
// Quota usage reads summarized traffic too (ADR 0016), so the floor keeps detail, not numbers.
func (h *Handler) retentionCutoffs(now time.Time) (logs, traffic time.Time, err error) {
	logs = now.UTC().AddDate(0, -1, 0)
	traffic = logs
	if h.keys != nil {
		var floor time.Time
		floor, err = h.keys.QuotaRetentionFloor(now)
		if err != nil {
			return
		}
		if !floor.IsZero() && floor.Before(traffic) {
			traffic = floor
		}
	}
	return
}

// GetDatabaseStats returns storage usage and what a "keep last month" prune would keep.
func (h *Handler) GetDatabaseStats(w http.ResponseWriter, r *http.Request) {
	if requireAdmin(w, r) == nil {
		return
	}
	stats, err := h.maintenance.Stats()
	if err != nil {
		slog.Error("database stats failed", "error", err)
		jsonError(w, http.StatusInternalServerError, "Failed to read database stats")
		return
	}
	logsCut, trafficCut, err := h.retentionCutoffs(time.Now())
	if err != nil {
		slog.Error("quota retention floor failed", "error", err)
		jsonError(w, http.StatusInternalServerError, "Failed to read quota windows")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"stats":             stats,
		"traffic_keep_from": trafficCut.Format(time.RFC3339),
		"logs_keep_from":    logsCut.Format(time.RFC3339),
	})
}

// BackupDatabase streams a Period Backup: a SQLite file with full configuration and the
// traffic, payloads and system logs of one month, one year, or an inclusive date range.
func (h *Handler) BackupDatabase(w http.ResponseWriter, r *http.Request) {
	user := requireAdmin(w, r)
	if user == nil {
		return
	}
	q := r.URL.Query()
	p, err := maintenance.ParsePeriod(q.Get("scope"), q.Get("month"), q.Get("year"), q.Get("from"), q.Get("to"), requestLocation(r))
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	dir, err := h.maintenance.TempDir()
	if err != nil {
		slog.Error("database backup temp dir failed", "error", err)
		jsonError(w, http.StatusInternalServerError, "Failed to prepare backup: "+err.Error())
		return
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "backup.db")
	defer maintenance.RemoveBackup(path)
	if err := h.maintenance.Backup(path, p.Start, p.End); err != nil {
		slog.Error("database backup failed", "error", err)
		msg := "Failed to create backup: " + err.Error()
		if strings.Contains(err.Error(), "disk is full") || strings.Contains(err.Error(), "no space left") {
			msg = "Not enough free disk on the server to build this backup. Clean up Traffic or Logs first, or choose a shorter period."
		}
		jsonError(w, http.StatusInsufficientStorage, msg)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to read backup")
		return
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil {
		w.Header().Set("Content-Length", fmt.Sprint(fi.Size()))
	}
	w.Header().Set("Content-Type", "application/vnd.sqlite3")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="nineguard-backup-%s.db"`, p.Label))
	h.logAudit(r, user.ID, user.Username, "db.backup", p.Label, "success", "")
	_, _ = io.Copy(w, f)
}

// PruneDatabase is a Retention Prune: traffic older than one month (summarized first, ADR
// 0016), system logs older than one month or all of them, or every recorded payload. Then it
// compacts the file when the disk has room.
func (h *Handler) PruneDatabase(w http.ResponseWriter, r *http.Request) {
	user := requireAdmin(w, r)
	if user == nil {
		return
	}
	var body struct {
		Target string `json:"target"` // "traffic", "logs" or "payloads"
		All    bool   `json:"all"`    // logs only: clear everything
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if body.Target != "traffic" && body.Target != "logs" && body.Target != "payloads" {
		jsonError(w, http.StatusBadRequest, "target must be traffic, logs or payloads")
		return
	}
	if body.All && body.Target != "logs" {
		jsonError(w, http.StatusBadRequest, "Traffic always keeps the last month; only logs can be cleared completely")
		return
	}
	logsCut, trafficCut, err := h.retentionCutoffs(time.Now())
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to read quota windows")
		return
	}
	var res maintenance.PruneResult
	var cutoff time.Time
	switch {
	case body.Target == "payloads":
		res, err = h.maintenance.PrunePayloads()
	case body.Target == "traffic":
		cutoff = trafficCut
		res, err = h.maintenance.PruneTraffic(cutoff)
	case body.All:
		res, err = h.maintenance.PruneLogs(time.Time{})
	default:
		cutoff = logsCut
		res, err = h.maintenance.PruneLogs(cutoff)
	}
	if err != nil {
		slog.Error("database prune failed", "target", body.Target, "error", err)
		jsonError(w, http.StatusInternalServerError, "Failed to clean up the database: "+err.Error())
		return
	}
	if !res.Compacted && res.CompactSkipped != "" {
		slog.Warn("database prune deleted rows but did not shrink the file", "target", body.Target, "reason", res.CompactSkipped)
	}
	scope := "all"
	if !cutoff.IsZero() {
		scope = "before " + cutoff.Format(time.RFC3339)
	}
	h.logAudit(r, user.ID, user.Username, "db.prune."+body.Target, scope, "success",
		fmt.Sprintf("traffic=%d payloads=%d logs=%d summarized_days=%d", res.TrafficDeleted, res.PayloadsDeleted, res.LogsDeleted, res.SummarizedDays))
	jsonResponse(w, http.StatusOK, res)
}
