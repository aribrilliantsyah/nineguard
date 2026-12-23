package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"nineguard/internal/auth"
	"nineguard/internal/keys"
)

// parseSelfResets reads quota_self_resets: absent = nil, null = follow the global setting.
func parseSelfResets(raw json.RawMessage) (*keys.SelfResetsChange, error) {
	if raw == nil {
		return nil, nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return &keys.SelfResetsChange{}, nil
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil, fmt.Errorf("quota_self_resets must be a whole number or null")
	}
	if err := keys.ValidateSelfResets(n); err != nil {
		return nil, err
	}
	return &keys.SelfResetsChange{Value: &n}, nil
}

// GetGlobalSelfResets returns the global Self-Service Reset Allowance (ADR 0018).
func (h *Handler) GetGlobalSelfResets(w http.ResponseWriter, r *http.Request) {
	if h.keys == nil {
		jsonError(w, http.StatusBadRequest, "Keys manager not available")
		return
	}
	n, err := h.keys.GlobalSelfResets()
	if err != nil {
		slog.Error("failed to read self-service resets", "error", err)
		jsonError(w, http.StatusInternalServerError, "Failed to read self-service resets")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]int{"quota_self_resets": n})
}

// SetGlobalSelfResets saves the global Self-Service Reset Allowance. Admin only.
func (h *Handler) SetGlobalSelfResets(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil || user.Role != "admin" {
		jsonError(w, http.StatusForbidden, "Only administrators can change self-service resets")
		return
	}
	if h.keys == nil {
		jsonError(w, http.StatusBadRequest, "Keys manager not available")
		return
	}
	var body struct {
		SelfResets json.RawMessage `json:"quota_self_resets"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid payload")
		return
	}
	change, err := parseSelfResets(body.SelfResets)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	if change == nil || change.Value == nil {
		jsonError(w, http.StatusBadRequest, "quota_self_resets is required")
		return
	}
	if err := h.keys.SetGlobalSelfResets(*change.Value); err != nil {
		slog.Error("failed to save self-service resets", "error", err)
		jsonError(w, http.StatusInternalServerError, "Failed to save self-service resets")
		return
	}
	h.logAudit(r, user.ID, user.Username, "quota.self_resets.set", "global", "success", fmt.Sprintf("value=%d", *change.Value))
	jsonResponse(w, http.StatusOK, map[string]int{"quota_self_resets": *change.Value})
}
