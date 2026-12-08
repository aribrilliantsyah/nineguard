package keys_test

import (
	"testing"
	"time"
)

func TestQuotaRetentionFloorCoversEveryResettingWindow(t *testing.T) {
	mgr, d := newMgr(t)
	now := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)

	floor, lifetime, err := mgr.QuotaRetentionFloor(now)
	if err != nil || !floor.IsZero() || len(lifetime) != 0 {
		t.Fatalf("no quotas: %v %v %v", floor, lifetime, err)
	}

	_, err = d.Exec(`
		INSERT INTO api_keys (id, key, prefix, name, quota_limit, quota_period, quota_mode) VALUES
			('k1', 'sk-ng-fake1', 'p1', 'weekly-key', 100, 'weekly', 'key'),
			('k2', 'sk-ng-fake2', 'p2', 'model-key', 0, 'none', 'model'),
			('k3', 'sk-ng-fake3', 'p3', 'life-key', 100, 'total', 'key');
		INSERT INTO api_key_model_quotas (api_key_id, model_id, quota_limit, quota_period) VALUES ('k2', 'p/a', 10, 'monthly');`)
	if err != nil {
		t.Fatal(err)
	}
	floor, lifetime, err = mgr.QuotaRetentionFloor(now)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC); !floor.Equal(want) {
		t.Errorf("floor = %v, want monthly window start %v", floor, want)
	}
	if len(lifetime) != 1 || lifetime[0] != "life-key" {
		t.Errorf("lifetime = %v", lifetime)
	}
}
