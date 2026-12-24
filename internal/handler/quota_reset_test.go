package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"nineguard/internal/auth"
	"nineguard/internal/db"
	"nineguard/internal/keys"
	"nineguard/internal/timeutil"
)

func setupQuotaResetTestKey(t *testing.T, h *Handler, d *db.DB, name string, limit int64) *keys.KeyInfo {
	t.Helper()
	if err := h.keys.SetGlobalSelfResets(0); err != nil { // these tests cover the admin flow
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT OR IGNORE INTO models (id, name, provider_id, enabled) VALUES ('Claude-Opus-5-5', 'Opus 5.5', 'p', 1)`); err != nil {
		t.Fatal(err)
	}
	ki, err := h.keys.CreateKeyWithOptions(name, keys.CreateKeyOptions{
		QuotaMode: "model",
		ModelQuotas: []keys.ModelQuota{
			{ModelID: "Claude-Opus-5-5", QuotaLimit: limit, QuotaPeriod: "weekly"},
		},
	})
	if err != nil {
		t.Fatalf("CreateKeyWithOptions: %v", err)
	}
	return ki
}

func insertHandlerTestTraffic(t *testing.T, d *db.DB, keyID, modelID string, tokens int64, at time.Time) {
	t.Helper()
	if _, err := d.Exec(
		`INSERT INTO traffic_logs (api_key_id, model, model_id, status_code, total_tokens, timestamp) VALUES (?, ?, ?, 200, ?, ?)`,
		keyID, modelID, modelID, tokens, timeutil.SQLiteTime(at.UTC()),
	); err != nil {
		t.Fatalf("insert traffic: %v", err)
	}
}

func TestQuotaResetHandlers(t *testing.T) {
	h, d := setupTestHandler(t)
	defer d.Close()

	admin := &auth.User{ID: 1, Username: "admin", Role: "admin"}
	operator := &auth.User{ID: 2, Username: "op", Role: "operator"}
	ki := setupQuotaResetTestKey(t, h, d, "dev-key", 1000)

	now := time.Now().UTC()
	insertHandlerTestTraffic(t, d, ki.ID, "Claude-Opus-5-5", 1000, now.Add(-1*time.Minute))

	// 1. Operator on POST reset -> 403 and nothing written
	reqOp := contextWithUser(
		httptest.NewRequest(http.MethodPost, "/api/v1/keys/"+ki.ID+"/quota-resets", bytes.NewReader([]byte(`{"scope":"model","model_id":"Claude-Opus-5-5"}`))),
		operator,
	)
	reqOp.SetPathValue("id", ki.ID)
	recOp := httptest.NewRecorder()
	h.ResetKeyQuota(recOp, reqOp)
	if recOp.Code != http.StatusForbidden {
		t.Fatalf("operator POST reset = %d, want 403: %s", recOp.Code, recOp.Body.String())
	}
	resetsBefore, err := h.keys.ListQuotaResets(ki.ID, 100)
	if err != nil {
		t.Fatalf("ListQuotaResets: %v", err)
	}
	if len(resetsBefore) != 0 {
		t.Fatalf("expected 0 resets after operator 403, got %d", len(resetsBefore))
	}

	// 2. Admin POST reset -> 201 with resets length 1
	reqAdmin := contextWithUser(
		httptest.NewRequest(http.MethodPost, "/api/v1/keys/"+ki.ID+"/quota-resets", bytes.NewReader([]byte(`{"scope":"model","model_id":"Claude-Opus-5-5","note":"manual reset"}`))),
		admin,
	)
	reqAdmin.SetPathValue("id", ki.ID)
	recAdmin := httptest.NewRecorder()
	h.ResetKeyQuota(recAdmin, reqAdmin)
	if recAdmin.Code != http.StatusCreated {
		t.Fatalf("admin POST reset = %d, want 201: %s", recAdmin.Code, recAdmin.Body.String())
	}
	var resetResp struct {
		Resets []keys.QuotaReset `json:"resets"`
	}
	if err := json.Unmarshal(recAdmin.Body.Bytes(), &resetResp); err != nil {
		t.Fatalf("decode resetResp: %v", err)
	}
	if len(resetResp.Resets) != 1 || resetResp.Resets[0].UsageBefore != 1000 {
		t.Fatalf("unexpected resets: %+v", resetResp.Resets)
	}

	// 3. Operator GET reset history -> 200
	reqList := contextWithUser(httptest.NewRequest(http.MethodGet, "/api/v1/keys/"+ki.ID+"/quota-resets", nil), operator)
	reqList.SetPathValue("id", ki.ID)
	recList := httptest.NewRecorder()
	h.ListKeyQuotaResets(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("operator GET resets = %d, want 200: %s", recList.Code, recList.Body.String())
	}
	var listResp struct {
		Resets []keys.QuotaReset `json:"resets"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode listResp: %v", err)
	}
	if len(listResp.Resets) != 1 {
		t.Fatalf("expected 1 reset in history, got %d", len(listResp.Resets))
	}

	// 4. Unknown row -> 400
	reqBadRow := contextWithUser(
		httptest.NewRequest(http.MethodPost, "/api/v1/keys/"+ki.ID+"/quota-resets", bytes.NewReader([]byte(`{"scope":"model","model_id":"nonexistent-model"}`))),
		admin,
	)
	reqBadRow.SetPathValue("id", ki.ID)
	recBadRow := httptest.NewRecorder()
	h.ResetKeyQuota(recBadRow, reqBadRow)
	if recBadRow.Code != http.StatusBadRequest {
		t.Fatalf("unknown row = %d, want 400: %s", recBadRow.Code, recBadRow.Body.String())
	}

	// 5. Unknown key -> 404
	reqBadKey := contextWithUser(
		httptest.NewRequest(http.MethodPost, "/api/v1/keys/no-such-key/quota-resets", bytes.NewReader([]byte(`{"scope":"all"}`))),
		admin,
	)
	reqBadKey.SetPathValue("id", "no-such-key")
	recBadKey := httptest.NewRecorder()
	h.ResetKeyQuota(recBadKey, reqBadKey)
	if recBadKey.Code != http.StatusNotFound {
		t.Fatalf("unknown key = %d, want 404: %s", recBadKey.Code, recBadKey.Body.String())
	}
}

