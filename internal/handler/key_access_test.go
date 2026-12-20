package handler

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nineguard/internal/auth"
	"nineguard/internal/keys"
)

func TestKeyMutationsAdminOnly(t *testing.T) {
	h, database := setupTestHandler(t)
	t.Cleanup(func() { _ = database.Close() })

	created, err := h.keys.CreateKeyWithOptions("ExistingKey", keys.CreateKeyOptions{})
	if err != nil {
		t.Fatalf("CreateKeyWithOptions: %v", err)
	}

	operator := &auth.User{ID: 2, Username: "op", Role: "operator"}
	admin := &auth.User{ID: 1, Username: "admin", Role: "admin"}

	// 1. CreateKey
	reqOpCreate := contextWithUser(
		httptest.NewRequest(http.MethodPost, "/api/v1/keys", bytes.NewReader([]byte(`{"name":"OpCreated"}`))),
		operator,
	)
	recOpCreate := httptest.NewRecorder()
	h.CreateKey(recOpCreate, reqOpCreate)
	if recOpCreate.Code != http.StatusForbidden {
		t.Fatalf("operator CreateKey = %d, want 403", recOpCreate.Code)
	}
	allKeys, err := h.keys.ListKeys()
	if err != nil {
		t.Fatalf("ListKeys: %v", err)
	}
	for _, k := range allKeys {
		if k.Name == "OpCreated" {
			t.Fatalf("operator CreateKey persisted key %q", k.Name)
		}
	}

	reqAdminCreate := contextWithUser(
		httptest.NewRequest(http.MethodPost, "/api/v1/keys", bytes.NewReader([]byte(`{"name":"AdminCreated"}`))),
		admin,
	)
	recAdminCreate := httptest.NewRecorder()
	h.CreateKey(recAdminCreate, reqAdminCreate)
	if recAdminCreate.Code != http.StatusOK {
		t.Fatalf("admin CreateKey = %d, want 200: %s", recAdminCreate.Code, recAdminCreate.Body.String())
	}

	// 2. UpdateKey
	reqOpUpdate := contextWithUser(
		httptest.NewRequest(http.MethodPut, "/api/v1/keys/"+created.ID, bytes.NewReader([]byte(`{"name":"Hacked"}`))),
		operator,
	)
	reqOpUpdate.SetPathValue("id", created.ID)
	recOpUpdate := httptest.NewRecorder()
	h.UpdateKey(recOpUpdate, reqOpUpdate)
	if recOpUpdate.Code != http.StatusForbidden {
		t.Fatalf("operator UpdateKey = %d, want 403", recOpUpdate.Code)
	}
	afterOpUpdate, err := h.keys.GetKey(created.ID)
	if err != nil || afterOpUpdate.Name != "ExistingKey" {
		t.Fatalf("operator UpdateKey changed key: got %+v, err=%v", afterOpUpdate, err)
	}

	reqAdminUpdate := contextWithUser(
		httptest.NewRequest(http.MethodPut, "/api/v1/keys/"+created.ID, bytes.NewReader([]byte(`{"name":"RenamedByAdmin"}`))),
		admin,
	)
	reqAdminUpdate.SetPathValue("id", created.ID)
	recAdminUpdate := httptest.NewRecorder()
	h.UpdateKey(recAdminUpdate, reqAdminUpdate)
	if recAdminUpdate.Code != http.StatusOK {
		t.Fatalf("admin UpdateKey = %d, want 200: %s", recAdminUpdate.Code, recAdminUpdate.Body.String())
	}

	// 3. ToggleKey
	reqOpToggle := contextWithUser(
		httptest.NewRequest(http.MethodPost, "/api/v1/keys/"+created.ID+"/toggle", bytes.NewReader([]byte(`{"active":false}`))),
		operator,
	)
	reqOpToggle.SetPathValue("id", created.ID)
	recOpToggle := httptest.NewRecorder()
	h.ToggleKey(recOpToggle, reqOpToggle)
	if recOpToggle.Code != http.StatusForbidden {
		t.Fatalf("operator ToggleKey = %d, want 403", recOpToggle.Code)
	}
	afterOpToggle, err := h.keys.GetKey(created.ID)
	if err != nil || !afterOpToggle.IsActive {
		t.Fatalf("operator ToggleKey changed is_active: got %+v, err=%v", afterOpToggle, err)
	}

	reqAdminToggle := contextWithUser(
		httptest.NewRequest(http.MethodPost, "/api/v1/keys/"+created.ID+"/toggle", bytes.NewReader([]byte(`{"active":false}`))),
		admin,
	)
	reqAdminToggle.SetPathValue("id", created.ID)
	recAdminToggle := httptest.NewRecorder()
	h.ToggleKey(recAdminToggle, reqAdminToggle)
	if recAdminToggle.Code != http.StatusOK {
		t.Fatalf("admin ToggleKey = %d, want 200: %s", recAdminToggle.Code, recAdminToggle.Body.String())
	}

	// 4. DeleteKey
	reqOpDelete := contextWithUser(
		httptest.NewRequest(http.MethodDelete, "/api/v1/keys/"+created.ID, nil),
		operator,
	)
	reqOpDelete.SetPathValue("id", created.ID)
	recOpDelete := httptest.NewRecorder()
	h.DeleteKey(recOpDelete, reqOpDelete)
	if recOpDelete.Code != http.StatusForbidden {
		t.Fatalf("operator DeleteKey = %d, want 403", recOpDelete.Code)
	}
	if _, err := h.keys.GetKey(created.ID); err != nil {
		t.Fatalf("operator DeleteKey removed key: %v", err)
	}

	reqAdminDelete := contextWithUser(
		httptest.NewRequest(http.MethodDelete, "/api/v1/keys/"+created.ID, nil),
		admin,
	)
	reqAdminDelete.SetPathValue("id", created.ID)
	recAdminDelete := httptest.NewRecorder()
	h.DeleteKey(recAdminDelete, reqAdminDelete)
	if recAdminDelete.Code != http.StatusOK {
		t.Fatalf("admin DeleteKey = %d, want 200: %s", recAdminDelete.Code, recAdminDelete.Body.String())
	}
}

