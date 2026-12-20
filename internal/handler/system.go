package handler

import "net/http"

// SDKStatus returns the embedded CLIProxyAPI SDK version and cached GitHub release status.
func (h *Handler) SDKStatus(w http.ResponseWriter, r *http.Request) {
	if requireAdmin(w, r) == nil {
		return
	}
	jsonResponse(w, http.StatusOK, h.sdk.Status())
}
