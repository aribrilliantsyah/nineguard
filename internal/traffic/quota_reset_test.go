package traffic_test

import (
	"testing"
	"time"

	"nineguard/internal/db"
	"nineguard/internal/traffic"
)

func insertReset(t *testing.T, d *db.DB, keyID, scope, modelID, at string) {
	t.Helper()
	if _, err := d.Exec(
		`INSERT INTO quota_resets (api_key_id, scope, model_id, quota_period, quota_limit, usage_before, reset_at, reset_by)
		 VALUES (?, ?, ?, 'weekly', 1000, 500, ?, 'admin')`,
		keyID, scope, modelID, at,
	); err != nil {
		t.Fatalf("insert reset: %v", err)
	}
}

func TestKeyQuotaUsageCountsFromReset(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	now := ts("2026-12-02T12:00:00Z") // weekly window starts Mon 2026-11-30 00:00
	insertTokens(t, d, "k", "", 500, "2026-11-30 10:00:00")
	insertTokens(t, d, "k", "", 300, "2026-12-02 11:00:00")
	insertReset(t, d, "k", "key", "", "2026-12-02 10:00:00")

	got, resetAt, err := traffic.GetQuotaUsage(d, "k", "weekly", traffic.ResetRule{}, now)
	if err != nil {
		t.Fatalf("GetQuotaUsage: %v", err)
	}
	if got != 300 {
		t.Errorf("usage = %d, want 300", got)
	}
	if want := ts("2026-12-07T00:00:00Z"); !resetAt.Equal(want) {
		t.Errorf("resetAt = %s, want %s", resetAt, want)
	}
}

func TestResetFromPreviousWindowIgnored(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	now := ts("2026-12-02T12:00:00Z")
	insertReset(t, d, "k", "key", "", "2026-11-25 10:00:00")
	insertTokens(t, d, "k", "", 500, "2026-11-30 10:00:00")

	got, _, err := traffic.GetQuotaUsage(d, "k", "weekly", traffic.ResetRule{}, now)
	if err != nil {
		t.Fatalf("GetQuotaUsage: %v", err)
	}
	if got != 500 {
		t.Errorf("usage = %d, want 500", got)
	}
}

func TestModelResetIsPerModelAndCaseInsensitive(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	now := ts("2026-12-02T12:00:00Z")
	windowStart := ts("2026-11-30T00:00:00Z")
	insertReset(t, d, "k", "model", "claude-opus-5-5", "2026-12-02 10:00:00")
	insertTokens(t, d, "k", "Claude-Opus-5-5", 400, "2026-12-01 10:00:00")
	insertTokens(t, d, "k", "Claude-Opus-5-5", 100, "2026-12-02 11:00:00")
	insertTokens(t, d, "k", "claude-sonnet-5-5", 700, "2026-12-01 10:00:00")

	opus, _, err := traffic.GetModelQuotaUsage(d, "k", "Claude-Opus-5-5", "weekly", traffic.ResetRule{}, now)
	if err != nil {
		t.Fatalf("GetModelQuotaUsage opus: %v", err)
	}
	if opus != 100 {
		t.Errorf("opus usage = %d, want 100", opus)
	}

	sonnet, _, err := traffic.GetModelQuotaUsage(d, "k", "claude-sonnet-5-5", "weekly", traffic.ResetRule{}, now)
	if err != nil {
		t.Fatalf("GetModelQuotaUsage sonnet: %v", err)
	}
	if sonnet != 700 {
		t.Errorf("sonnet usage = %d, want 700", sonnet)
	}

	m, err := traffic.GetModelUsageSince(d, "k", windowStart)
	if err != nil {
		t.Fatalf("GetModelUsageSince: %v", err)
	}
	if m["claude-opus-5-5"] != 100 || m["claude-sonnet-5-5"] != 700 || len(m) != 2 {
		t.Errorf("GetModelUsageSince = %v, want {claude-opus-5-5:100, claude-sonnet-5-5:700}", m)
	}
}

