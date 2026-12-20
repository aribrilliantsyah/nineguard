package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"nineguard/internal/auth"
	"nineguard/internal/keys"
)

func TestRotateKeyHandler(t *testing.T) {
	h, database := setupTestHandler(t)
	t.Cleanup(func() { _ = database.Close() })
	created, err := h.keys.CreateKeyWithOptions("RotateTarget", keys.CreateKeyOptions{})
	if err != nil {
		t.Fatalf("CreateKeyWithOptions: %v", err)
	}

	operator := &auth.User{ID: 2, Username: "op", Role: "operator"}
	admin := &auth.User{ID: 1, Username: "admin", Role: "admin"}

	// Operator -> 403, key secret unchanged
	reqOp := contextWithUser(httptest.NewRequest(http.MethodPost, "/api/v1/keys/"+created.ID+"/rotate", nil), operator)
	reqOp.SetPathValue("id", created.ID)
	recOp := httptest.NewRecorder()
	h.RotateKey(recOp, reqOp)
	if recOp.Code != http.StatusForbidden {
		t.Fatalf("operator rotate = %d, want 403: %s", recOp.Code, recOp.Body.String())
	}
	unchanged, err := h.keys.GetKey(created.ID)
	if err != nil {
		t.Fatalf("GetKey: %v", err)
	}
	if unchanged.RawKey != created.RawKey {
		t.Fatalf("operator rotate changed key secret")
	}

	// Admin with unknown id -> 404
	reqMiss := contextWithUser(httptest.NewRequest(http.MethodPost, "/api/v1/keys/nope/rotate", nil), admin)
	reqMiss.SetPathValue("id", "nope")
	recMiss := httptest.NewRecorder()
	h.RotateKey(recMiss, reqMiss)
	if recMiss.Code != http.StatusNotFound {
		t.Fatalf("unknown id rotate = %d, want 404: %s", recMiss.Code, recMiss.Body.String())
	}

	// Admin with real id -> 200, new raw_key, same id, audit logged
	reqAdmin := contextWithUser(httptest.NewRequest(http.MethodPost, "/api/v1/keys/"+created.ID+"/rotate", nil), admin)
	reqAdmin.SetPathValue("id", created.ID)
	recAdmin := httptest.NewRecorder()
	h.RotateKey(recAdmin, reqAdmin)
	if recAdmin.Code != http.StatusOK {
		t.Fatalf("admin rotate = %d, want 200: %s", recAdmin.Code, recAdmin.Body.String())
	}

	var resp keys.KeyInfo
	if err := json.Unmarshal(recAdmin.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.ID != created.ID {
		t.Errorf("resp.ID = %q, want %q", resp.ID, created.ID)
	}
	if resp.RawKey == "" || resp.RawKey == created.RawKey {
		t.Errorf("resp.RawKey = %q, want new secret different from %q", resp.RawKey, created.RawKey)
	}

	h.syslog.Close()
	var auditCount int
	err = database.QueryRow(`
		SELECT COUNT(*) FROM system_logs
		WHERE source = 'audit'
		  AND json_extract(attrs, '$.action') = 'key.rotate'
		  AND json_extract(attrs, '$.target_resource') = ?
	`, created.ID).Scan(&auditCount)
	if err != nil {
		t.Fatalf("query audit log: %v", err)
	}
	if auditCount != 1 {
		t.Errorf("auditCount = %d, want 1", auditCount)
	}
}
