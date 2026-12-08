package handler_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"nineguard/internal/auth"
	"nineguard/internal/db"
	"nineguard/internal/handler"
	"nineguard/internal/maintenance"
)

func TestPruneDatabaseGuards(t *testing.T) {
	d, err := db.InitDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	h := handler.New(nil, nil, nil, nil, nil, nil, nil, "")
	h.SetMaintenance(maintenance.NewManager(d))
	_, _ = d.Exec(`INSERT INTO system_logs (timestamp, level, source, message) VALUES ('2020-01-01 00:00:00','INFO','x','a'), (datetime('now'),'INFO','x','b')`)

	call := func(role, body string) int {
		req := httptest.NewRequest("POST", "/api/v1/database/prune", bytes.NewBufferString(body))
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: 1, Username: "u", Role: role}))
		w := httptest.NewRecorder()
		h.PruneDatabase(w, req)
		return w.Code
	}
	if c := call("operator", `{"target":"logs","all":true}`); c != http.StatusForbidden {
		t.Errorf("operator: %d", c)
	}
	if c := call("admin", `{"target":"traffic","all":true}`); c != http.StatusBadRequest {
		t.Errorf("clear all traffic must be refused: %d", c)
	}
	if c := call("admin", `{"target":"logs","all":true}`); c != http.StatusOK {
		t.Errorf("clear all logs: %d", c)
	}
	var n int
	_ = d.QueryRow("SELECT COUNT(*) FROM system_logs").Scan(&n)
	if n != 0 {
		t.Errorf("logs left: %d", n)
	}
	_, _ = d.Exec(`INSERT INTO traffic_logs (id, model, status_code) VALUES (1, 'a', 200), (2, 'a', 200);
		INSERT INTO traffic_payloads (traffic_id, request_body) VALUES (1, 'x'), (2, 'y')`)
	if c := call("admin", `{"target":"payloads"}`); c != http.StatusOK {
		t.Errorf("clear payloads: %d", c)
	}
	var p, tr int
	_ = d.QueryRow("SELECT (SELECT COUNT(*) FROM traffic_payloads), (SELECT COUNT(*) FROM traffic_logs)").Scan(&p, &tr)
	if p != 0 || tr != 2 {
		t.Errorf("payload clear must keep traffic: payloads=%d traffic=%d", p, tr)
	}
}
