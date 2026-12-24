package keys_test

import (
	"errors"
	"strings"
	"testing"

	"nineguard/internal/db"
	"nineguard/internal/keys"
	"nineguard/internal/traffic"
)

func setupModelQuotaKey(t *testing.T, d *db.DB, name string, limit int64, period string) (*keys.Manager, *keys.KeyInfo) {
	t.Helper()
	if _, err := d.Exec(`INSERT OR IGNORE INTO models (id, name, provider_id, enabled) VALUES ('Claude-Opus-5-5', 'Opus 5.5', 'p', 1)`); err != nil {
		t.Fatal(err)
	}
	mgr := keys.NewManager(d, "")
	ki, err := mgr.CreateKeyWithOptions(name, keys.CreateKeyOptions{
		QuotaMode: "model",
		ModelQuotas: []keys.ModelQuota{
			{ModelID: "Claude-Opus-5-5", QuotaLimit: limit, QuotaPeriod: period},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetGlobalSelfResets(0); err != nil { // these tests cover the admin flow
		t.Fatal(err)
	}
	return mgr, ki
}

func TestCreateRequestOnlyWhenExhausted(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	now := tsUTC("2026-12-02T12:00:00Z") // weekly window: Mon 2026-11-30 00:00 .. Mon 2026-12-07 00:00

	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 999, tsUTC("2026-12-02T10:00:00Z"))
	if _, err := mgr.CreateResetRequest(ki.ID, "model", "Claude-Opus-5-5", "almost out", now); !errors.Is(err, keys.ErrNotExhausted) {
		t.Fatalf("999/1000 err = %v, want ErrNotExhausted", err)
	}

	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 1, tsUTC("2026-12-02T11:00:00Z"))
	if _, err := mgr.CreateResetRequest(ki.ID, "model", "Claude-Opus-5-5", strings.Repeat("x", 501), now); !errors.Is(err, keys.ErrNoteTooLong) {
		t.Fatalf("long note err = %v, want ErrNoteTooLong", err)
	}
	if _, err := mgr.CreateResetRequest(ki.ID, "model", "unknown-model", "", now); !errors.Is(err, keys.ErrNoQuotaRow) {
		t.Fatalf("unknown model err = %v, want ErrNoQuotaRow", err)
	}
	if _, err := mgr.CreateResetRequest(ki.ID, "all", "", "", now); !errors.Is(err, keys.ErrNoQuotaRow) {
		t.Fatalf("all scope err = %v, want ErrNoQuotaRow", err)
	}

	req, err := mgr.CreateResetRequest(ki.ID, "model", "Claude-Opus-5-5", "  need more tokens  ", now)
	if err != nil {
		t.Fatalf("CreateResetRequest: %v", err)
	}
	wantEnd := tsUTC("2026-12-07T00:00:00Z")
	if req.ID == 0 || req.KeyID != ki.ID || req.Scope != "model" || req.ModelID != "claude-opus-5-5" ||
		req.Period != "weekly" || !req.WindowEnd.Equal(wantEnd) || req.UsageAt != 1000 || req.Limit != 1000 ||
		req.Note != "need more tokens" || req.Status != "pending" || req.Expired || !req.CreatedAt.Equal(now) {
		t.Fatalf("unexpected request: %+v", req)
	}
}

func TestCreateRequestDuplicatePending(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr := keys.NewManager(d, "")
	if err := mgr.SetGlobalSelfResets(0); err != nil {
		t.Fatal(err)
	}
	ki, err := mgr.CreateKeyWithOptions("bot", keys.CreateKeyOptions{
		QuotaMode:   "key",
		QuotaLimit:  500,
		QuotaPeriod: "daily",
	})
	if err != nil {
		t.Fatal(err)
	}

	now := tsUTC("2026-12-02T12:00:00Z")
	insertTrafficAt(t, d, ki.ID, "p/a", 500, tsUTC("2026-12-02T11:00:00Z"))

	if _, err := mgr.CreateResetRequest(ki.ID, "key", "", "first", now); err != nil {
		t.Fatalf("first CreateResetRequest: %v", err)
	}
	if _, err := mgr.CreateResetRequest(ki.ID, "key", "", "second", now); !errors.Is(err, keys.ErrAlreadyPending) {
		t.Fatalf("duplicate CreateResetRequest err = %v, want ErrAlreadyPending", err)
	}
}

func TestStalePendingExpiresOnNewRequest(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")

	week1 := tsUTC("2026-12-02T12:00:00Z") // window ends 2026-12-07 00:00Z
	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 1000, tsUTC("2026-12-02T10:00:00Z"))
	first, err := mgr.CreateResetRequest(ki.ID, "model", "claude-opus-5-5", "week1", week1)
	if err != nil {
		t.Fatalf("week1 CreateResetRequest: %v", err)
	}

	week2 := tsUTC("2026-12-08T12:00:00Z") // new window: 2026-12-07 .. 2026-12-14
	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 1000, tsUTC("2026-12-08T10:00:00Z"))
	second, err := mgr.CreateResetRequest(ki.ID, "model", "claude-opus-5-5", "week2", week2)
	if err != nil {
		t.Fatalf("week2 CreateResetRequest: %v", err)
	}
	if second.ID == first.ID || second.Status != "pending" || second.Expired {
		t.Fatalf("unexpected second request: %+v", second)
	}

	all, err := mgr.ListResetRequests("", week2)
	if err != nil {
		t.Fatalf("ListResetRequests: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("len(all) = %d, want 2", len(all))
	}
	byID := map[int64]keys.QuotaResetRequest{}
	for _, r := range all {
		byID[r.ID] = r
	}
	if byID[first.ID].Status != "expired" || !byID[first.ID].Expired {
		t.Errorf("first request = %+v, want status=expired Expired=true", byID[first.ID])
	}
	if byID[second.ID].Status != "pending" || byID[second.ID].Expired {
		t.Errorf("second request = %+v, want status=pending Expired=false", byID[second.ID])
	}
}

