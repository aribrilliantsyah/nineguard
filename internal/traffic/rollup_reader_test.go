package traffic_test

import (
	"encoding/json"
	"math"
	"path/filepath"
	"testing"
	"time"

	"nineguard/internal/db"
	"nineguard/internal/keys"
	"nineguard/internal/models"
	"nineguard/internal/rollup"
	"nineguard/internal/traffic"
)

// seedHistory writes 60 days of mixed traffic for two keys (one later deleted), three models,
// ok/error/blocked statuses, NULL and priced costs, payloads, plugins.
func seedHistory(t *testing.T, d *db.DB, now time.Time) {
	t.Helper()
	if _, err := d.Exec(`
		INSERT INTO api_keys (id, key, prefix, name, quota_limit, quota_period) VALUES ('k1', 'sk-ng-fake1', 'p1', 'alpha', 1000000000, 'total');
		INSERT INTO models (id, name, enabled) VALUES ('p/a', 'a', 1), ('p/b', 'b', 1);`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i < 1799)
		INSERT INTO traffic_logs (timestamp, api_key, api_key_name, api_key_id, model, model_id, provider_id,
			prompt_tokens, completion_tokens, total_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
			duration_ms, status_code, tokens_saved, cost_usd, usage_estimated, thinking_requested, thinking_delivered, model_fallback)
		SELECT datetime(?, '-' || (i * 48) || ' minutes'),
			CASE WHEN i % 3 = 0 THEN 'sk-...gone' ELSE 'sk-...fake1' END,
			CASE WHEN i % 3 = 0 THEN 'deleted-key' ELSE 'alpha' END,
			CASE WHEN i % 3 = 0 THEN 'kgone' ELSE 'k1' END,
			CASE i % 3 WHEN 0 THEN 'a' WHEN 1 THEN 'b' ELSE 'c' END,
			CASE i % 3 WHEN 0 THEN 'p/a' WHEN 1 THEN 'p/b' ELSE '' END,
			'p',
			100 + i % 50, 20 + i % 7, 120 + i % 50 + i % 7, i % 11, i % 5, i % 3,
			200 + i % 900,
			CASE WHEN i % 17 = 0 THEN 500 WHEN i % 23 = 0 THEN 403 ELSE 200 END,
			i % 4,
			CASE WHEN i % 5 = 0 THEN NULL ELSE 0.001 * (i % 9) END,
			CASE WHEN i % 13 = 0 THEN 1 ELSE 0 END,
			i % 2, CASE WHEN i % 4 = 0 THEN 1 ELSE 0 END, CASE WHEN i % 29 = 0 THEN 1 ELSE 0 END
		FROM n`, now.UTC().Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO traffic_payloads (traffic_id, request_body, response_body) SELECT id, 'req', 'resp' FROM traffic_logs`); err != nil {
		t.Fatal(err)
	}
}

// snapshot renders v as JSON with floats rounded to 9 digits: summing costs per day and then
// per period differs from summing per request only by float rounding (1.92 vs 1.9200000000000002).
func snapshot(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var generic any
	if err := json.Unmarshal(b, &generic); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(roundFloats(generic))
	return string(b)
}

func roundFloats(v any) any {
	switch x := v.(type) {
	case float64:
		return math.Round(x*1e9) / 1e9
	case []any:
		for i := range x {
			x[i] = roundFloats(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = roundFloats(x[k])
		}
	}
	return v
}

// TestUsageSameBeforeAndAfterPrune is the core promise of ADR 0016: summarizing then deleting
// traffic changes no report, usage summary, lifetime quota or list total.
func TestUsageSameBeforeAndAfterPrune(t *testing.T) {
	d, err := db.InitDB(filepath.Join(t.TempDir(), "ng.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	jkt, _ := time.LoadLocation("Asia/Jakarta")
	now := time.Now()
	seedHistory(t, d, now)
	tm := traffic.NewManager(d)
	km := keys.NewManager(d, "")
	mm := models.NewManager(d)

	type views struct{ reports, summaries, quotas, keyList, modelList string }
	capture := func() views {
		var v views
		var reps []*traffic.UsageReport
		for _, p := range []struct{ period, start, end string }{
			// Rolling windows (7d, 30d) start mid-day; summarized days count by their start, so
			// only day-aligned periods are compared exactly (spec §5).
			{"all", "", ""}, {"month", "", ""}, {"last_month", "", ""},
			// Custom range ending at local midnight, so a whole rolled-up day is in or out.
			{"", now.In(jkt).AddDate(0, 0, -45).Format("2006-01-02"), now.In(jkt).AddDate(0, 0, -25).Format("2006-01-02")},
		} {
			r, err := tm.GetUsageReports(p.period, p.start, p.end, jkt)
			if err != nil {
				t.Fatal(err)
			}
			r.PluginsBreakdown = nil // plugin breakdown is raw-only by design
			reps = append(reps, r)
		}
		v.reports = snapshot(t, reps)
		var sums []*traffic.UsageSummary
		for _, rng := range []string{"all", "30d"} { // Usage Summary ranges start at local midnight
			s, err := tm.GetUsageSummary("k1", rng, jkt, now, nil)
			if err != nil {
				t.Fatal(err)
			}
			s.Sessions, s.PeakHour, s.PeakHourFormatted = 0, 0, "" // need per-request timestamps; raw-only
			sums = append(sums, s)
		}
		v.summaries = snapshot(t, sums)
		total, _, _ := traffic.GetQuotaUsage(d, "k1", "total", traffic.ResetRule{}, now)
		model, _, _ := traffic.GetModelQuotaUsage(d, "k1", "p/b", "total", traffic.ResetRule{}, now)
		since, _ := traffic.GetModelUsageSince(d, "k1", time.Time{})
		v.quotas = snapshot(t, []any{total, model, since})
		kl, err := km.ListKeys()
		if err != nil {
			t.Fatal(err)
		}
		type kt struct {
			ID     string
			Reqs   int64
			Toks   int64
			LastAt any
		}
		var ks []kt
		for _, k := range kl {
			ks = append(ks, kt{k.ID, int64(k.TotalRequests), int64(k.TotalTokens), k.LastUsedAt})
		}
		v.keyList = snapshot(t, ks)
		ml, err := mm.ListModels("")
		if err != nil {
			t.Fatal(err)
		}
		v.modelList = snapshot(t, ml)
		return v
	}

	before := capture()
	// Cut at a Jakarta midnight so the custom range above compares whole days.
	l := now.In(jkt).AddDate(0, 0, -20)
	cut := time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, jkt)
	res, err := rollup.DeleteTraffic(d, cut)
	if err != nil {
		t.Fatal(err)
	}
	if res.TrafficDeleted < 1000 || res.PayloadsDeleted != res.TrafficDeleted {
		t.Fatalf("prune did too little: %+v", res)
	}
	after := capture()

	for name, pair := range map[string][2]string{
		"reports": {before.reports, after.reports}, "usage summaries": {before.summaries, after.summaries},
		"quotas": {before.quotas, after.quotas}, "key list": {before.keyList, after.keyList},
		"model list": {before.modelList, after.modelList},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s changed by prune:\nbefore %s\nafter  %s", name, pair[0], pair[1])
		}
	}
}
