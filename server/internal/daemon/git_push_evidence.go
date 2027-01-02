package daemon

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

const gitPushProxyPath = "/repo/git-push/"
const maxPushEvidenceBytes = 256 << 10

var gitPushRepoPath = regexp.MustCompile(`(?i)^/repo/git-push/(tevo-studio/[a-z0-9_.-]+)\.git/(info/refs|git-receive-pack)$`)

// Keep the credential and destination under daemon control. An agent supplies
// Git protocol bytes, and only an upstream acknowledgement can create evidence.
func (d *Daemon) gitPushProxy(w http.ResponseWriter, r *http.Request) {
	d.forwardGitPush(w, r, http.DefaultTransport)
}

func (d *Daemon) forwardGitPush(w http.ResponseWriter, r *http.Request, transport http.RoundTripper) {
	target := gitPushRepoPath.FindStringSubmatch(r.URL.Path)
	if target == nil {
		http.NotFound(w, r)
		return
	}
	discovery := r.Method == http.MethodGet && target[2] == "info/refs" && r.URL.RawQuery == "service=git-receive-pack"
	update := r.Method == http.MethodPost && target[2] == "git-receive-pack" && r.URL.RawQuery == ""
	if !discovery && !update {
		http.Error(w, "expected a Git push request", http.StatusBadRequest)
		return
	}

	user, token, ok := r.BasicAuth()
	if !ok || user != "multica" || token == "" {
		w.Header().Set("WWW-Authenticate", `Basic realm="Multica Git push"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	r.Header.Set("Authorization", "Bearer "+token)
	task, auth := d.activeRepoCheckoutTask(r)
	if auth != repoCheckoutAuthOK || d.client == nil {
		http.Error(w, "active managed Git task required", http.StatusForbidden)
		return
	}

	repo := strings.ToLower(target[1])
	repoURL := "https://github.com/" + repo
	grant, err := d.client.issueGitHubRepoTokenWithRetry(r.Context(), task, repoURL, gitCredentialRepoTokenLimits)
	if err != nil || grant == nil || !grant.Managed || grant.Token == "" ||
		!strings.EqualFold(grant.Owner+"/"+grant.Repo, repo) {
		http.Error(w, "managed Git push credential unavailable", http.StatusForbidden)
		return
	}

	body := io.Reader(r.Body)
	var updates []protocol.GitHubPush
	if update {
		contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if contentType != "application/x-git-receive-pack-request" {
			http.Error(w, "expected Git receive-pack content type", http.StatusUnsupportedMediaType)
			return
		}
		var prefix bytes.Buffer
		read := io.TeeReader(io.LimitReader(body, maxPushEvidenceBytes), &prefix)
		switch r.Header.Get("Content-Encoding") {
		case "", "identity":
			updates = readPushUpdates(read, repo)
		case "gzip":
			if compressed, err := gzip.NewReader(read); err == nil {
				updates = readPushUpdates(io.LimitReader(compressed, maxPushEvidenceBytes), repo)
				compressed.Close()
			}
		}
		body = io.MultiReader(bytes.NewReader(prefix.Bytes()), r.Body)
	}

	upstream := &url.URL{Scheme: "https", Host: "github.com", Path: "/" + repo + ".git/" + target[2], RawQuery: r.URL.RawQuery}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, upstream.String(), body)
	if err != nil {
		http.Error(w, "could not prepare managed Git push", http.StatusBadGateway)
		return
	}
	req.SetBasicAuth("x-access-token", grant.Token)
	req.ContentLength = r.ContentLength
	for _, key := range []string{"Content-Type", "Content-Encoding", "Git-Protocol", "User-Agent"} {
		if v := r.Header.Get(key); v != "" {
			req.Header.Set(key, v)
		}
	}
	client := http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		http.Error(w, "could not reach GitHub for managed Git push", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	record := update && len(updates) != 0 && task.IssueID != "" && resp.StatusCode == http.StatusOK &&
		contentType == "application/x-git-receive-pack-result"
	if !record {
		_, _ = io.Copy(w, resp.Body)
		return
	}

	// Stream progress but keep the HTTP response open until the receipt is stored.
	var prefix bytes.Buffer
	_, err = io.Copy(io.MultiWriter(w, &prefix), io.LimitReader(resp.Body, maxPushEvidenceBytes+1))
	if err == nil && prefix.Len() <= maxPushEvidenceBytes {
		if confirmed := confirmedPushUpdates(prefix.Bytes(), updates); len(confirmed) != 0 {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 8*time.Second)
			err := d.client.postJSONWithRetry(ctx, "/api/daemon/tasks/"+task.TaskID+"/github/pushes", confirmed, nil,
				[]time.Duration{250 * time.Millisecond, time.Second})
			cancel()
			if err != nil {
				d.logger.Warn("could not store managed Git push evidence", "task_id", task.TaskID, "error", err)
			}
		}
	}
	_, _ = io.Copy(w, resp.Body)
}

func readPushPacket(r io.Reader) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	size, err := strconv.ParseUint(string(header[:]), 16, 16)
	if err != nil || (size != 0 && (size < 4 || size > 65520)) {
		return nil, errors.New("invalid Git packet length")
	}
	if size == 0 {
		return nil, nil
	}
	packet := make([]byte, size-4)
	_, err = io.ReadFull(r, packet)
	return packet, err
}

func readPushUpdates(r io.Reader, repo string) []protocol.GitHubPush {
	var updates []protocol.GitHubPush
	seen := make(map[string]bool)
	for i := 0; i <= 100; i++ {
		packet, err := readPushPacket(r)
		if err != nil {
			return nil
		}
		if packet == nil {
			return updates
		}
		command, _, _ := strings.Cut(string(packet), "\x00")
		fields := strings.Fields(command)
		if len(fields) == 2 && fields[0] == "shallow" {
			continue
		}
		if len(fields) != 3 || seen[fields[2]] {
			return nil
		}
		seen[fields[2]] = true
		update := protocol.GitHubPush{Repo: repo, Ref: fields[2], Before: fields[0], Head: fields[1]}
		if update.ValidUpdate() {
			updates = append(updates, update)
		}
	}
	return nil
}

func confirmedPushUpdates(raw []byte, updates []protocol.GitHubPush) []protocol.GitHubPush {
	reader := bufio.NewReader(bytes.NewReader(raw))
	first, err := reader.Peek(5)
	if err != nil {
		return nil
	}
	// Sideband wraps the receive-pack report in channel 1 pkt-lines.
	if first[4] >= 1 && first[4] <= 3 {
		var report bytes.Buffer
		for {
			packet, err := readPushPacket(reader)
			if err != nil || (packet != nil && len(packet) == 0) {
				return nil
			}
			if packet == nil {
				break
			}
			switch packet[0] {
			case 1:
				report.Write(packet[1:])
			case 2: // Progress output.
			default:
				return nil
			}
		}
		reader.Reset(&report)
	}

	firstReport, err := readPushPacket(reader)
	if err != nil || string(firstReport) != "unpack ok\n" {
		return nil
	}
	ok := make(map[string]bool)
	for {
		packet, err := readPushPacket(reader)
		if err != nil {
			return nil
		}
		if packet == nil {
			break
		}
		// A rewritten update cannot attest the submitted ref and SHA.
		if strings.HasPrefix(string(packet), "option ") {
			return nil
		}
		if ref, found := strings.CutPrefix(strings.TrimSuffix(string(packet), "\n"), "ok "); found {
			ok[ref] = true
		}
	}
	var confirmed []protocol.GitHubPush
	for _, update := range updates {
		if ok[update.Ref] {
			confirmed = append(confirmed, update)
		}
	}
	return confirmed
}

func (d *Daemon) gitPushEvidence(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	task, auth := d.activeRepoCheckoutTask(r)
	if auth != repoCheckoutAuthOK || d.client == nil {
		http.Error(w, "active managed Git task required", http.StatusForbidden)
		return
	}
	var evidence struct {
		Recorded bool `json:"recorded"`
	}
	err := d.client.getJSON(r.Context(), "/api/daemon/tasks/"+task.TaskID+"/github/pushes?"+r.URL.Query().Encode(), &evidence)
	if err != nil {
		http.Error(w, "could not read Git push evidence", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(evidence)
}