func TestApproveCreatesLinkedReset(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	tCreate := tsUTC("2026-12-02T11:00:00Z")
	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 1000, tsUTC("2026-12-02T10:00:00Z"))

	req, err := mgr.CreateResetRequest(ki.ID, "model", "Claude-Opus-5-5", "deploy rush", tCreate)
	if err != nil {
		t.Fatal(err)
	}

	tApprove := tsUTC("2026-12-02T12:00:00Z")
	reset, err := mgr.ApproveResetRequest(req.ID, "alice", tApprove)
	if err != nil {
		t.Fatalf("ApproveResetRequest: %v", err)
	}
	if reset.RequestID == nil || *reset.RequestID != req.ID || reset.ResetBy != "alice" ||
		reset.UsageBefore != 1000 || reset.ModelID != "claude-opus-5-5" || !reset.ResetAt.Equal(tApprove) {
		t.Fatalf("unexpected reset: %+v", reset)
	}

	list, err := mgr.ListResetRequests("", tApprove)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Status != "approved" || list[0].DecidedBy != "alice" ||
		list[0].DecidedAt == nil || !list[0].DecidedAt.Equal(tApprove) {
		t.Fatalf("approved request = %+v", list)
	}

	mgr.AnnotateModelQuotas(ki, 80, tApprove)
	row := ki.ModelQuotaFor("claude-opus-5-5")
	if row.Usage != 0 || row.Status != "ok" || row.ResetCount != 1 {
		t.Errorf("annotated row = %+v, want Usage=0 Status=ok ResetCount=1", *row)
	}

	latest, err := mgr.LatestResetRequests(ki.ID, tApprove)
	if err != nil {
		t.Fatal(err)
	}
	scopeKey := traffic.ResetScopeID(traffic.ResetScopeModel, "claude-opus-5-5")
	if got, ok := latest[scopeKey]; !ok || got.ID != req.ID || got.Status != "approved" {
		t.Errorf("LatestResetRequests = %+v", latest)
	}
}

