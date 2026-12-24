package keys_test

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"nineguard/internal/db"
	"nineguard/internal/keys"
	"nineguard/internal/traffic"
)

const opus = "Claude-Opus-5-5"

func TestSelfResetGrantedThenPending(t *testing.T) {
	d, _ := newKeysDB(t)
	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	if err := mgr.SetGlobalSelfResets(1); err != nil {
		t.Fatal(err)
	}
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-12-02T10:00:00Z"))
	r, err := mgr.CreateResetRequest(ki.ID, "model", opus, "n", tsUTC("2026-12-02T12:00:00Z"))
	if err != nil || r.Status != "approved" || !r.SelfService {
		t.Fatalf("first = %+v, %v; want a granted self-service reset", r, err)
	}
	if _, err := mgr.CreateResetRequest(ki.ID, "model", opus, "", tsUTC("2026-12-02T12:01:00Z")); !errors.Is(err, keys.ErrNotExhausted) {
		t.Fatalf("after reset err = %v, want ErrNotExhausted", err)
	}
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-12-03T10:00:00Z"))
	r, err = mgr.CreateResetRequest(ki.ID, "model", "claude-opus-5-5", "", tsUTC("2026-12-03T12:00:00Z"))
	if err != nil || r.Status != "pending" || r.SelfService {
		t.Fatalf("second = %+v, %v; want pending", r, err)
	}
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-12-08T10:00:00Z"))
	r, err = mgr.CreateResetRequest(ki.ID, "model", opus, "", tsUTC("2026-12-08T12:00:00Z"))
	if err != nil || r.Status != "approved" {
		t.Fatalf("next window = %+v, %v; want approved", r, err)
	}
	hist, err := mgr.ListQuotaResets(ki.ID, 0)
	if err != nil || len(hist) != 2 || !hist[0].SelfService || hist[0].ResetBy != "system" || hist[0].RequestID == nil {
		t.Fatalf("history = %+v, %v", hist, err)
	}
}

func TestSelfResetAdminResetDoesNotCount(t *testing.T) {
	d, _ := newKeysDB(t)
	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	if err := mgr.SetGlobalSelfResets(1); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ResetQuota(ki.ID, "model", opus, "admin", "", tsUTC("2026-12-01T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-12-02T10:00:00Z"))
	r, err := mgr.CreateResetRequest(ki.ID, "model", opus, "", tsUTC("2026-12-02T12:00:00Z"))
	if err != nil || r.Status != "approved" {
		t.Fatalf("r = %+v, %v; want approved", r, err)
	}
}

func TestSelfResetGlobalZeroAndTotal(t *testing.T) {
	d, _ := newKeysDB(t)
	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "total")
	if err := mgr.SetGlobalSelfResets(1); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetGlobalSelfResets(101); err == nil {
		t.Fatal("101 accepted")
	}
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-01-02T10:00:00Z"))
	if r, err := mgr.CreateResetRequest(ki.ID, "model", opus, "", tsUTC("2026-01-03T00:00:00Z")); err != nil || r.Status != "approved" {
		t.Fatalf("total first = %+v, %v", r, err)
	}
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-11-02T10:00:00Z"))
	if r, err := mgr.CreateResetRequest(ki.ID, "model", opus, "", tsUTC("2026-11-03T00:00:00Z")); err != nil || r.Status != "pending" {
		t.Fatalf("total second = %+v, %v; want pending", r, err)
	}
	mgr2, k2 := setupModelQuotaKey(t, d, "zero", 1000, "weekly")
	if err := mgr2.SetGlobalSelfResets(0); err != nil {
		t.Fatal(err)
	}
	insertTrafficAt(t, d, k2.ID, opus, 1000, tsUTC("2026-12-02T10:00:00Z"))
	if r, err := mgr2.CreateResetRequest(k2.ID, "model", opus, "", tsUTC("2026-12-02T12:00:00Z")); err != nil || r.Status != "pending" {
		t.Fatalf("global 0 = %+v, %v; want pending", r, err)
	}
}

