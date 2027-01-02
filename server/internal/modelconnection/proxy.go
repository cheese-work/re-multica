package modelconnection

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const maxRequest = 4 << 20

var errUnsupportedModel = errors.New("the workspace connection supports only Claude Sonnet 5.6 and Opus 5.6")
var errUnsupportedRequest = errors.New("unsupported Claude request")

// ValidateRequest returns the canonical text and local-tool request the pinned
// Claude billing profile permits.
func ValidateRequest(route string, body []byte) ([]byte, modelProfile, error) {
	var request map[string]json.RawMessage
	if json.Unmarshal(body, &request) != nil {
		return nil, modelProfile{}, errUnsupportedRequest
	}
	var model string
	if json.Unmarshal(request["model"], &model) != nil {
		return nil, modelProfile{}, errUnsupportedRequest
	}
	profile, ok := models[model]
	if !ok {
		return nil, modelProfile{}, errUnsupportedModel
	}
	for key := range request {
		switch key {
		case "model", "messages", "system", "tools", "tool_choice", "metadata", "context_management",
			"stop_sequences", "temperature", "top_k", "top_p", "max_tokens", "stream", "thinking":
		case "output_config":
			var output map[string]string
			if json.Unmarshal(request[key], &output) != nil || len(output) != 1 {
				return nil, modelProfile{}, errUnsupportedRequest
			}
			switch output["effort"] {
			case "low", "medium", "high", "xhigh", "max":
			default:
				return nil, modelProfile{}, errUnsupportedRequest
			}
		default:
			return nil, modelProfile{}, errUnsupportedRequest
		}
	}
	if route == "messages" {
		var maxTokens int64
		if json.Unmarshal(request["max_tokens"], &maxTokens) != nil || maxTokens < 1 || maxTokens > profile.outputLimit {
			return nil, modelProfile{}, errUnsupportedRequest
		}
	}
	var messages []struct {
		Content json.RawMessage
	}
	if json.Unmarshal(request["messages"], &messages) != nil || messages == nil || !textBlocks(request["system"], false) {
		return nil, modelProfile{}, errUnsupportedRequest
	}
	for _, message := range messages {
		if len(message.Content) == 0 || !textBlocks(message.Content, true) {
			return nil, modelProfile{}, errUnsupportedRequest
		}
	}
	var tools []struct {
		Type        string
		Name        string
		InputSchema map[string]json.RawMessage `json:"input_schema"`
	}
	if raw := request["tools"]; raw != nil && json.Unmarshal(raw, &tools) != nil {
		return nil, modelProfile{}, errUnsupportedRequest
	}
	for _, tool := range tools {
		if (tool.Type != "" && tool.Type != "custom") || tool.Name == "" || tool.InputSchema == nil {
			return nil, modelProfile{}, errUnsupportedRequest
		}
	}
	// Canonicalize the entire body so the validator and gateway can't
	// disagree about duplicate JSON keys or the spelling of field names.
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var canonical map[string]any
	if err := decoder.Decode(&canonical); err != nil {
		return nil, modelProfile{}, errUnsupportedRequest
	}
	// Context editing is a Claude CLI beta. The gateway receives the full
	// conversation and enforces the pinned model's standard context limit.
	delete(canonical, "context_management")
	// Eager local-tool definitions work with the gateway's standard API.
	if defs, ok := canonical["tools"].([]any); ok {
		for _, def := range defs {
			if tool, ok := def.(map[string]any); ok {
				delete(tool, "defer_loading")
			}
		}
	}
	sanitized, err := json.Marshal(canonical)
	if err != nil {
		return nil, modelProfile{}, errUnsupportedRequest
	}
	// Validate exact shapes of message/tool wrappers. Their free-form
	// text and client-local tool data stay opaque to the proxy.
	if !validWrappers(request) {
		return nil, modelProfile{}, errUnsupportedRequest
	}
	return sanitized, profile, nil
}