func TestApproveExpiredOrClosed(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	tCreate := tsUTC("2026-12-02T11:00:00Z") // window ends 2026-12-07 00:00Z
	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 1000, tsUTC("2026-12-02T10:00:00Z"))

	req1, err := mgr.CreateResetRequest(ki.ID, "model", "claude-opus-5-5", "", tCreate)
	if err != nil {
		t.Fatal(err)
	}
	afterEnd := tsUTC("2026-12-07T00:00:00Z")
	if _, err := mgr.ApproveResetRequest(req1.ID, "alice", afterEnd); !errors.Is(err, keys.ErrRequestClosed) {
		t.Fatalf("approve at window_end err = %v, want ErrRequestClosed", err)
	}
	if resets, err := mgr.ListQuotaResets(ki.ID, 10); err != nil || len(resets) != 0 {
		t.Fatalf("expected 0 resets after expired approve, got %+v, err=%v", resets, err)
	}

	// New window: exhaust, create, approve once, then approve twice and reject approved.
	week2 := tsUTC("2026-12-08T10:00:00Z")
	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 1000, tsUTC("2026-12-08T09:00:00Z"))
	req2, err := mgr.CreateResetRequest(ki.ID, "model", "claude-opus-5-5", "", week2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ApproveResetRequest(req2.ID, "alice", week2); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ApproveResetRequest(req2.ID, "alice", week2); !errors.Is(err, keys.ErrRequestClosed) {
		t.Fatalf("double approve err = %v, want ErrRequestClosed", err)
	}
	if err := mgr.RejectResetRequest(req2.ID, "alice", "too late", week2); !errors.Is(err, keys.ErrRequestClosed) {
		t.Fatalf("reject approved err = %v, want ErrRequestClosed", err)
	}
}

func TestApproveAfterRowDeleted(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	now := tsUTC("2026-12-02T11:00:00Z")
	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 1000, tsUTC("2026-12-02T10:00:00Z"))

	req, err := mgr.CreateResetRequest(ki.ID, "model", "claude-opus-5-5", "", now)
	if err != nil {
		t.Fatal(err)
	}

	empty := []keys.ModelQuota{}
	if _, err := mgr.UpdateKeyAll(ki.ID, keys.KeyUpdate{
		Name:            ki.Name,
		ModelAccessMode: ki.ModelAccessMode,
		ModelQuotas:     &empty,
	}); err != nil {
		t.Fatalf("UpdateKeyAll: %v", err)
	}

	if _, err := mgr.ApproveResetRequest(req.ID, "alice", now); !errors.Is(err, keys.ErrRequestClosed) {
		t.Fatalf("approve after row deleted err = %v, want ErrRequestClosed", err)
	}
	if resets, err := mgr.ListQuotaResets(ki.ID, 10); err != nil || len(resets) != 0 {
		t.Fatalf("expected 0 resets, got %+v, err=%v", resets, err)
	}
	list, err := mgr.ListResetRequests("", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != req.ID || list[0].Status != "expired" || !list[0].Expired {
		t.Fatalf("request after row deleted = %+v, want status=expired Expired=true", list)
	}
}

func TestPendingCountSkipsRemovedRow(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	now := tsUTC("2026-12-02T11:00:00Z")
	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 1000, tsUTC("2026-12-02T10:00:00Z"))

	if _, err := mgr.CreateResetRequest(ki.ID, "model", "claude-opus-5-5", "", now); err != nil {
		t.Fatal(err)
	}
	if n, err := mgr.PendingRequestCount(now); err != nil || n != 1 {
		t.Fatalf("before delete PendingRequestCount = %d, err=%v, want 1", n, err)
	}

	empty := []keys.ModelQuota{}
	if _, err := mgr.UpdateKeyAll(ki.ID, keys.KeyUpdate{
		Name:            ki.Name,
		ModelAccessMode: ki.ModelAccessMode,
		ModelQuotas:     &empty,
	}); err != nil {
		t.Fatalf("UpdateKeyAll: %v", err)
	}

	if n, err := mgr.PendingRequestCount(now); err != nil || n != 0 {
		t.Fatalf("after delete PendingRequestCount = %d, err=%v, want 0", n, err)
	}
	pendingList, err := mgr.ListResetRequests("pending", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(pendingList) != 0 {
		t.Fatalf("pendingList after row deleted = %+v, want empty", pendingList)
	}
}

func TestApproveAfterWindowChanged(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	now := tsUTC("2026-12-02T11:00:00Z")
	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 1000, tsUTC("2026-12-02T10:00:00Z"))

	req, err := mgr.CreateResetRequest(ki.ID, "model", "claude-opus-5-5", "weekly window", now)
	if err != nil {
		t.Fatal(err)
	}

	daily := []keys.ModelQuota{
		{ModelID: "Claude-Opus-5-5", QuotaLimit: 1000, QuotaPeriod: "daily"},
	}
	if _, err := mgr.UpdateKeyAll(ki.ID, keys.KeyUpdate{
		Name:            ki.Name,
		ModelAccessMode: ki.ModelAccessMode,
		ModelQuotas:     &daily,
	}); err != nil {
		t.Fatalf("UpdateKeyAll: %v", err)
	}

	if _, err := mgr.ApproveResetRequest(req.ID, "alice", now); !errors.Is(err, keys.ErrRequestClosed) {
		t.Fatalf("approve after window changed err = %v, want ErrRequestClosed", err)
	}
	if resets, err := mgr.ListQuotaResets(ki.ID, 10); err != nil || len(resets) != 0 {
		t.Fatalf("expected 0 resets, got %+v, err=%v", resets, err)
	}
	list, err := mgr.ListResetRequests("", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != req.ID || list[0].Status != "expired" || !list[0].Expired {
		t.Fatalf("request after window changed = %+v, want status=expired Expired=true", list)
	}
	if n, err := mgr.PendingRequestCount(now); err != nil || n != 0 {
		t.Fatalf("PendingRequestCount = %d, err=%v, want 0", n, err)
	}
}

