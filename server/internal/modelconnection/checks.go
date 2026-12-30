package modelconnection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type ModelChecks struct {
	Sonnet   string     `json:"sonnet_check,omitempty"`
	Opus     string     `json:"opus_check,omitempty"`
	TestedAt *time.Time `json:"tested_at,omitempty"`
}

func (c ModelChecks) Passed() bool { return c.Sonnet == "passed" && c.Opus == "passed" }

func (s *Service) Test(ctx context.Context, workspace pgtype.UUID, workspaceID string) (ModelChecks, error) {
	both := func(reason string) ModelChecks { return ModelChecks{Sonnet: reason, Opus: reason} }
	if s == nil || s.upstream == "" || !s.keys.HasKey() {
		return both("server_unconfigured"), nil
	}
	var sealed []byte
	var revision int64
	var started time.Time
	err := s.db.QueryRow(ctx, `SELECT credential, revision, clock_timestamp() FROM model_connection WHERE workspace_id=$1`,
		workspace).Scan(&sealed, &revision, &started)
	if errors.Is(err, pgx.ErrNoRows) {
		return both("key_missing"), nil
	}
	if err != nil {
		return ModelChecks{}, err
	}
	key, err := s.keys.Open(s.aad(workspaceID), sealed)
	checks := both("key_unreadable")
	if err == nil {
		defer clear(key)
		checks = ModelChecks{Sonnet: s.probeModel(ctx, key, Sonnet), Opus: s.probeModel(ctx, key, Opus)}
	}
	checks.TestedAt = &started
	// Report the latest probe while preserving a passing check for the same credential on transient failures.
	tag, err := s.db.Exec(ctx, `
		UPDATE model_connection c SET
		    sonnet_check=CASE WHEN `+currentChecks+` AND c.sonnet_check='passed'
		        AND $3 IN ('rate_limited', 'gateway_unreachable') THEN c.sonnet_check ELSE $3 END,
		    opus_check=CASE WHEN `+currentChecks+` AND c.opus_check='passed'
		        AND $4 IN ('rate_limited', 'gateway_unreachable') THEN c.opus_check ELSE $4 END,
		    tested_at=$5, tested_credential_digest=sha256(c.credential)
		WHERE workspace_id=$1 AND revision=$2 AND (tested_at IS NULL OR tested_at<$5)`,
		workspace, revision, checks.Sonnet, checks.Opus, started)
	return checks, mutationResult(tag, err)
}

func (s *Service) probeModel(ctx context.Context, key []byte, model string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	body := []byte(fmt.Sprintf(`{"model":%q,"max_tokens":1,"messages":[{"role":"user","content":"Hi"}]}`, model))
	response, err := s.request(ctx, http.MethodPost, "messages", key, body)
	if err != nil {
		return "gateway_unreachable"
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusUnauthorized:
		return "key_rejected"
	case http.StatusForbidden, http.StatusNotFound:
		return "model_unavailable"
	case http.StatusPaymentRequired:
		return "quota_exhausted"
	case http.StatusTooManyRequests:
		if gatewayRejectedBeforeDispatch(response) {
			return "quota_exhausted"
		}
		return "rate_limited"
	case http.StatusOK:
		var message struct{ Type, Model string }
		if json.NewDecoder(io.LimitReader(response.Body, 65536)).Decode(&message) == nil && message.Type == "message" {
			if message.Model == model {
				return "passed"
			}
			return "model_unavailable"
		}
	}
	return "gateway_unreachable"
}
