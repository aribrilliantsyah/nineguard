package keys_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"nineguard/internal/db"
	"nineguard/internal/keys"
	"nineguard/internal/timeutil"
)

func tsUTC(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

func insertTrafficAt(t *testing.T, d *db.DB, keyID, modelID string, tokens int64, at time.Time) {
	t.Helper()
	if _, err := d.Exec(
		`INSERT INTO traffic_logs (api_key_id, model, model_id, status_code, total_tokens, timestamp)
		 VALUES (?, ?, ?, 200, ?, ?)`,
		keyID, modelID, modelID, tokens, timeutil.SQLiteTime(at),
	); err != nil {
		t.Fatalf("insert traffic: %v", err)
	}
}

func TestResetQuotaModelRow(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	if _, err := d.Exec(`INSERT INTO models (id, name, provider_id, enabled) VALUES ('Claude-Opus-5-5', 'Opus 5.5', 'p', 1)`); err != nil {
		t.Fatal(err)
	}

	mgr := keys.NewManager(d, "")
	ki, err := mgr.CreateKeyWithOptions("dev", keys.CreateKeyOptions{
		QuotaMode: "model",
		ModelQuotas: []keys.ModelQuota{
			{ModelID: "Claude-Opus-5-5", QuotaLimit: 1000, QuotaPeriod: "weekly"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	now := tsUTC("2026-12-02T12:00:00Z") // weekly window starts Mon 2026-11-30 00:00 UTC
	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 1000, tsUTC("2026-12-02T11:00:00Z"))

	resets, err := mgr.ResetQuota(ki.ID, "model", "Claude-Opus-5-5", "admin", " deadline ", now)
	if err != nil {
		t.Fatalf("ResetQuota: %v", err)
	}
	if len(resets) != 1 {
		t.Fatalf("len(resets) = %d, want 1", len(resets))
	}
	r := resets[0]
	if r.KeyID != ki.ID || r.Scope != "model" || r.ModelID != "claude-opus-5-5" ||
		r.Period != "weekly" || r.Limit != 1000 || r.UsageBefore != 1000 ||
		r.ResetBy != "admin" || r.Note != "deadline" || r.RequestID != nil || !r.ResetAt.Equal(now) {
		t.Fatalf("unexpected reset: %+v", r)
	}

	mgr.AnnotateModelQuotas(ki, 80, now)
	row := ki.ModelQuotaFor("claude-opus-5-5")
	if row == nil {
		t.Fatal("missing model quota row")
	}
	if row.Usage != 0 || row.Status != "ok" || row.ResetCount != 1 || row.ResetTotal != 1 {
		t.Errorf("annotated row = %+v, want Usage=0 Status=ok ResetCount=1 ResetTotal=1", *row)
	}
}

func TestResetQuotaAll(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	if _, err := d.Exec(`INSERT INTO models (id, name, provider_id, enabled) VALUES
		('claude-opus-5-5', 'Opus', 'p', 1),
		('claude-sonnet-5-5', 'Sonnet', 'p', 1),
		('disabled-model', 'Disabled', 'p', 0)`); err != nil {
		t.Fatal(err)
	}

	mgr := keys.NewManager(d, "")
	ki, err := mgr.CreateKeyWithOptions("team", keys.CreateKeyOptions{
		QuotaMode: "model",
		ModelQuotas: []keys.ModelQuota{
			{ModelID: "claude-opus-5-5", QuotaLimit: 1000, QuotaPeriod: "weekly"},
			{ModelID: "claude-sonnet-5-5", QuotaLimit: 2000, QuotaPeriod: "daily"},
			{ModelID: "disabled-model", QuotaLimit: 500, QuotaPeriod: "daily"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	now := tsUTC("2026-12-02T12:00:00Z")
	insertTrafficAt(t, d, ki.ID, "claude-opus-5-5", 800, tsUTC("2026-12-02T10:00:00Z"))
	insertTrafficAt(t, d, ki.ID, "claude-sonnet-5-5", 1500, tsUTC("2026-12-02T10:00:00Z"))
	insertTrafficAt(t, d, ki.ID, "disabled-model", 500, tsUTC("2026-12-02T10:00:00Z"))

	resets, err := mgr.ResetQuota(ki.ID, "all", "", "admin", "sprint", now)
	if err != nil {
		t.Fatalf("ResetQuota(all): %v", err)
	}
	if len(resets) != 2 {
		t.Fatalf("len(resets) = %d, want 2 (inactive skipped): %+v", len(resets), resets)
	}

	got := map[string]keys.QuotaReset{}
	for _, r := range resets {
		got[r.ModelID] = r
	}
	if got["claude-opus-5-5"].UsageBefore != 800 || got["claude-sonnet-5-5"].UsageBefore != 1500 {
		t.Errorf("unexpected usage_before: %+v", got)
	}
	if _, ok := got["disabled-model"]; ok {
		t.Error("inactive row should have been skipped")
	}

	ov, err := mgr.QuotaOverview(80, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range ov.Keys {
		if k.ID != ki.ID {
			continue
		}
		for _, mq := range k.ModelQuotas {
			if mq.Inactive {
				if mq.ResetCount != 0 || mq.ResetTotal != 0 {
					t.Errorf("inactive row reset counts = (%d, %d), want (0, 0)", mq.ResetCount, mq.ResetTotal)
				}
			} else if mq.Usage != 0 || mq.ResetCount != 1 || mq.ResetTotal != 1 {
				t.Errorf("active row %s = %+v", mq.ModelID, mq)
			}
		}
	}
}

func TestResetQuotaKeyMode(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr := keys.NewManager(d, "")
	ki, err := mgr.CreateKeyWithOptions("bot", keys.CreateKeyOptions{
		QuotaMode:   "key",
		QuotaLimit:  1000,
		QuotaPeriod: "weekly",
	})
	if err != nil {
		t.Fatal(err)
	}

	now := tsUTC("2026-12-02T12:00:00Z")
	insertTrafficAt(t, d, ki.ID, "p/a", 1000, tsUTC("2026-12-02T11:00:00Z"))

	resets, err := mgr.ResetQuota(ki.ID, "key", "", "admin", "", now)
	if err != nil {
		t.Fatalf("ResetQuota(key): %v", err)
	}
	if len(resets) != 1 || resets[0].Scope != "key" || resets[0].ModelID != "" || resets[0].UsageBefore != 1000 {
		t.Fatalf("unexpected resets: %+v", resets)
	}

	ov, err := mgr.QuotaOverview(80, now)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, k := range ov.Keys {
		if k.ID == ki.ID {
			found = true
			if k.KeyQuota == nil || k.KeyQuota.Usage != 0 || k.KeyQuota.Status != "ok" || k.KeyQuota.ResetCount != 1 || k.KeyQuota.ResetTotal != 1 {
				t.Fatalf("key_quota = %+v", k.KeyQuota)
			}
		}
	}
	if !found {
		t.Fatal("key missing from overview")
	}
}

func TestResetQuotaUnknownRow(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr := keys.NewManager(d, "")
	ki, err := mgr.CreateKeyWithOptions("model-key", keys.CreateKeyOptions{
		QuotaMode: "model",
		ModelQuotas: []keys.ModelQuota{
			{ModelID: "claude-opus-5-5", QuotaLimit: 1000, QuotaPeriod: "weekly"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	unlimited, err := mgr.CreateKey("free", "all", nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	now := tsUTC("2026-12-02T12:00:00Z")
	if _, err := mgr.ResetQuota(ki.ID, "model", "unknown-model", "admin", "", now); !errors.Is(err, keys.ErrNoQuotaRow) {
		t.Errorf("unknown model err = %v, want ErrNoQuotaRow", err)
	}
	if _, err := mgr.ResetQuota(ki.ID, "key", "", "admin", "", now); !errors.Is(err, keys.ErrNoQuotaRow) {
		t.Errorf("key scope on model-mode key err = %v, want ErrNoQuotaRow", err)
	}
	if _, err := mgr.ResetQuota(unlimited.ID, "all", "", "admin", "", now); !errors.Is(err, keys.ErrNoQuotaRow) {
		t.Errorf("all scope on unlimited key err = %v, want ErrNoQuotaRow", err)
	}
	if _, err := mgr.ResetQuota("does-not-exist", "key", "", "admin", "", now); !errors.Is(err, keys.ErrNoQuotaRow) {
		t.Errorf("unknown key err = %v, want ErrNoQuotaRow", err)
	}
	if _, err := mgr.ResetQuota(ki.ID, "model", "claude-opus-5-5", "admin", strings.Repeat("a", 501), now); !errors.Is(err, keys.ErrNoteTooLong) {
		t.Errorf("long note err = %v, want ErrNoteTooLong", err)
	}
}

func TestResetCountPerWindow(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	if _, err := d.Exec(`INSERT INTO models (id, name, provider_id, enabled) VALUES ('claude-opus-5-5', 'Opus', 'p', 1)`); err != nil {
		t.Fatal(err)
	}

	mgr := keys.NewManager(d, "")
	ki, err := mgr.CreateKeyWithOptions("dev", keys.CreateKeyOptions{
		QuotaMode: "model",
		ModelQuotas: []keys.ModelQuota{
			{ModelID: "claude-opus-5-5", QuotaLimit: 1000, QuotaPeriod: "weekly"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	lastWeek := tsUTC("2026-11-25T10:00:00Z")
	thisWeek := tsUTC("2026-12-01T09:00:00Z")
	now := tsUTC("2026-12-02T12:00:00Z")

	if _, err := mgr.ResetQuota(ki.ID, "model", "claude-opus-5-5", "admin", "last week", lastWeek); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ResetQuota(ki.ID, "model", "claude-opus-5-5", "admin", "this week", thisWeek); err != nil {
		t.Fatal(err)
	}

	mgr.AnnotateModelQuotas(ki, 80, now)
	row := ki.ModelQuotaFor("claude-opus-5-5")
	if row.ResetCount != 1 || row.ResetTotal != 2 {
		t.Errorf("ResetCount=%d ResetTotal=%d, want 1 and 2", row.ResetCount, row.ResetTotal)
	}
}

func TestListQuotaResetsNewestFirst(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr := keys.NewManager(d, "")
	ki, err := mgr.CreateKeyWithOptions("bot", keys.CreateKeyOptions{
		QuotaMode:   "key",
		QuotaLimit:  1000,
		QuotaPeriod: "weekly",
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := mgr.ResetQuota(ki.ID, "key", "", "admin", "first", tsUTC("2026-12-01T10:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ResetQuota(ki.ID, "key", "", "admin", "second", tsUTC("2026-12-02T10:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ResetQuota(ki.ID, "key", "", "admin", "third", tsUTC("2026-12-02T10:00:00Z")); err != nil {
		t.Fatal(err)
	}

	list, err := mgr.ListQuotaResets(ki.ID, 10)
	if err != nil {
		t.Fatalf("ListQuotaResets: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("len = %d, want 3", len(list))
	}
	if list[0].Note != "third" || list[1].Note != "second" || list[2].Note != "first" {
		t.Errorf("order = [%s, %s, %s], want [third, second, first]", list[0].Note, list[1].Note, list[2].Note)
	}

	limited, err := mgr.ListQuotaResets(ki.ID, 2)
	if err != nil {
		t.Fatalf("ListQuotaResets(limit=2): %v", err)
	}
	if len(limited) != 2 || limited[0].Note != "third" || limited[1].Note != "second" {
		t.Errorf("limited = %+v", limited)
	}
}