// Two submits on one exhaustion must spend one reset, even with allowance for more.
func TestSelfResetParallelSubmits(t *testing.T) {
	d, _ := newKeysDB(t)
	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	if err := mgr.SetGlobalSelfResets(1); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetGlobalSelfResets(5); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	insertTrafficAt(t, d, ki.ID, opus, 1000, now.Add(-time.Second))
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = mgr.CreateResetRequest(ki.ID, "model", opus, "", now) }()
	}
	wg.Wait()
	if hist, err := mgr.ListQuotaResets(ki.ID, 0); err != nil || len(hist) != 1 {
		t.Fatalf("resets = %d, %v; want 1", len(hist), err)
	}
}

func TestSelfResetDefaultSurvivesMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.db")
	for _, want := range []int{1, 7} {
		d, err := db.InitDB(path)
		if err != nil {
			t.Fatal(err)
		}
		mgr := keys.NewManager(d, "")
		if n, err := mgr.GlobalSelfResets(); err != nil || n != want {
			t.Fatalf("global = %d, %v; want %d", n, err, want)
		}
		if err := mgr.SetGlobalSelfResets(7); err != nil {
			t.Fatal(err)
		}
		d.Close()
	}
}

func TestSelfResetCountedPerModelRow(t *testing.T) {
	d, _ := newKeysDB(t)
	mgr, _ := setupModelQuotaKey(t, d, "seed", 1000, "weekly")
	if err := mgr.SetGlobalSelfResets(1); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO models (id, name, provider_id, enabled) VALUES ('other-model', 'Other', 'p', 1)`); err != nil {
		t.Fatal(err)
	}
	ki, err := mgr.CreateKeyWithOptions("two", keys.CreateKeyOptions{QuotaMode: "model", ModelQuotas: []keys.ModelQuota{
		{ModelID: opus, QuotaLimit: 1000, QuotaPeriod: "weekly"},
		{ModelID: "other-model", QuotaLimit: 1000, QuotaPeriod: "weekly"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{opus, "other-model"} {
		insertTrafficAt(t, d, ki.ID, m, 1000, tsUTC("2026-12-02T10:00:00Z"))
		if r, err := mgr.CreateResetRequest(ki.ID, "model", m, "", tsUTC("2026-12-02T12:00:00Z")); err != nil || r.Status != "approved" {
			t.Fatalf("%s = %+v, %v; want approved", m, r, err)
		}
	}
}

// Key Quota with a Key Reset Schedule: Jakarta midnight is 17:00 UTC.
func TestSelfResetKeyQuotaRenewsWithSchedule(t *testing.T) {
	d, mgr := newKeysDB(t)
	if err := mgr.SetGlobalSelfResets(1); err != nil {
		t.Fatal(err)
	}
	ki, err := mgr.CreateKeyWithOptions("jkt", keys.CreateKeyOptions{
		QuotaMode: "key", QuotaLimit: 1000, QuotaPeriod: "daily",
		ResetSchedule: &traffic.ResetSchedule{Timezone: "Asia/Jakarta", Time: "00:00", Weekday: 1, Day: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ used, asked, want string }{
		{"2026-12-02T10:00:00Z", "2026-12-02T12:00:00Z", "approved"},
		{"2026-12-02T13:00:00Z", "2026-12-02T14:00:00Z", "pending"},
		{"2026-12-02T17:30:00Z", "2026-12-02T18:00:00Z", "approved"},
	} {
		insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC(step.used))
		r, err := mgr.CreateResetRequest(ki.ID, "key", "", "", tsUTC(step.asked))
		if err != nil || r.Status != step.want {
			t.Fatalf("at %s = %+v, %v; want %s", step.asked, r, err, step.want)
		}
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM quota_resets WHERE api_key_id = ? AND scope = 'key' AND model_id = ''`, ki.ID).Scan(&n); err != nil || n != 2 {
		t.Fatalf("key-scope resets = %d, %v; want 2", n, err)
	}
}

