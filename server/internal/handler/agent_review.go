package handler

import "net/http"

// AgentReviewPassResponse is the stored PASS and the status it produced.
type AgentReviewPassResponse struct {
	HeadSHA     string   `json:"head_sha"`
	BaseSHA     string   `json:"base_sha"`
	Labels      []string `json:"labels"`
	ReviewerLab string   `json:"reviewer_lab"`
	State       string   `json:"state"`
	Description string   `json:"description"`
	Posted      bool     `json:"posted"`
}

// RecordAgentReviewPass is not implemented yet.
func (h *Handler) RecordAgentReviewPass(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotImplemented, "not implemented")
}
