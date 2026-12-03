package handler

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"nineguard/internal/auth"
	"nineguard/internal/keys"
)

func requireAdminReset(w http.ResponseWriter, r *http.Request) (*auth.User, bool) {
	user := auth.UserFromContext(r.Context())
	if user == nil || user.Role != "admin" {
		jsonError(w, http.StatusForbidden, "Only administrators can reset quotas")
		return nil, false
	}
	return user, true
}

func parseResetRequestID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// ResetKeyQuota handles POST /api/v1/keys/{id}/quota-resets.
func (h *Handler) ResetKeyQuota(w http.ResponseWriter, r *http.Request) {
	user, ok := requireAdminReset(w, r)
	if !ok {
		return
	}
	if h.keys == nil {
		jsonError(w, http.StatusBadRequest, "Keys manager not available")
		return
	}
	keyID := r.PathValue("id")
	var body struct {
		Scope   string `json:"scope"`
		ModelID string `json:"model_id"`
		Note    string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	resets, err := h.keys.ResetQuota(keyID, body.Scope, body.ModelID, user.Username, body.Note, time.Now())
	if err != nil {
		switch {
		case errors.Is(err, keys.ErrNoQuotaRow):
			if _, kerr := h.keys.GetKey(keyID); kerr != nil {
				jsonError(w, http.StatusNotFound, "API key not found")
				return
			}
			jsonError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, keys.ErrNoteTooLong):
			jsonError(w, http.StatusBadRequest, err.Error())
		default:
			slog.Error("failed to reset quota", "key", keyID, "error", err)
			jsonError(w, http.StatusInternalServerError, "Failed to reset quota")
		}
		return
	}

	h.logAudit(r, user.ID, user.Username, "key.quota.reset", "key:"+keyID, "success", body.Scope)
	jsonResponse(w, http.StatusCreated, map[string]any{"resets": resets})
}

// ListKeyQuotaResets handles GET /api/v1/keys/{id}/quota-resets.
func (h *Handler) ListKeyQuotaResets(w http.ResponseWriter, r *http.Request) {
	if h.keys == nil {
		jsonError(w, http.StatusBadRequest, "Keys manager not available")
		return
	}
	keyID := r.PathValue("id")
	if _, err := h.keys.GetKey(keyID); err != nil {
		jsonError(w, http.StatusNotFound, "API key not found")
		return
	}
	resets, err := h.keys.ListQuotaResets(keyID, 100)
	if err != nil {
		slog.Error("failed to list quota resets", "key", keyID, "error", err)
		jsonError(w, http.StatusInternalServerError, "Failed to retrieve quota resets")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]any{"resets": resets})
}

// ListResetRequests handles GET /api/v1/quota-reset-requests.
func (h *Handler) ListResetRequests(w http.ResponseWriter, r *http.Request) {
	if h.keys == nil {
		jsonResponse(w, http.StatusOK, map[string]any{"requests": []keys.QuotaResetRequest{}})
		return
	}
	status := r.URL.Query().Get("status")
	reqs, err := h.keys.ListResetRequests(status, time.Now())
	if err != nil {
		slog.Error("failed to list quota reset requests", "status", status, "error", err)
		jsonError(w, http.StatusInternalServerError, "Failed to retrieve quota reset requests")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]any{"requests": reqs})
}

// ApproveResetRequest handles POST /api/v1/quota-reset-requests/{id}/approve.
func (h *Handler) ApproveResetRequest(w http.ResponseWriter, r *http.Request) {
	user, ok := requireAdminReset(w, r)
	if !ok {
		return
	}
	if h.keys == nil {
		jsonError(w, http.StatusBadRequest, "Keys manager not available")
		return
	}
	id, ok := parseResetRequestID(r)
	if !ok {
		jsonError(w, http.StatusBadRequest, "Invalid request id")
		return
	}
	reset, err := h.keys.ApproveResetRequest(id, user.Username, time.Now())
	if err != nil {
		if errors.Is(err, keys.ErrRequestClosed) {
			jsonError(w, http.StatusConflict, "Reset request is closed or expired")
			return
		}
		slog.Error("failed to approve quota reset request", "id", id, "error", err)
		jsonError(w, http.StatusInternalServerError, "Failed to approve reset request")
		return
	}
	h.logAudit(r, user.ID, user.Username, "key.quota.reset_approve", "request:"+strconv.FormatInt(id, 10), "success", reset.KeyID)
	jsonResponse(w, http.StatusOK, map[string]any{"reset": reset})
}

// RejectResetRequest handles POST /api/v1/quota-reset-requests/{id}/reject.
func (h *Handler) RejectResetRequest(w http.ResponseWriter, r *http.Request) {
	user, ok := requireAdminReset(w, r)
	if !ok {
		return
	}
	if h.keys == nil {
		jsonError(w, http.StatusBadRequest, "Keys manager not available")
		return
	}
	id, ok := parseResetRequestID(r)
	if !ok {
		jsonError(w, http.StatusBadRequest, "Invalid request id")
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			jsonError(w, http.StatusBadRequest, "Invalid request payload")
			return
		}
	}
	err := h.keys.RejectResetRequest(id, user.Username, body.Reason, time.Now())
	if err != nil {
		switch {
		case errors.Is(err, keys.ErrNoteTooLong):
			jsonError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, keys.ErrRequestClosed):
			jsonError(w, http.StatusConflict, "Reset request is closed or expired")
		default:
			slog.Error("failed to reject quota reset request", "id", id, "error", err)
			jsonError(w, http.StatusInternalServerError, "Failed to reject reset request")
		}
		return
	}
	h.logAudit(r, user.ID, user.Username, "key.quota.reset_reject", "request:"+strconv.FormatInt(id, 10), "success", "")
	jsonResponse(w, http.StatusOK, map[string]string{"status": "ok"})
}