func TestResetRequestHandlers(t *testing.T) {
	h, d := setupTestHandler(t)
	defer d.Close()

	admin := &auth.User{ID: 1, Username: "admin", Role: "admin"}
	operator := &auth.User{ID: 2, Username: "op", Role: "operator"}
	ki := setupQuotaResetTestKey(t, h, d, "portal-key", 1000)

	now := time.Now().UTC()
	insertHandlerTestTraffic(t, d, ki.ID, "Claude-Opus-5-5", 1000, now.Add(-1*time.Minute))

	pendingReq, err := h.keys.CreateResetRequest(ki.ID, "model", "Claude-Opus-5-5", "need more", now)
	if err != nil {
		t.Fatalf("CreateResetRequest: %v", err)
	}
	idStr := strconv.FormatInt(pendingReq.ID, 10)

	// 1. GET /api/v1/quotas has summary.pending_requests == 1
	reqQuotas := contextWithUser(httptest.NewRequest(http.MethodGet, "/api/v1/quotas", nil), operator)
	recQuotas := httptest.NewRecorder()
	h.GetQuotas(recQuotas, reqQuotas)
	if recQuotas.Code != http.StatusOK {
		t.Fatalf("GetQuotas = %d, want 200: %s", recQuotas.Code, recQuotas.Body.String())
	}
	var ov keys.QuotaOverview
	if err := json.Unmarshal(recQuotas.Body.Bytes(), &ov); err != nil {
		t.Fatalf("decode GetQuotas: %v", err)
	}
	if ov.Summary.PendingRequests != 1 {
		t.Fatalf("summary.pending_requests = %d, want 1", ov.Summary.PendingRequests)
	}

	// 2. Operator GET ?status=pending -> 200 and returns key_name
	reqList := contextWithUser(httptest.NewRequest(http.MethodGet, "/api/v1/quota-reset-requests?status=pending", nil), operator)
	recList := httptest.NewRecorder()
	h.ListResetRequests(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("operator GET requests = %d, want 200: %s", recList.Code, recList.Body.String())
	}
	var listResp struct {
		Requests []keys.QuotaResetRequest `json:"requests"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode listResp: %v", err)
	}
	if len(listResp.Requests) != 1 || listResp.Requests[0].KeyName != "portal-key" {
		t.Fatalf("unexpected requests list: %+v", listResp.Requests)
	}

	// 3. Operator on POST approve and reject -> 403 and nothing written
	reqOpApprove := contextWithUser(httptest.NewRequest(http.MethodPost, "/api/v1/quota-reset-requests/"+idStr+"/approve", nil), operator)
	reqOpApprove.SetPathValue("id", idStr)
	recOpApprove := httptest.NewRecorder()
	h.ApproveResetRequest(recOpApprove, reqOpApprove)
	if recOpApprove.Code != http.StatusForbidden {
		t.Fatalf("operator approve = %d, want 403", recOpApprove.Code)
	}

	reqOpReject := contextWithUser(httptest.NewRequest(http.MethodPost, "/api/v1/quota-reset-requests/"+idStr+"/reject", bytes.NewReader([]byte(`{"reason":"nope"}`))), operator)
	reqOpReject.SetPathValue("id", idStr)
	recOpReject := httptest.NewRecorder()
	h.RejectResetRequest(recOpReject, reqOpReject)
	if recOpReject.Code != http.StatusForbidden {
		t.Fatalf("operator reject = %d, want 403", recOpReject.Code)
	}
	if cnt, err := h.keys.PendingRequestCount(time.Now()); err != nil || cnt != 1 {
		t.Fatalf("pending count after operator 403 = %d (err=%v), want 1", cnt, err)
	}

	// 4. Admin approve pending -> 200
	reqApprove := contextWithUser(httptest.NewRequest(http.MethodPost, "/api/v1/quota-reset-requests/"+idStr+"/approve", nil), admin)
	reqApprove.SetPathValue("id", idStr)
	recApprove := httptest.NewRecorder()
	h.ApproveResetRequest(recApprove, reqApprove)
	if recApprove.Code != http.StatusOK {
		t.Fatalf("admin approve = %d, want 200: %s", recApprove.Code, recApprove.Body.String())
	}
	var approveResp struct {
		Reset keys.QuotaReset `json:"reset"`
	}
	if err := json.Unmarshal(recApprove.Body.Bytes(), &approveResp); err != nil {
		t.Fatalf("decode approveResp: %v", err)
	}
	if approveResp.Reset.RequestID == nil || *approveResp.Reset.RequestID != pendingReq.ID {
		t.Fatalf("unexpected approve reset: %+v", approveResp.Reset)
	}

	// 5. Approve again -> 409
	reqApprove2 := contextWithUser(httptest.NewRequest(http.MethodPost, "/api/v1/quota-reset-requests/"+idStr+"/approve", nil), admin)
	reqApprove2.SetPathValue("id", idStr)
	recApprove2 := httptest.NewRecorder()
	h.ApproveResetRequest(recApprove2, reqApprove2)
	if recApprove2.Code != http.StatusConflict {
		t.Fatalf("second approve = %d, want 409: %s", recApprove2.Code, recApprove2.Body.String())
	}

	// 6. Create another exhausted request and reject with reason -> 200
	insertHandlerTestTraffic(t, d, ki.ID, "Claude-Opus-5-5", 1000, time.Now().UTC().Add(1*time.Second))
	req2, err := h.keys.CreateResetRequest(ki.ID, "model", "Claude-Opus-5-5", "again", time.Now().UTC().Add(2*time.Second))
	if err != nil {
		t.Fatalf("CreateResetRequest 2: %v", err)
	}
	id2Str := strconv.FormatInt(req2.ID, 10)
	reqReject := contextWithUser(
		httptest.NewRequest(http.MethodPost, "/api/v1/quota-reset-requests/"+id2Str+"/reject", bytes.NewReader([]byte(`{"reason":"wait until Monday"}`))),
		admin,
	)
	reqReject.SetPathValue("id", id2Str)
	recReject := httptest.NewRecorder()
	h.RejectResetRequest(recReject, reqReject)
	if recReject.Code != http.StatusOK {
		t.Fatalf("admin reject = %d, want 200: %s", recReject.Code, recReject.Body.String())
	}
}
