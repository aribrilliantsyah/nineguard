package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nineguard/internal/auth"
)

func TestSelfResetAllowanceHandlers(t *testing.T) {
	h, d := setupTestHandler(t)
	defer d.Close()
	admin := &auth.User{ID: 1, Username: "admin", Role: "admin"}
	operator := &auth.User{ID: 2, Username: "op", Role: "operator"}

	call := func(fn http.HandlerFunc, user *auth.User, method, id, body string) (int, map[string]any) {
		t.Helper()
		req := contextWithUser(httptest.NewRequest(method, "/x", strings.NewReader(body)), user)
		req.SetPathValue("id", id)
		w := httptest.NewRecorder()
		fn(w, req)
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	// own reads the key back through GET /keys/{id}: float64 or nil.
	own := func(id string) any {
		t.Helper()
		code, out := call(h.GetKey, admin, http.MethodGet, id, "")
		if code != http.StatusOK {
			t.Fatalf("get key = %d %v", code, out)
		}
		v, ok := out["quota_self_resets"]
		if !ok {
			t.Fatalf("quota_self_resets missing: %v", out)
		}
		return v
	}

	code, out := call(h.CreateKey, admin, http.MethodPost, "", `{"name":"k","quota_self_resets":3}`)
	if code != http.StatusOK || out["quota_self_resets"] != 3.0 {
		t.Fatalf("create = %d %v", code, out)
	}
	id := out["id"].(string)
	if v := own(id); v != 3.0 {
		t.Fatalf("after create own = %v, want 3", v)
	}
	for _, step := range []struct {
		body string
		want any
	}{
		{`{"name":"k"}`, 3.0},
		{`{"name":"k","quota_self_resets":0}`, 0.0},
		{`{"name":"k","quota_self_resets":null}`, nil},
		{`{"name":"k","quota_self_resets":2}`, 2.0},
	} {
		if code, out := call(h.UpdateKey, admin, http.MethodPut, id, step.body); code != http.StatusOK {
			t.Fatalf("update %s = %d %v", step.body, code, out)
		}
		if v := own(id); v != step.want {
			t.Fatalf("after %s own = %v, want %v", step.body, v, step.want)
		}
	}

	global := func() any {
		t.Helper()
		_, out := call(h.GetGlobalSelfResets, operator, http.MethodGet, "", "")
		return out["quota_self_resets"]
	}
	if v := global(); v != 1.0 {
		t.Fatalf("fresh global = %v, want 1", v)
	}
	var keysBefore int
	if err := d.QueryRow(`SELECT COUNT(*) FROM api_keys`).Scan(&keysBefore); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`-1`, `101`, `1.5`, `"2"`} {
		body := `{"name":"renamed","quota_self_resets":` + bad + `}`
		for name, fn := range map[string]http.HandlerFunc{"create": h.CreateKey, "update": h.UpdateKey, "global": h.SetGlobalSelfResets} {
			if code, out := call(fn, admin, http.MethodPost, id, body); code != http.StatusBadRequest {
				t.Fatalf("%s %s = %d %v, want 400", name, bad, code, out)
			}
		}
	}
	var keysAfter int
	if err := d.QueryRow(`SELECT COUNT(*) FROM api_keys`).Scan(&keysAfter); err != nil {
		t.Fatal(err)
	}
	if keysAfter != keysBefore || own(id) != 2.0 || global() != 1.0 {
		t.Fatalf("rejected values were stored: keys %d->%d own %v global %v", keysBefore, keysAfter, own(id), global())
	}

	for _, body := range []string{`{}`, `{"quota_self_resets":null}`} {
		if code, _ := call(h.SetGlobalSelfResets, admin, http.MethodPost, "", body); code != http.StatusBadRequest {
			t.Fatalf("global %s = %d, want 400", body, code)
		}
	}
	if code, out := call(h.SetGlobalSelfResets, admin, http.MethodPost, "", `{"quota_self_resets":2}`); code != http.StatusOK || out["quota_self_resets"] != 2.0 {
		t.Fatalf("admin set = %d %v", code, out)
	}
	if code, _ := call(h.SetGlobalSelfResets, operator, http.MethodPost, "", `{"quota_self_resets":9}`); code != http.StatusForbidden {
		t.Fatalf("operator set = %d, want 403", code)
	}
	if v := global(); v != 2.0 {
		t.Fatalf("global = %v, want 2", v)
	}
}