func TestRejectStoresReason(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	tCreate := tsUTC("2026-12-02T11:00:00Z")
	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 1000, tsUTC("2026-12-02T10:00:00Z"))

	req, err := mgr.CreateResetRequest(ki.ID, "model", "claude-opus-5-5", "please", tCreate)
	if err != nil {
		t.Fatal(err)
	}

	tReject := tsUTC("2026-12-02T12:00:00Z")
	if err := mgr.RejectResetRequest(req.ID, "bob", strings.Repeat("r", 501), tReject); !errors.Is(err, keys.ErrNoteTooLong) {
		t.Fatalf("long reason err = %v, want ErrNoteTooLong", err)
	}
	if err := mgr.RejectResetRequest(req.ID, "bob", "  wait for Monday  ", tReject); err != nil {
		t.Fatalf("RejectResetRequest: %v", err)
	}
	if _, err := mgr.ApproveResetRequest(req.ID, "bob", tReject); !errors.Is(err, keys.ErrRequestClosed) {
		t.Fatalf("approve rejected err = %v, want ErrRequestClosed", err)
	}

	list, err := mgr.ListResetRequests("rejected", tReject)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Status != "rejected" || list[0].Reason != "wait for Monday" ||
		list[0].DecidedBy != "bob" || list[0].DecidedAt == nil || !list[0].DecidedAt.Equal(tReject) {
		t.Fatalf("rejected list = %+v", list)
	}

	latest, err := mgr.LatestResetRequests(ki.ID, tReject)
	if err != nil {
		t.Fatal(err)
	}
	got := latest[traffic.ResetScopeID(traffic.ResetScopeModel, "claude-opus-5-5")]
	if got.Status != "rejected" || got.Reason != "wait for Monday" {
		t.Errorf("LatestResetRequests = %+v", got)
	}
}

func TestPendingRequestCountExcludesExpired(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr := keys.NewManager(d, "")
	if err := mgr.SetGlobalSelfResets(0); err != nil {
		t.Fatal(err)
	}
	kDaily, err := mgr.CreateKeyWithOptions("daily-key", keys.CreateKeyOptions{
		QuotaMode:   "key",
		QuotaLimit:  100,
		QuotaPeriod: "daily",
	})
	if err != nil {
		t.Fatal(err)
	}
	kWeekly, err := mgr.CreateKeyWithOptions("weekly-key", keys.CreateKeyOptions{
		QuotaMode:   "key",
		QuotaLimit:  100,
		QuotaPeriod: "weekly",
	})
	if err != nil {
		t.Fatal(err)
	}

	day1 := tsUTC("2026-12-02T10:00:00Z") // daily ends 2026-12-03 00:00Z; weekly ends 2026-12-07 00:00Z
	insertTrafficAt(t, d, kDaily.ID, "p/a", 100, tsUTC("2026-12-02T09:00:00Z"))
	insertTrafficAt(t, d, kWeekly.ID, "p/a", 100, tsUTC("2026-12-02T09:00:00Z"))

	if _, err := mgr.CreateResetRequest(kDaily.ID, "key", "", "d", day1); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.CreateResetRequest(kWeekly.ID, "key", "", "w", day1); err != nil {
		t.Fatal(err)
	}

	if n, err := mgr.PendingRequestCount(day1); err != nil || n != 2 {
		t.Fatalf("day1 PendingRequestCount = %d, err=%v, want 2", n, err)
	}

	day2 := tsUTC("2026-12-03T10:00:00Z") // daily expired, weekly still active
	if n, err := mgr.PendingRequestCount(day2); err != nil || n != 1 {
		t.Fatalf("day2 PendingRequestCount = %d, err=%v, want 1", n, err)
	}

	pendingList, err := mgr.ListResetRequests("pending", day2)
	if err != nil {
		t.Fatal(err)
	}
	if len(pendingList) != 1 || pendingList[0].KeyID != kWeekly.ID || pendingList[0].KeyName != "weekly-key" {
		t.Fatalf("pendingList = %+v", pendingList)
	}

	// LatestResetRequests on kDaily at day2 should not return the expired request.
	latestDaily, err := mgr.LatestResetRequests(kDaily.ID, day2)
	if err != nil {
		t.Fatal(err)
	}
	if len(latestDaily) != 0 {
		t.Errorf("expected no current-window request for expired daily key, got %+v", latestDaily)
	}
}

