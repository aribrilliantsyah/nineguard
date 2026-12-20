package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"nineguard/internal/auth"
	"nineguard/internal/sdkupdate"
)

func TestSDKStatus(t *testing.T) {
	h := New(nil, nil, nil, nil, nil, nil, nil, "")
	h.sdk = &sdkupdate.Checker{Disabled: true, Current: "v8.1.27"}

	t.Run("non-admin gets 403", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/system/sdk", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: 1, Username: "op", Role: "operator"}))
		w := httptest.NewRecorder()
		h.SDKStatus(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", w.Code)
		}
	})

	t.Run("admin gets 200 with sdk status", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/system/sdk", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: 1, Username: "admin", Role: "admin"}))
		w := httptest.NewRecorder()
		h.SDKStatus(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode json: %v", err)
		}
		if body["module"] != sdkupdate.ModuleBase {
			t.Errorf("module = %v, want %q", body["module"], sdkupdate.ModuleBase)
		}
		if enabled, ok := body["check_enabled"].(bool); !ok || enabled {
			t.Errorf("check_enabled = %v, want false", body["check_enabled"])
		}
		if body["current"] != "v8.1.27" {
			t.Errorf("current = %v, want v8.1.27", body["current"])
		}
	})
}
