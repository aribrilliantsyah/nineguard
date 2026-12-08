package providerengine

import (
	"encoding/json"
	"testing"
)

func TestParseClaudeGrantsOffersOnlyUsableResets(t *testing.T) {
	var block any
	if err := json.Unmarshal([]byte(`{
		"eligible": true,
		"next_grant_id": "g2",
		"grants": [
			{"id": "g1", "resets_left": 1, "usable_now": true, "ends_at": "2026-12-31T00:00:00Z"},
			{"id": "g2", "resets_left": 2, "usable_now": true, "ends_at": "2027-01-31T00:00:00Z"},
			{"id": "paused", "resets_left": 5, "usable_now": true, "paused": true},
			{"id": "later", "resets_left": 5, "usable_now": false},
			{"id": "BAD ID", "resets_left": 5, "usable_now": true},
			{"id": "empty", "resets_left": 0, "usable_now": true}
		]}`), &block); err != nil {
		t.Fatal(err)
	}
	g := parseClaudeGrants(block)
	if g.Available != 3 || g.NextGrantID != "g2" || g.ExpiresAt == nil || *g.ExpiresAt != "2027-01-31T00:00:00Z" {
		t.Fatalf("got %+v", g)
	}

	// next_grant_id pointing at an unusable grant falls back to the first usable one.
	_ = json.Unmarshal([]byte(`{"eligible": true, "next_grant_id": "later", "grants": [
		{"id": "later", "resets_left": 1, "usable_now": false},
		{"id": "g1", "resets_left": 1, "usable_now": true}]}`), &block)
	if g := parseClaudeGrants(block); g.Available != 1 || g.NextGrantID != "g1" {
		t.Fatalf("fallback: %+v", g)
	}

	for _, raw := range []string{`null`, `{"eligible": false, "grants": [{"id": "g1", "resets_left": 1, "usable_now": true}]}`, `{"eligible": true, "grants": "x"}`} {
		_ = json.Unmarshal([]byte(raw), &block)
		if g := parseClaudeGrants(block); g.Available != 0 || g.NextGrantID != "" {
			t.Errorf("%s: %+v", raw, g)
		}
	}
}