func TestRawKeyAdminOnly(t *testing.T) {
	h, database := setupTestHandler(t)
	t.Cleanup(func() { _ = database.Close() })

	created, err := h.keys.CreateKeyWithOptions("SecretKey", keys.CreateKeyOptions{})
	if err != nil {
		t.Fatalf("CreateKeyWithOptions: %v", err)
	}

	operator := &auth.User{ID: 2, Username: "op", Role: "operator"}
	admin := &auth.User{ID: 1, Username: "admin", Role: "admin"}

	check := func(name string, user *auth.User, wantRaw bool, fn func() *httptest.ResponseRecorder) {
		t.Helper()
		rec := fn()
		if rec.Code != http.StatusOK {
			t.Fatalf("%s (%s): status = %d, want 200: %s", name, user.Role, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		hasRaw := strings.Contains(body, `"raw_key"`)
		if hasRaw != wantRaw {
			t.Errorf("%s (%s): has raw_key = %v, want %v; body=%s", name, user.Role, hasRaw, wantRaw, body)
		}
		if !strings.Contains(body, `"key"`) {
			t.Errorf("%s (%s): missing masked key field", name, user.Role)
		}
	}

	for _, tc := range []struct {
		user    *auth.User
		wantRaw bool
	}{
		{operator, false},
		{admin, true},
	} {
		check("ListKeys-unpaged", tc.user, tc.wantRaw, func() *httptest.ResponseRecorder {
			req := contextWithUser(httptest.NewRequest(http.MethodGet, "/api/v1/keys", nil), tc.user)
			rec := httptest.NewRecorder()
			h.ListKeys(rec, req)
			return rec
		})
		check("ListKeys-paged", tc.user, tc.wantRaw, func() *httptest.ResponseRecorder {
			req := contextWithUser(httptest.NewRequest(http.MethodGet, "/api/v1/keys?page=1&limit=10", nil), tc.user)
			rec := httptest.NewRecorder()
			h.ListKeys(rec, req)
			return rec
		})
		check("GetKey", tc.user, tc.wantRaw, func() *httptest.ResponseRecorder {
			req := contextWithUser(httptest.NewRequest(http.MethodGet, "/api/v1/keys/"+created.ID, nil), tc.user)
			req.SetPathValue("id", created.ID)
			rec := httptest.NewRecorder()
			h.GetKey(rec, req)
			return rec
		})
	}
}