// The key's own allowance wins over the global one, both ways.
func TestSelfResetKeyOverride(t *testing.T) {
	d, _ := newKeysDB(t)
	for _, tc := range []struct{ global, own, want int }{{1, 0, 0}, {1, 3, 3}} {
		mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "total")
		if err := mgr.SetGlobalSelfResets(tc.global); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`UPDATE api_keys SET quota_self_resets = ? WHERE id = ?`, tc.own, ki.ID); err != nil {
			t.Fatal(err)
		}
		granted := 0
		for i := range tc.want + 1 {
			day := time.Date(2026, 12, 1+i, 10, 0, 0, 0, time.UTC)
			insertTrafficAt(t, d, ki.ID, opus, 1000, day)
			r, err := mgr.CreateResetRequest(ki.ID, "model", opus, "", day.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if r.Status == "approved" {
				granted++
			}
		}
		if granted != tc.want {
			t.Fatalf("global %d own %d granted %d, want %d", tc.global, tc.own, granted, tc.want)
		}
	}
}

func TestSelfResetShownInOverview(t *testing.T) {
	d, _ := newKeysDB(t)
	mgr, mk := setupModelQuotaKey(t, d, "model", 1000, "weekly")
	if err := mgr.SetGlobalSelfResets(1); err != nil {
		t.Fatal(err)
	}
	kk, err := mgr.CreateKeyWithOptions("key", keys.CreateKeyOptions{QuotaMode: "key", QuotaLimit: 1000, QuotaPeriod: "weekly"})
	if err != nil {
		t.Fatal(err)
	}
	two := 2
	if _, err := mgr.UpdateKeyAll(kk.ID, keys.KeyUpdate{Name: "key", SelfResets: &keys.SelfResetsChange{Value: &two}}); err != nil {
		t.Fatal(err)
	}
	now := tsUTC("2026-12-02T12:00:00Z")
	for _, c := range []struct{ id, scope, model string }{{mk.ID, "model", opus}, {kk.ID, "key", ""}} {
		insertTrafficAt(t, d, c.id, opus, 1000, now.Add(-time.Hour))
		if _, err := mgr.CreateResetRequest(c.id, c.scope, c.model, "", now); err != nil {
			t.Fatal(err)
		}
	}
	ov, err := mgr.QuotaOverview(80, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range ov.Keys {
		var row *keys.ModelQuota
		switch k.ID {
		case mk.ID:
			row = &k.ModelQuotas[0]
			if k.QuotaSelfResets != nil || row.SelfResetsLimit != 1 {
				t.Fatalf("model key own = %v row = %+v", k.QuotaSelfResets, row)
			}
		case kk.ID:
			row = k.KeyQuota
			if k.QuotaSelfResets == nil || *k.QuotaSelfResets != 2 || row.SelfResetsLimit != 2 {
				t.Fatalf("key key own = %v row = %+v", k.QuotaSelfResets, row)
			}
		default:
			continue
		}
		if row.SelfResetCount != 1 {
			t.Fatalf("%s self_reset_count = %d, want 1", k.Name, row.SelfResetCount)
		}
	}
}

func TestSelfResetApprovalDoesNotCount(t *testing.T) {
	d, _ := newKeysDB(t)
	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly") // allowance 0
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-12-02T10:00:00Z"))
	req, err := mgr.CreateResetRequest(ki.ID, "model", opus, "", tsUTC("2026-12-02T11:00:00Z"))
	if err != nil || req.Status != "pending" {
		t.Fatalf("request = %+v, %v; want pending", req, err)
	}
	if _, err := mgr.ApproveResetRequest(req.ID, "admin", tsUTC("2026-12-02T12:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetGlobalSelfResets(1); err != nil {
		t.Fatal(err)
	}
	insertTrafficAt(t, d, ki.ID, opus, 1000, tsUTC("2026-12-03T10:00:00Z"))
	r, err := mgr.CreateResetRequest(ki.ID, "model", opus, "", tsUTC("2026-12-03T12:00:00Z"))
	if err != nil || r.Status != "approved" {
		t.Fatalf("after approval = %+v, %v; want approved", r, err)
	}
}
