package sdkupdate

import (
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The SDK's module path gains /vN with each major version, so the lookup must not pin one.
func TestModuleFromDeps(t *testing.T) {
	cases := []struct {
		name          string
		deps          []*debug.Module
		path, version string
	}{
		{"v8", []*debug.Module{{Path: "github.com/gin-gonic/gin", Version: "v1.12.0"}, {Path: "github.com/router-for-me/CLIProxyAPI/v8", Version: "v8.1.32"}}, "github.com/router-for-me/CLIProxyAPI/v8", "v8.1.32"},
		{"v9 after a major bump", []*debug.Module{{Path: "github.com/router-for-me/CLIProxyAPI/v9", Version: "v9.0.0"}}, "github.com/router-for-me/CLIProxyAPI/v9", "v9.0.0"},
		{"v10", []*debug.Module{{Path: "github.com/router-for-me/CLIProxyAPI/v10", Version: "v10.2.1"}}, "github.com/router-for-me/CLIProxyAPI/v10", "v10.2.1"},
		{"replace with version wins", []*debug.Module{{Path: "github.com/router-for-me/CLIProxyAPI/v8", Version: "v8.1.32", Replace: &debug.Module{Path: "example.com/fork/v8", Version: "v8.1.33"}}}, "github.com/router-for-me/CLIProxyAPI/v8", "v8.1.33"},
		{"replace to local path is unknown", []*debug.Module{{Path: "github.com/router-for-me/CLIProxyAPI/v8", Version: "v8.1.32", Replace: &debug.Module{Path: "../CLIProxyAPI"}}}, "github.com/router-for-me/CLIProxyAPI/v8", ""},
		{"lookalike module is ignored", []*debug.Module{{Path: "github.com/router-for-me/CLIProxyAPI-plugins", Version: "v1.0.0"}}, "", ""},
		{"absent", nil, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, version := moduleFromDeps(tc.deps)
			if path != tc.path || version != tc.version {
				t.Errorf("moduleFromDeps = (%q, %q), want (%q, %q)", path, version, tc.path, tc.version)
			}
		})
	}
}

func TestCompare(t *testing.T) {
	tests := []struct {
		name    string
		current string
		latest  string
		want    string
	}{
		{name: "newer minor/patch", current: "v8.1.27", latest: "v8.1.32", want: "minor"},
		{name: "equal", current: "v8.1.27", latest: "v8.1.27", want: "none"},
		{name: "newer major", current: "v8.1.27", latest: "v9.0.0", want: "major"},
		{name: "older", current: "v8.1.27", latest: "v8.1.20", want: "none"},
		{name: "unparsable latest", current: "v8.1.27", latest: "not-a-tag", want: "none"},
		{name: "incomplete latest", current: "v8.1.27", latest: "v8.1", want: "none"},
		{name: "unknown current", current: "", latest: "v8.1.32", want: "none"},
		{name: "prerelease and build suffix", current: "v8.1.27-rc.1", latest: "v8.1.32+meta", want: "minor"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Compare(tt.current, tt.latest); got != tt.want {
				t.Errorf("Compare(%q, %q) = %q, want %q", tt.current, tt.latest, got, tt.want)
			}
		})
	}
}

func TestCheckerCachesAndBacksOff(t *testing.T) {
	var hits atomic.Int32
	var fail atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v8.1.32","html_url":"https://example/rel"}`))
	}))
	defer srv.Close()

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	fakeClock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	c := &Checker{
		URL:     srv.URL,
		Current: "v8.1.27",
		now:     fakeClock,
	}

	// First call returns immediately with empty cache and triggers background refresh.
	st := c.Status()
	if st.Update != "none" || st.Latest != "" {
		t.Fatalf("initial Status() = %+v, want Update=none and empty Latest", st)
	}
	c.wait()

	// Second call sees cached result.
	st = c.Status()
	if st.Latest != "v8.1.32" || st.LatestURL != "https://example/rel" || st.Update != "minor" || !st.CheckEnabled || st.CheckedAt == nil {
		t.Fatalf("cached Status() = %+v, want v8.1.32 minor with CheckedAt", st)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("hits = %d, want 1", got)
	}

	// 11h later: still cached, no new hit.
	advance(11 * time.Hour)
	_ = c.Status()
	c.wait()
	if got := hits.Load(); got != 1 {
		t.Fatalf("after 11h hits = %d, want 1", got)
	}

	// Past 12h: triggers refresh.
	advance(2 * time.Hour)
	_ = c.Status()
	c.wait()
	if got := hits.Load(); got != 2 {
		t.Fatalf("after 13h hits = %d, want 2", got)
	}

	// Server fails: keeps last good Latest, backs off 1h.
	fail.Store(true)
	advance(13 * time.Hour)
	_ = c.Status()
	c.wait()
	if got := hits.Load(); got != 3 {
		t.Fatalf("after failure hits = %d, want 3", got)
	}
	st = c.Status()
	if st.Latest != "v8.1.32" {
		t.Fatalf("after failure Latest = %q, want preserved v8.1.32", st.Latest)
	}

	// 30m later: still in 1h backoff, no new hit.
	advance(30 * time.Minute)
	_ = c.Status()
	c.wait()
	if got := hits.Load(); got != 3 {
		t.Fatalf("at 30m backoff hits = %d, want 3", got)
	}

	// 61m total after failure: retries.
	advance(31 * time.Minute)
	_ = c.Status()
	c.wait()
	if got := hits.Load(); got != 4 {
		t.Fatalf("at 61m after failure hits = %d, want 4", got)
	}
}

func TestCheckerDisabled(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := &Checker{
		URL:      srv.URL,
		Current:  "v8.1.27",
		Disabled: true,
	}

	st := c.Status()
	c.wait()

	if hits.Load() != 0 {
		t.Fatalf("disabled checker made %d HTTP hits, want 0", hits.Load())
	}
	if st.CheckEnabled {
		t.Fatalf("CheckEnabled = true, want false")
	}
	if st.Current != "v8.1.27" {
		t.Fatalf("Current = %q, want v8.1.27", st.Current)
	}
	if st.Update != "none" {
		t.Fatalf("Update = %q, want none", st.Update)
	}
}
