package ghsnapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ErrCheckRunWriteDenied indicates GitHub denied a Check Run API call (401/403).
var ErrCheckRunWriteDenied = errors.New("github check run write denied")

type CheckRunOutput struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
}
type CheckRunRequest struct {
	ID         int64           `json:"id,omitempty"`
	Name       string          `json:"name"`
	HeadSHA    string          `json:"head_sha,omitempty"`
	Status     string          `json:"status"`
	Conclusion string          `json:"conclusion,omitempty"`
	ExternalID string          `json:"external_id,omitempty"`
	Output     *CheckRunOutput `json:"output,omitempty"`
}
type PullRequestHead struct{ Title, HeadSHA, State string }

func badSeg(s string) bool {
	return s == "" || s == "." || s == ".." || strings.IndexFunc(s, func(r rune) bool { return r <= 0x20 || r >= 0x7f || strings.ContainsRune(`/\?#%`, r) }) >= 0
}
func (c *Client) GetPullRequestHead(ctx context.Context, installationID int64, owner, repo string, number int32) (PullRequestHead, error) {
	if !c.Enabled() || installationID <= 0 || number <= 0 || badSeg(owner) || badSeg(repo) {
		return PullRequestHead{}, errors.New("github pull request: invalid request or disabled client")
	}
	raw, err := c.restGet(ctx, installationID, fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, repo, number))
	if err != nil {
		return PullRequestHead{}, err
	}
	var pr struct {
		Title, State string
		Head         struct{ SHA string }
	}
	if json.Unmarshal(raw, &pr) != nil || strings.TrimSpace(pr.Head.SHA) == "" || strings.TrimSpace(pr.State) == "" {
		return PullRequestHead{}, errors.New("github pull request: malformed response")
	}
	return PullRequestHead{pr.Title, pr.Head.SHA, pr.State}, nil
}
func (c *Client) UpsertCheckRun(ctx context.Context, installationID int64, owner, repo string, input CheckRunRequest) (bool, error) {
	if !c.Enabled() || installationID <= 0 || badSeg(owner) || badSeg(repo) || badSeg(input.HeadSHA) || strings.TrimSpace(input.Name) == "" {
		return false, errors.New("github check run: invalid request or disabled client")
	}
	if input.Status == "" {
		input.Status = "completed"
	}
	raw, err := c.doCheckRun(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/commits/%s/check-runs?check_name=%s&filter=latest", owner, repo, input.HeadSHA, url.QueryEscape(input.Name)), installationID, nil)
	if err != nil {
		return false, err
	}
	var res struct {
		Runs []CheckRunRequest `json:"check_runs"`
	}
	if json.Unmarshal(raw, &res) != nil || res.Runs == nil {
		return false, errors.New("github check run: malformed list response")
	}
	existingID, same := int64(0), false
	for _, r := range res.Runs {
		if r.ID > existingID && r.Name == input.Name && (r.HeadSHA == "" || r.HeadSHA == input.HeadSHA) && (input.ExternalID == "" || r.ExternalID == input.ExternalID) {
			existingID = r.ID
			same = r.Status == input.Status && r.Conclusion == input.Conclusion && r.ExternalID == input.ExternalID && (input.Output == nil || (r.Output != nil && *r.Output == *input.Output))
		}
	}
	if existingID > 0 && same {
		return false, nil
	}
	method, path := http.MethodPost, fmt.Sprintf("/repos/%s/%s/check-runs", owner, repo)
	if existingID > 0 {
		method, path, input.HeadSHA = http.MethodPatch, fmt.Sprintf("/repos/%s/%s/check-runs/%d", owner, repo, existingID), ""
	}
	input.ID = 0
	_, err = c.doCheckRun(ctx, method, path, installationID, &input)
	return err == nil, err
}
func (c *Client) doCheckRun(ctx context.Context, method, path string, installationID int64, input *CheckRunRequest) ([]byte, error) {
	token, err := c.installationToken(ctx, installationID)
	if err != nil {
		return nil, err
	}
	var bodyReader io.Reader
	if input != nil {
		payload, _ := json.Marshal(input)
		bodyReader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.apiBase, "/")+path, bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header = http.Header{"Accept": {"application/vnd.github+json"}, "Authorization": {"Bearer " + token}, "Content-Type": {"application/json"}, "X-GitHub-Api-Version": {"2022-11-28"}}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var ack struct{ ID int64 }
	switch {
	case err != nil:
		return nil, errors.New("github check run: failed to read response")
	case isRateLimited(resp, body):
		return nil, rateLimitFromResponse(resp, c.now())
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
		return nil, fmt.Errorf("%w: status %d", ErrCheckRunWriteDenied, resp.StatusCode)
	case resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("github check run: unexpected status %d", resp.StatusCode)
	case input != nil && (json.Unmarshal(body, &ack) != nil || ack.ID <= 0):
		return nil, errors.New("github check run: malformed response")
	}
	return body, nil
}