func TestKeyResetDoesNotAffectModelRows(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	now := ts("2026-12-02T12:00:00Z")
	windowStart := ts("2026-11-30T00:00:00Z")

	// Key reset on k1 leaves model rows untouched.
	insertReset(t, d, "k1", "key", "", "2026-12-02 10:00:00")
	insertTokens(t, d, "k1", "claude-opus-5-5", 400, "2026-12-01 10:00:00")
	insertTokens(t, d, "k1", "claude-opus-5-5", 100, "2026-12-02 11:00:00")

	keyUsage, _, err := traffic.GetQuotaUsage(d, "k1", "weekly", traffic.ResetRule{}, now)
	if err != nil || keyUsage != 100 {
		t.Fatalf("k1 key usage = %d (%v), want 100", keyUsage, err)
	}
	modelUsage, _, err := traffic.GetModelQuotaUsage(d, "k1", "claude-opus-5-5", "weekly", traffic.ResetRule{}, now)
	if err != nil || modelUsage != 500 {
		t.Fatalf("k1 model usage = %d (%v), want 500", modelUsage, err)
	}
	since, err := traffic.GetModelUsageSince(d, "k1", windowStart)
	if err != nil || since["claude-opus-5-5"] != 500 {
		t.Fatalf("k1 GetModelUsageSince = %v (%v), want 500", since, err)
	}

	// Model reset on k2 leaves key quota usage untouched.
	insertReset(t, d, "k2", "model", "claude-opus-5-5", "2026-12-02 10:00:00")
	insertTokens(t, d, "k2", "claude-opus-5-5", 400, "2026-12-01 10:00:00")
	insertTokens(t, d, "k2", "claude-opus-5-5", 100, "2026-12-02 11:00:00")

	k2ModelUsage, _, err := traffic.GetModelQuotaUsage(d, "k2", "claude-opus-5-5", "weekly", traffic.ResetRule{}, now)
	if err != nil || k2ModelUsage != 100 {
		t.Fatalf("k2 model usage = %d (%v), want 100", k2ModelUsage, err)
	}
	k2KeyUsage, _, err := traffic.GetQuotaUsage(d, "k2", "weekly", traffic.ResetRule{}, now)
	if err != nil || k2KeyUsage != 500 {
		t.Fatalf("k2 key usage = %d (%v), want 500", k2KeyUsage, err)
	}
}

func TestCountResets(t *testing.T) {
	in := []time.Time{
		ts("2026-11-25T10:00:00Z"),
		ts("2026-12-01T09:00:00Z"),
		ts("2026-12-02T10:00:00Z"),
	}
	inWin, total := traffic.CountResets(in, ts("2026-11-30T00:00:00Z"))
	if inWin != 2 || total != 3 {
		t.Errorf("CountResets = (%d, %d), want (2, 3)", inWin, total)
	}
}

func TestResetTimesAndScopeID(t *testing.T) {
	if got := traffic.ResetScopeID(traffic.ResetScopeKey, ""); got != "key" {
		t.Errorf("ResetScopeID(key) = %q, want %q", got, "key")
	}
	if got := traffic.ResetScopeID(traffic.ResetScopeModel, "Claude-Opus-5-5"); got != "model:claude-opus-5-5" {
		t.Errorf("ResetScopeID(model) = %q, want %q", got, "model:claude-opus-5-5")
	}

	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	insertReset(t, d, "k1", "key", "", "2026-12-02 10:00:00")
	insertReset(t, d, "k1", "key", "", "2026-11-25 10:00:00")
	insertReset(t, d, "k1", "model", "claude-opus-5-5", "2026-12-01 09:00:00")
	insertReset(t, d, "k2", "key", "", "2026-12-02 11:00:00")

	got, err := traffic.ResetTimes(d, "k1")
	if err != nil {
		t.Fatalf("ResetTimes: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2: %v", len(got), got)
	}
	keyTimes := got["key"]
	if len(keyTimes) != 2 || !keyTimes[0].Equal(ts("2026-11-25T10:00:00Z")) || !keyTimes[1].Equal(ts("2026-12-02T10:00:00Z")) {
		t.Errorf("keyTimes = %v", keyTimes)
	}
	modelTimes := got["model:claude-opus-5-5"]
	if len(modelTimes) != 1 || !modelTimes[0].Equal(ts("2026-12-01T09:00:00Z")) {
		t.Errorf("modelTimes = %v", modelTimes)
	}
}

// Rolled-up days (ADR 0016) obey the reset floor too: a day that started before the reset is
// left out, a later day counts. Raw rows after the reset still count.
func TestQuotaResetFloorAppliesToRollup(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	if _, err := d.Exec(`INSERT INTO traffic_rollup (day, day_start, api_key_id, model, model_id, total_tokens) VALUES
		('2026-10-01', '2026-10-01 00:00:00', 'k', 'm', 'p/m', 400),
		('2026-10-20', '2026-10-20 00:00:00', 'k', 'm', 'p/m', 50)`); err != nil {
		t.Fatalf("insert rollup: %v", err)
	}
	insertTokens(t, d, "k", "p/m", 7, "2026-12-02 11:00:00")
	insertReset(t, d, "k", "key", "", "2026-10-10 00:00:00")
	insertReset(t, d, "k", "model", "p/m", "2026-10-10 00:00:00")

	now := ts("2026-12-02T12:00:00Z")
	if got, _, err := traffic.GetQuotaUsage(d, "k", "total", traffic.ResetRule{}, now); err != nil || got != 57 {
		t.Errorf("GetQuotaUsage = %d (%v), want 57", got, err)
	}
	if got, _, err := traffic.GetModelQuotaUsage(d, "k", "p/m", "total", traffic.ResetRule{}, now); err != nil || got != 57 {
		t.Errorf("GetModelQuotaUsage = %d (%v), want 57", got, err)
	}
	if m, err := traffic.GetModelUsageSince(d, "k", time.Unix(0, 0)); err != nil || m["p/m"] != 57 {
		t.Errorf("GetModelUsageSince = %v (%v), want p/m:57", m, err)
	}
}