func validWrappers(request map[string]json.RawMessage) bool {
	for field, keys := range map[string][]string{
		"messages": {"role", "content"},
		"tools":    {"name", "type", "description", "input_schema", "cache_control", "strict", "defer_loading"},
	} {
		var entries []map[string]json.RawMessage
		if data := request[field]; data != nil && json.Unmarshal(data, &entries) != nil {
			return false
		}
		for _, entry := range entries {
			if !onlyKeys(entry, keys...) {
				return false
			}
		}
	}
	return true
}

func onlyKeys(block map[string]json.RawMessage, keys ...string) bool {
	for key := range block {
		found := false
		for _, allowed := range keys {
			found = found || key == allowed
		}
		if !found {
			return false
		}
	}
	return true
}

func textBlocks(raw json.RawMessage, allowTools bool) bool {
	if len(raw) == 0 {
		return true
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return true
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		return false
	}
	for _, block := range blocks {
		var kind string
		_ = json.Unmarshal(block["type"], &kind)
		switch kind {
		case "text":
			if onlyKeys(block, "type", "text", "cache_control") {
				continue
			}
		case "tool_use":
			if allowTools && onlyKeys(block, "type", "id", "name", "input", "cache_control") {
				continue
			}
		case "tool_result":
			if allowTools && onlyKeys(block, "type", "tool_use_id", "content", "is_error", "cache_control") &&
				textBlocks(block["content"], false) {
				continue
			}
		case "thinking", "redacted_thinking":
			if allowTools && onlyKeys(block, "type", "thinking", "signature", "data") {
				continue
			}
		}
		return false
	}
	return true
}

func (s *Service) request(ctx context.Context, method, route string, key, body []byte) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, s.upstream+"/v1/"+route, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+string(key))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Anthropic-Version", "2023-06-01")
	// Do not allow a transport retry after an upstream might have billed.
	request.GetBody = nil
	return s.client.Do(request)
}

