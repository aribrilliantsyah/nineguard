package proxy_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nineguard/internal/db"
	"nineguard/internal/keys"
	"nineguard/internal/models"
	"nineguard/internal/providers"
	"nineguard/internal/proxy"
	"nineguard/internal/syslog"
	"nineguard/internal/timeutil"
	"nineguard/internal/traffic"
)

type resetReqTestEnv struct {
	p  *proxy.Proxy
	km *keys.Manager
	tm *traffic.Manager
	d  *db.DB
}

func newResetReqEnv(t *testing.T) *resetReqTestEnv {
	t.Helper()
	d, err := db.InitDB(filepath.Join(t.TempDir(), "qrr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	km := keys.NewManager(d, "")
	pm := providers.NewManager(d)
	tm := traffic.NewManager(d)
	p, err := proxy.NewProxy(models.NewManager(d), tm, km, pm, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := km.SetGlobalSelfResets(0); err != nil { // these tests cover the admin flow
		t.Fatal(err)
	}
	return &resetReqTestEnv{p: p, km: km, tm: tm, d: d}
}

func (e *resetReqTestEnv) do(t *testing.T, method, path, rawKey, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" && method == http.MethodGet {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	r.Header.Set("Authorization", "Bearer "+rawKey)
	w := httptest.NewRecorder()
	e.p.ServeHTTP(w, r)
	return w
}

func (e *resetReqTestEnv) recordTokens(t *testing.T, k *keys.KeyInfo, modelID string, tokens int) {
	t.Helper()
	ts := time.Now().UTC().Add(-10 * time.Second)
	if _, err := e.d.Exec(
		`INSERT INTO traffic_logs (timestamp, api_key, api_key_name, api_key_id, model, model_id, status_code, total_tokens, client_ip)
		 VALUES (?, ?, ?, ?, ?, ?, 200, ?, '127.0.0.1')`,
		timeutil.SQLiteTime(ts), k.Key, k.Name, k.ID, modelID, modelID, tokens,
	); err != nil {
		t.Fatalf("record traffic: %v", err)
	}
}

func TestProxyResetRequestKeyMode(t *testing.T) {
	e := newResetReqEnv(t)
	k, err := e.km.CreateKeyWithOptions("key-holder", keys.CreateKeyOptions{
		QuotaLimit:  1000,
		QuotaPeriod: "weekly",
	})
	if err != nil {
		t.Fatal(err)
	}
	e.recordTokens(t, k, "mock/a", 1000)

	// Confirm the key-mode key is blocked by quota on chat completions,
	// yet POST /v1/quota/reset-requests sits before Key Quota enforcement.
	w := e.do(t, http.MethodPost, "/v1/quota/reset-requests", k.RawKey, `{"scope":"key","note":"exhausted"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /v1/quota/reset-requests: want 201, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "decided_by") {
		t.Fatalf("response must not contain decided_by: %s", w.Body.String())
	}
	var createResp struct {
		Request struct {
			ID        int64     `json:"id"`
			Status    string    `json:"status"`
			Reason    string    `json:"reason"`
			CreatedAt time.Time `json:"created_at"`
		} `json:"request"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("decode create response: %v (%s)", err, w.Body.String())
	}
	if createResp.Request.ID == 0 || createResp.Request.Status != "pending" {
		t.Fatalf("unexpected created request: %+v", createResp.Request)
	}

	// GET /v1/quota shows request.status="pending" and reset_count=0.
	qW := e.do(t, http.MethodGet, "/v1/quota", k.RawKey, "")
	if qW.Code != http.StatusOK {
		t.Fatalf("GET /v1/quota: want 200, got %d: %s", qW.Code, qW.Body.String())
	}
	var quotaResp struct {
		KeyQuota *struct {
			Used       int64 `json:"used"`
			Remaining  int64 `json:"remaining"`
			ResetCount int   `json:"reset_count"`
			ResetTotal int   `json:"reset_total"`
			Request    *struct {
				ID     int64  `json:"id"`
				Status string `json:"status"`
			} `json:"request"`
		} `json:"key_quota"`
	}
	if err := json.Unmarshal(qW.Body.Bytes(), &quotaResp); err != nil {
		t.Fatalf("decode quota response: %v", err)
	}
	if quotaResp.KeyQuota == nil {
		t.Fatalf("expected key_quota in /v1/quota: %s", qW.Body.String())
	}
	if quotaResp.KeyQuota.ResetCount != 0 || quotaResp.KeyQuota.ResetTotal != 0 {
		t.Fatalf("want reset_count=0 reset_total=0, got %+v", quotaResp.KeyQuota)
	}
	if quotaResp.KeyQuota.Request == nil || quotaResp.KeyQuota.Request.Status != "pending" {
		t.Fatalf("want key_quota.request.status=pending, got %+v", quotaResp.KeyQuota.Request)
	}

	// Direct reset increments reset_count and reset_total to 1 and drops usage to 0.
	if _, err := e.km.ResetQuota(k.ID, "key", "", "super-secret-admin", "manual", time.Now()); err != nil {
		t.Fatalf("ResetQuota: %v", err)
	}
	qW2 := e.do(t, http.MethodGet, "/v1/quota", k.RawKey, "")
	if qW2.Code != http.StatusOK {
		t.Fatalf("GET /v1/quota after reset: %d", qW2.Code)
	}
	if strings.Contains(qW2.Body.String(), "super-secret-admin") || strings.Contains(qW2.Body.String(), "decided_by") {
		t.Fatalf("response leaked admin info: %s", qW2.Body.String())
	}
	if err := json.Unmarshal(qW2.Body.Bytes(), &quotaResp); err != nil {
		t.Fatal(err)
	}
	if quotaResp.KeyQuota.ResetCount != 1 || quotaResp.KeyQuota.ResetTotal != 1 || quotaResp.KeyQuota.Used != 0 {
		t.Fatalf("after reset want count=1 total=1 used=0, got %+v", quotaResp.KeyQuota)
	}
}

func TestProxyResetRequestModelModeAndQuotaFields(t *testing.T) {
	e := newResetReqEnv(t)
	if _, err := e.d.Exec(`INSERT INTO models (id,name,provider_id,enabled) VALUES ('mock/a','mock/a','mock',1),('mock/b','mock/b','mock',1)`); err != nil {
		t.Fatal(err)
	}
	k, err := e.km.CreateKeyWithOptions("team", keys.CreateKeyOptions{
		QuotaMode: "model",
		ModelQuotas: []keys.ModelQuota{
			{ModelID: "mock/a", QuotaLimit: 1000, QuotaPeriod: "weekly"},
			{ModelID: "mock/b", QuotaLimit: 1000, QuotaPeriod: "weekly"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.recordTokens(t, k, "mock/a", 1000)
	e.recordTokens(t, k, "mock/b", 200)

	w := e.do(t, http.MethodPost, "/v1/quota/reset-requests", k.RawKey, `{"scope":"model","model_id":"mock/a","note":"deadline"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST model reset-request: want 201, got %d: %s", w.Code, w.Body.String())
	}
	var createResp struct {
		Request struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
		} `json:"request"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &createResp); err != nil {
		t.Fatal(err)
	}
	if createResp.Request.Status != "pending" {
		t.Fatalf("want status pending, got %+v", createResp.Request)
	}

	qW := e.do(t, http.MethodGet, "/v1/quota", k.RawKey, "")
	if qW.Code != http.StatusOK {
		t.Fatalf("GET /v1/quota: %d", qW.Code)
	}
	var rawMap map[string]any
	if err := json.Unmarshal(qW.Body.Bytes(), &rawMap); err != nil {
		t.Fatal(err)
	}
	var quotaResp struct {
		ModelQuotas []struct {
			ModelID    string `json:"model_id"`
			Used       int64  `json:"used"`
			ResetCount int    `json:"reset_count"`
			ResetTotal int    `json:"reset_total"`
			Request    *struct {
				ID     int64  `json:"id"`
				Status string `json:"status"`
				Reason string `json:"reason"`
			} `json:"request"`
		} `json:"model_quotas"`
	}
	if err := json.Unmarshal(qW.Body.Bytes(), &quotaResp); err != nil {
		t.Fatal(err)
	}
	if len(quotaResp.ModelQuotas) != 2 {
		t.Fatalf("want 2 model quotas, got %d", len(quotaResp.ModelQuotas))
	}
	for _, mq := range quotaResp.ModelQuotas {
		switch mq.ModelID {
		case "mock/a":
			if mq.ResetCount != 0 || mq.Request == nil || mq.Request.Status != "pending" {
				t.Fatalf("mock/a before approve: %+v", mq)
			}
		case "mock/b":
			if mq.ResetCount != 0 || mq.Request != nil {
				t.Fatalf("mock/b should have no request and reset_count=0: %+v", mq)
			}
		}
	}

	// Admin approves the request; GET /v1/quota must never reveal admin username or decided_by.
	if _, err := e.km.ApproveResetRequest(createResp.Request.ID, "super-secret-admin", time.Now()); err != nil {
		t.Fatalf("ApproveResetRequest: %v", err)
	}
	qW2 := e.do(t, http.MethodGet, "/v1/quota", k.RawKey, "")
	if qW2.Code != http.StatusOK {
		t.Fatalf("GET /v1/quota after approve: %d", qW2.Code)
	}
	bodyStr := qW2.Body.String()
	if strings.Contains(bodyStr, "decided_by") || strings.Contains(bodyStr, "super-secret-admin") {
		t.Fatalf("response leaked decided_by or admin username: %s", bodyStr)
	}
	if err := json.Unmarshal(qW2.Body.Bytes(), &quotaResp); err != nil {
		t.Fatal(err)
	}
	for _, mq := range quotaResp.ModelQuotas {
		if mq.ModelID == "mock/a" {
			if mq.ResetCount != 1 || mq.ResetTotal != 1 || mq.Used != 0 {
				t.Fatalf("mock/a after approve: want reset_count=1 total=1 used=0, got %+v", mq)
			}
			if mq.Request == nil || mq.Request.Status != "approved" {
				t.Fatalf("mock/a request after approve: %+v", mq.Request)
			}
		}
	}

	// Direct reset bumps reset_count to 2.
	if _, err := e.km.ResetQuota(k.ID, "model", "mock/a", "super-secret-admin", "second", time.Now()); err != nil {
		t.Fatalf("ResetQuota: %v", err)
	}
	qW3 := e.do(t, http.MethodGet, "/v1/quota", k.RawKey, "")
	if err := json.Unmarshal(qW3.Body.Bytes(), &quotaResp); err != nil {
		t.Fatal(err)
	}
	for _, mq := range quotaResp.ModelQuotas {
		if mq.ModelID == "mock/a" && (mq.ResetCount != 2 || mq.ResetTotal != 2) {
			t.Fatalf("mock/a after second reset: want 2/2, got %d/%d", mq.ResetCount, mq.ResetTotal)
		}
	}
}

func TestProxyResetRequestConflictsAndValidation(t *testing.T) {
	e := newResetReqEnv(t)
	if _, err := e.d.Exec(`INSERT INTO models (id,name,provider_id,enabled) VALUES ('mock/a','mock/a','mock',1)`); err != nil {
		t.Fatal(err)
	}
	k, err := e.km.CreateKeyWithOptions("team", keys.CreateKeyOptions{
		QuotaMode: "model",
		ModelQuotas: []keys.ModelQuota{
			{ModelID: "mock/a", QuotaLimit: 1000, QuotaPeriod: "weekly"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Not exhausted -> 409 {"error":{"code":"not_exhausted",...}}
	e.recordTokens(t, k, "mock/a", 500)
	w := e.do(t, http.MethodPost, "/v1/quota/reset-requests", k.RawKey, `{"scope":"model","model_id":"mock/a"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("not exhausted: want 409, got %d: %s", w.Code, w.Body.String())
	}
	var errResp struct {
		Error struct {
			Code string `json:"code"`
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &errResp); err != nil {
		t.Fatal(err)
	}
	if errResp.Error.Code != "not_exhausted" {
		t.Fatalf("want error.code=not_exhausted, got %+v (%s)", errResp.Error, w.Body.String())
	}

	// 2. Exhaust -> first succeeds (201), duplicate -> 409 already_pending
	e.recordTokens(t, k, "mock/a", 500)
	w1 := e.do(t, http.MethodPost, "/v1/quota/reset-requests", k.RawKey, `{"scope":"model","model_id":"mock/a"}`)
	if w1.Code != http.StatusCreated {
		t.Fatalf("first exhausted request: want 201, got %d: %s", w1.Code, w1.Body.String())
	}
	var created struct {
		Request struct {
			ID int64 `json:"id"`
		} `json:"request"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	w2 := e.do(t, http.MethodPost, "/v1/quota/reset-requests", k.RawKey, `{"scope":"model","model_id":"mock/a"}`)
	if w2.Code != http.StatusConflict {
		t.Fatalf("duplicate pending: want 409, got %d: %s", w2.Code, w2.Body.String())
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &errResp); err != nil {
		t.Fatal(err)
	}
	if errResp.Error.Code != "already_pending" {
		t.Fatalf("want error.code=already_pending, got %+v", errResp.Error)
	}

	// Reject request by admin; GET /v1/quota exposes reason and status, never admin username.
	if err := e.km.RejectResetRequest(created.Request.ID, "super-secret-admin", "wait until tomorrow", time.Now()); err != nil {
		t.Fatalf("RejectResetRequest: %v", err)
	}
	qW := e.do(t, http.MethodGet, "/v1/quota", k.RawKey, "")
	if strings.Contains(qW.Body.String(), "super-secret-admin") || strings.Contains(qW.Body.String(), "decided_by") {
		t.Fatalf("GET /v1/quota leaked admin info: %s", qW.Body.String())
	}
	if !strings.Contains(qW.Body.String(), `"status":"rejected"`) || !strings.Contains(qW.Body.String(), `"reason":"wait until tomorrow"`) {
		t.Fatalf("expected rejected status and reason in /v1/quota, got %s", qW.Body.String())
	}

	// 3. Bad JSON, unknown row, note > 500 chars, oversized body (>4KB) -> 400
	cases := []struct {
		name string
		body string
	}{
		{"bad json", `{`},
		{"unknown row", `{"scope":"model","model_id":"mock/missing"}`},
		{"unknown scope", `{"scope":"all"}`},
		{"note too long", `{"scope":"model","model_id":"mock/a","note":"` + strings.Repeat("x", 501) + `"}`},
		{"body > 4KB", `{"scope":"model","model_id":"mock/a","note":"` + strings.Repeat("a", 5000) + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cw := e.do(t, http.MethodPost, "/v1/quota/reset-requests", k.RawKey, tc.body)
			if cw.Code != http.StatusBadRequest {
				t.Fatalf("%s: want 400, got %d: %s", tc.name, cw.Code, cw.Body.String())
			}
		})
	}
}

func TestProxySelfServiceReset(t *testing.T) {
	for _, mode := range []string{"key", "model"} {
		t.Run(mode, func(t *testing.T) {
			e := newResetReqEnv(t)
			if err := e.km.SetGlobalSelfResets(1); err != nil {
				t.Fatal(err)
			}
			var audits []syslog.AuditEntry
			e.p.SetAudit(func(a syslog.AuditEntry) { audits = append(audits, a) })
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"x","usage":{"total_tokens":3}}`))
			}))
			t.Cleanup(up.Close)
			if _, err := providers.NewManager(e.d).CreateProvider("Mock", up.URL, "", "mock", true, true); err != nil {
				t.Fatal(err)
			}
			opts := keys.CreateKeyOptions{QuotaMode: mode, QuotaLimit: 1000, QuotaPeriod: "weekly"}
			body, details := `{"scope":"key"}`, "key"
			if mode == "model" {
				opts = keys.CreateKeyOptions{QuotaMode: mode, ModelQuotas: []keys.ModelQuota{{ModelID: "mock/a", QuotaLimit: 1000, QuotaPeriod: "weekly"}}}
				body, details = `{"scope":"model","model_id":"mock/a"}`, "model mock/a"
			}
			k, err := e.km.CreateKeyWithOptions("self", opts)
			if err != nil {
				t.Fatal(err)
			}
			left := func() (limit, left int) {
				t.Helper()
				type row struct {
					Limit int `json:"self_resets_limit"`
					Left  int `json:"self_resets_left"`
				}
				var q struct {
					KeyQuota    *row  `json:"key_quota"`
					ModelQuotas []row `json:"model_quotas"`
				}
				w := e.do(t, http.MethodGet, "/v1/quota", k.RawKey, "")
				if err := json.Unmarshal(w.Body.Bytes(), &q); err != nil {
					t.Fatalf("%v: %s", err, w.Body.String())
				}
				if q.KeyQuota != nil {
					return q.KeyQuota.Limit, q.KeyQuota.Left
				}
				return q.ModelQuotas[0].Limit, q.ModelQuotas[0].Left
			}
			chat := func() int {
				return e.do(t, http.MethodPost, "/v1/chat/completions", k.RawKey, `{"model":"mock/a","messages":[{"role":"user","content":"hi"}]}`).Code
			}
			submit := func(wantStatus string) {
				t.Helper()
				w := e.do(t, http.MethodPost, "/v1/quota/reset-requests", k.RawKey, body)
				if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"status":"`+wantStatus+`"`) {
					t.Fatalf("submit = %d %s, want 201 %s", w.Code, w.Body.String(), wantStatus)
				}
			}

			e.recordTokens(t, k, "mock/a", 1000)
			if limit, n := left(); limit != 1 || n != 1 {
				t.Fatalf("before: limit %d left %d", limit, n)
			}
			if code := chat(); code != http.StatusTooManyRequests {
				t.Fatalf("exhausted chat = %d, want 429", code)
			}
			submit("approved")
			if code := chat(); code != http.StatusOK {
				t.Fatalf("chat after the self-service reset = %d, want 200", code)
			}
			if limit, n := left(); limit != 1 || n != 0 {
				t.Fatalf("after: limit %d left %d", limit, n)
			}
			// Exhaust again, after the reset instant.
			if _, err := e.d.Exec(`INSERT INTO traffic_logs (timestamp, api_key_id, model, model_id, status_code, total_tokens)
				VALUES (?, ?, 'mock/a', 'mock/a', 200, 1000)`, timeutil.SQLiteTime(time.Now().UTC().Add(2*time.Second)), k.ID); err != nil {
				t.Fatal(err)
			}
			submit("pending")

			if len(audits) != 1 {
				t.Fatalf("audits = %+v, want exactly one", audits)
			}
			a := audits[0]
			if a.Action != "key.quota.reset_self" || a.ActorUsername != "portal" || a.TargetResource != "key:"+k.ID ||
				a.Status != "success" || a.Details != details || a.ClientIP == "" || strings.Contains(fmt.Sprintf("%+v", a), k.RawKey) {
				t.Fatalf("audit = %+v", a)
			}
		})
	}
}

// A lifetime quota never resets, so /v1/quota must not report its far-future window end.
func TestQuotaTotalPeriodHasNoResetAt(t *testing.T) {
	e := newResetReqEnv(t)
	if _, err := e.d.Exec(`INSERT INTO models (id, name, provider_id, enabled) VALUES ('p/m', 'm', 'p', 1)`); err != nil {
		t.Fatal(err)
	}
	for name, opts := range map[string]keys.CreateKeyOptions{
		"key":   {QuotaLimit: 1000, QuotaPeriod: "total"},
		"model": {QuotaMode: "model", ModelQuotas: []keys.ModelQuota{{ModelID: "p/m", QuotaLimit: 1000, QuotaPeriod: "total"}}},
	} {
		k, err := e.km.CreateKeyWithOptions(name, opts)
		if err != nil {
			t.Fatal(err)
		}
		body := e.do(t, http.MethodGet, "/v1/quota", k.RawKey, "").Body.String()
		if !strings.Contains(body, `"period":"total"`) || strings.Contains(body, "9999-") {
			t.Errorf("%s mode: want a total quota without reset_at, got %s", name, body)
		}
	}
}