func TestDeletedKeyRequestHiddenAndClosed(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr, ki := setupModelQuotaKey(t, d, "temp-key", 1000, "weekly")
	now := tsUTC("2026-12-02T11:00:00Z")
	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 1000, tsUTC("2026-12-02T10:00:00Z"))

	req, err := mgr.CreateResetRequest(ki.ID, "model", "claude-opus-5-5", "bye", now)
	if err != nil {
		t.Fatal(err)
	}

	if err := mgr.DeleteKey(ki.ID); err != nil {
		t.Fatalf("DeleteKey: %v", err)
	}

	list, err := mgr.ListResetRequests("", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("expected deleted key request to be hidden, got %+v", list)
	}
	if n, err := mgr.PendingRequestCount(now); err != nil || n != 0 {
		t.Fatalf("PendingRequestCount = %d, err=%v, want 0", n, err)
	}
	if _, err := mgr.ApproveResetRequest(req.ID, "alice", now); !errors.Is(err, keys.ErrRequestClosed) {
		t.Fatalf("approve deleted key request err = %v, want ErrRequestClosed", err)
	}
	if err := mgr.RejectResetRequest(req.ID, "alice", "no", now); !errors.Is(err, keys.ErrRequestClosed) {
		t.Fatalf("reject deleted key request err = %v, want ErrRequestClosed", err)
	}
}

func TestDirectResetClosesPendingRequest(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer d.Close()

	mgr, ki := setupModelQuotaKey(t, d, "dev", 1000, "weekly")
	tCreate := tsUTC("2026-12-02T11:00:00Z")
	insertTrafficAt(t, d, ki.ID, "Claude-Opus-5-5", 1000, tsUTC("2026-12-02T10:00:00Z"))

	req, err := mgr.CreateResetRequest(ki.ID, "model", "Claude-Opus-5-5", "urgent", tCreate)
	if err != nil {
		t.Fatal(err)
	}

	tReset := tsUTC("2026-12-02T12:00:00Z")
	resets, err := mgr.ResetQuota(ki.ID, "model", "Claude-Opus-5-5", "admin-bob", "direct reset", tReset)
	if err != nil {
		t.Fatalf("ResetQuota: %v", err)
	}
	if len(resets) != 1 || resets[0].RequestID == nil || *resets[0].RequestID != req.ID || resets[0].ResetBy != "admin-bob" {
		t.Fatalf("resets = %+v, want 1 reset linked to req.ID=%d", resets, req.ID)
	}

	storedResets, err := mgr.ListQuotaResets(ki.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(storedResets) != 1 || storedResets[0].RequestID == nil || *storedResets[0].RequestID != req.ID {
		t.Fatalf("ListQuotaResets = %+v, want 1 reset with RequestID=%d", storedResets, req.ID)
	}

	list, err := mgr.ListResetRequests("", tReset)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Status != "approved" || list[0].DecidedBy != "admin-bob" ||
		list[0].DecidedAt == nil || !list[0].DecidedAt.Equal(tReset) {
		t.Fatalf("request after direct reset = %+v, want approved by admin-bob", list)
	}

	if n, err := mgr.PendingRequestCount(tReset); err != nil || n != 0 {
		t.Fatalf("PendingRequestCount = %d, err=%v, want 0", n, err)
	}

	if _, err := mgr.ApproveResetRequest(req.ID, "admin-alice", tReset); !errors.Is(err, keys.ErrRequestClosed) {
		t.Fatalf("later ApproveResetRequest err = %v, want ErrRequestClosed", err)
	}
	if after, err := mgr.ListQuotaResets(ki.ID, 10); err != nil || len(after) != 1 {
		t.Fatalf("expected 1 reset after closed approve, got %+v, err=%v", after, err)
	}
}
