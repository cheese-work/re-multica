package ghsnapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// ErrCheckRunWriteDenied indicates GitHub denied a Check Run write (HTTP 401/403).
var ErrCheckRunWriteDenied = errors.New("github check run write denied")

type CheckRunOutput struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
}
type CheckRunRequest struct {
	Name       string          `json:"name"`
	HeadSHA    string          `json:"head_sha"`
	Status     string          `json:"status"`
	Conclusion string          `json:"conclusion,omitempty"`
	ExternalID string          `json:"external_id,omitempty"`
	Output     *CheckRunOutput `json:"output,omitempty"`
}

// CreateCheckRun posts a Check Run authenticated as installationID.
func (c *Client) CreateCheckRun(ctx context.Context, installationID int64, owner, repo string, input CheckRunRequest) error {
	bad := func(s string) bool {
		return s == "" || s == "." || s == ".." || strings.IndexFunc(s, func(r rune) bool { return r <= 0x20 || r >= 0x7f || strings.ContainsRune(`/\?#%`, r) }) >= 0
	}
	if !c.Enabled() || installationID <= 0 || bad(owner) || bad(repo) || bad(input.HeadSHA) || strings.TrimSpace(input.Name) == "" {
		return errors.New("github check run: invalid request or disabled client")
	}
	if input.Status == "" {
		input.Status = "completed"
	}
	token, err := c.installationToken(ctx, installationID)
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(input)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/repos/%s/%s/check-runs", strings.TrimRight(c.apiBase, "/"), owner, repo), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header = http.Header{"Accept": {"application/vnd.github+json"}, "Authorization": {"Bearer " + token}, "Content-Type": {"application/json"}, "X-GitHub-Api-Version": {"2022-11-28"}}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var ack struct{ ID int64 }
	switch {
	case err != nil:
		return errors.New("github check run: failed to read response")
	case isRateLimited(resp, body):
		return rateLimitFromResponse(resp, c.now())
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
		return fmt.Errorf("%w: status %d", ErrCheckRunWriteDenied, resp.StatusCode)
	case resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK:
		return fmt.Errorf("github check run: unexpected status %d", resp.StatusCode)
	case json.Unmarshal(body, &ack) != nil || ack.ID <= 0:
		return errors.New("github check run: malformed response")
	}
	return nil
}
