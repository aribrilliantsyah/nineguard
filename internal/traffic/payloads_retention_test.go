package traffic_test

import (
	"testing"

	"nineguard/internal/db"
	"nineguard/internal/traffic"
)

func TestPayloadRetentionBounds(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	tm := traffic.NewManager(d)
	if got := tm.GetPayloadRetentionHours(); got != 24 {
		t.Errorf("default %d", got)
	}
	for _, bad := range []int{0, 169, -1} {
		if err := tm.SetPayloadRetentionHours(bad); err == nil {
			t.Errorf("%d accepted", bad)
		}
	}
	if err := tm.SetPayloadRetentionHours(6); err != nil || tm.GetPayloadRetentionHours() != 6 {
		t.Errorf("6: %v %d", err, tm.GetPayloadRetentionHours())
	}
}