func proxyError(w http.ResponseWriter, status int, kind, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":  "error",
		"error": map[string]string{"type": kind, "message": message},
	})
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	route := strings.TrimPrefix(r.URL.Path, ProxyPath+"/v1/")
	betaQuery := r.URL.RawQuery == "beta=true"
	if s == nil || s.upstream == "" || r.Method != http.MethodPost || (route != "messages" && route != "messages/count_tokens") ||
		(r.URL.RawQuery != "" && !betaQuery) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(token) < 24 || len(token) > 128 || len(r.Header.Values("Authorization")) != 1 || len(r.Header.Values("X-Api-Key")) != 0 {
		proxyError(w, 401, "authentication_error", "a model run token is required")
		return
	}
	digest := tokenDigest(token)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	l, err := s.active(ctx, digest)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			proxyError(w, 401, "authentication_error", "model run lease has ended")
		} else {
			proxyError(w, 503, "api_error", "model run lease is unavailable")
		}
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
	if err != nil {
		proxyError(w, 400, "invalid_request_error", "invalid Claude request body")
		return
	}
	body, profile, err := ValidateRequest(route, body)
	if err != nil {
		proxyError(w, 400, "invalid_request_error", err.Error())
		return
	}
	key, err := s.keys.Open(s.aad(l.workspace), l.credential)
	if err != nil {
		proxyError(w, 503, "api_error", "model connection credential is unavailable")
		return
	}
	defer clear(key)

	reservation := 0
	if route == "messages" {
		reservation = profile.reservation()
	}
	charge, confirmed := reservation, -1
	var sent atomic.Bool
	slot := uuid.New()
	tag, err := s.db.Exec(ctx, `
		WITH reserved AS (UPDATE model_run_budget b SET reserved_microusd=b.reserved_microusd+$2,
			busy_id=$4, busy_until=clock_timestamp()+interval '6 minutes'
		WHERE b.run_id=(SELECT l.budget_id`+activeLease+`)
		  AND reserved_microusd <= $3 AND (busy_until IS NULL OR busy_until<=clock_timestamp()) RETURNING 1
		), marked AS (UPDATE model_run_attempt SET pending=pending+1
			WHERE task_id=$5 AND claim_at=$6 AND $2>0 AND EXISTS (SELECT 1 FROM reserved))
		SELECT 1 FROM reserved`, digest, reservation, Budget-reservation, slot, l.task, l.claim)
	if err != nil {
		proxyError(w, 503, "api_error", "model run budget is unavailable")
		return
	}
	if tag.RowsAffected() != 1 {
		var spent int
		if reservation > 0 && s.db.QueryRow(ctx, `SELECT b.reserved_microusd FROM model_run_budget b
			WHERE b.run_id=(SELECT l.budget_id`+activeLease+`)
			  AND (b.busy_until IS NULL OR b.busy_until<=clock_timestamp())`, digest).Scan(&spent) == nil &&
			spent > Budget-reservation {
			proxyError(w, 429, "rate_limit_error", fmt.Sprintf("workspace_model_spend_limit: spent %d, remaining %d, required %d microusd. The per-run limit is fixed.", spent, max(0, Budget-spent), reservation))
			return
		}
		proxyError(w, 429, "rate_limit_error", "model run is busy or expired")
		return
	}
	defer func() {
		release, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		_, _ = s.db.Exec(release, `WITH released AS (UPDATE model_run_budget SET reserved_microusd=LEAST(reserved_microusd::bigint-$3, $4),
			busy_id=NULL, busy_until=NULL WHERE run_id=$1 AND busy_id=$2)
			UPDATE model_run_attempt SET pending=pending-1, requests=requests+($5::boolean)::int,
				charge_microusd=charge_microusd+NULLIF($6::bigint,-1)
			WHERE task_id=$7 AND claim_at=$8 AND $9::boolean`, l.budget, slot, reservation-charge, maxRecordedCharge,
			sent.Load(), confirmed, l.task, l.claim, reservation > 0)
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				checkCtx, stop := context.WithTimeout(ctx, 800*time.Millisecond)
				_, err := s.active(checkCtx, digest)
				stop()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-done }()

	trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) { sent.Store(info.Err == nil) }}
	response, err := s.request(httptrace.WithClientTrace(ctx, trace), http.MethodPost, route, key, body)
	if err != nil {
		proxyError(w, 502, "api_error", "model gateway is unavailable")
		return
	}
	sent.Store(true)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if reservation != 0 && gatewayRejectedBeforeDispatch(response) && ctx.Err() == nil {
			charge, confirmed = 0, 0
		}
		switch response.StatusCode {
		case 401, 403:
			proxyError(w, response.StatusCode, "authentication_error", "model gateway refused the connection")
		case 429:
			proxyError(w, 429, "rate_limit_error", "model gateway rate limit")
		case 400:
			proxyError(w, 400, "invalid_request_error", "model gateway refused the request")
		default:
			proxyError(w, 502, "api_error", "model gateway request failed")
		}
		return
	}
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if contentType != "application/json" && contentType != "text/event-stream" {
		proxyError(w, 502, "api_error", "model gateway returned an unsupported response")
		return
	}
	w.Header().Set("Content-Type", contentType)
	controller := http.NewResponseController(w)
	stream := contentType == "text/event-stream"
	measured := relayModelResponse(response.Body, stream, profile, func(chunk []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := w.Write(chunk); err != nil {
			return err
		}
		if stream {
			_ = controller.Flush()
		}
		return nil
	}, &confirmed)
	if ctx.Err() != nil {
		confirmed = -1
	}
	if reservation != 0 && ctx.Err() == nil {
		charge = measured
	}
}

// Sub2API's API-key middleware emits these exact status/code pairs before
// dispatch. Generic errors can also come from a provider, including 429 and
// 503, so keep the reservation unless the admission envelope is recognized.
func gatewayRejectedBeforeDispatch(response *http.Response) bool {
	switch response.StatusCode {
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
	default:
		return false
	}
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if contentType != "application/json" {
		return false
	}
	const maxGatewayError = 4096
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxGatewayError+1))
	if err != nil || len(raw) > maxGatewayError {
		return false
	}
	var rejection map[string]string
	if json.Unmarshal(raw, &rejection) != nil || len(rejection) != 2 || rejection["message"] == "" {
		return false
	}
	code := rejection["code"]
	if response.StatusCode == http.StatusTooManyRequests {
		return code == "API_KEY_QUOTA_EXHAUSTED" || code == "USAGE_LIMIT_EXCEEDED"
	}
	return code == "API_KEY_AUTH_OVERLOADED"
}
