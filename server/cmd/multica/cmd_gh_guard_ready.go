package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/prtitle"
	"github.com/multica-ai/multica/server/internal/upstreampr"
)

const readyCommand = "gh pr ready <number> -R <owner>/<repo>"

func checkDraftCommand(call prtitle.Call, args []string) error {
	draft, _ := call.Flag("draft")
	if on, _ := strconv.ParseBool(draft); call.Command == "create" && !call.Help && !on {
		return errors.New("agents must open pull requests in draft with gh pr create --draft")
	}
	method, endpoint, _ := upstreampr.ParseAPI(args)
	parsed, err := url.Parse(endpoint)
	if endpoint == "" || err != nil {
		return nil
	}
	apiPath := path.Clean("/" + strings.ToLower(parsed.Path))
	switch {
	case method != "GET" && method != "HEAD" && (path.Base(apiPath) == "ready_for_review" || path.Base(apiPath) == "ready-for-review"):
		return fmt.Errorf("use %s for the readiness check", readyCommand)
	case method == "POST" && strings.HasSuffix(apiPath, "/pulls") && strings.Contains(apiPath, "/repos/"):
		return errors.New("open draft pull requests with gh pr create --draft")
	case apiPath == "/graphql" || apiPath == "/api/graphql" || apiPath == "/api/v3/graphql":
		fields, ok := ghGraphQLFields(args)
		query := fields["query"]
		if !ok || query == "" || strings.HasPrefix(query, "@") {
			return errors.New("write the GraphQL query inline so Multica can check the requested operation")
		}
		for _, token := range graphQLToken.FindAllString(query, -1) {
			switch token {
			case "markPullRequestReadyForReview", "ready_for_review":
				return fmt.Errorf("use %s for the readiness check", readyCommand)
			case "createPullRequest":
				return errors.New("open draft pull requests with gh pr create --draft")
			}
		}
	}
	return nil
}

func ghReadyReader(gh string, env, prefix []string) func([]string) ([]byte, error) {
	deadline := time.Now().Add(27 * time.Second)
	return func(args []string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), min(time.Until(deadline), 15*time.Second))
		defer cancel()
		cmd := exec.CommandContext(ctx, gh, append(append([]string(nil), prefix...), args...)...)
		cmd.Env = env
		return cmd.Output()
	}
}

func checkManagedGHReady(args []string, prefix ...string) error {
	if os.Getenv("MULTICA_GH_GUARD_DIR") == "" {
		return nil
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	executable, err := os.Executable()
	read := ghReadyReader(executable, nil, prefix)
	return checkGHReady(args, os.Getenv, func(readArgs []string) ([]byte, error) {
		if err != nil {
			return nil, err
		}
		return read(readArgs)
	})
}

var readyRepo = regexp.MustCompile(`^[A-Za-z0-9_-]+/[A-Za-z0-9_.-]+$`)
var readySHA = regexp.MustCompile(`^[a-f0-9]{40}$`)

// Recognize revocations by SHA prefix before requiring the full head for PASS.
var readyVerdict = regexp.MustCompile(`^(.+) reviewed (\x60[a-f0-9]{4,40}\x60|[a-f0-9]{4,40}\b)(.*)$`)
var readyReviewer = regexp.MustCompile(`^(ReviewMan|Captain Lead|DevPool) \(([^)]+)\)$`)
var readyBase = regexp.MustCompile(`(?m)^Base: \x60?([a-f0-9]{40})\b`)
var readyAttribution = regexp.MustCompile(`Reviewer: ([^\n(·]+) \(([^\n)]+)\) · Author: ([^\n(·]+) \(([^\n)]+)\)`)
var readyLab = regexp.MustCompile(`(?i)\b(?:OpenAI|Anthropic|Google)\b`)
var readyCleanSession = regexp.MustCompile(`(?im)(?:^| · )same lab, clean session\b`)

const readyFields = `number isDraft state headRefOid baseRefOid headRefName baseRefName mergeable
 author{login __typename} headRepository{nameWithOwner}
 labels(first:100){pageInfo{hasNextPage} nodes{name}}
 reviewThreads(first:100){pageInfo{hasNextPage} nodes{isResolved}}
 comments(last:100){nodes{author{login __typename} body createdAt}}
 timelineItems(last:1,itemTypes:[CONVERT_TO_DRAFT_EVENT]){nodes{... on ConvertToDraftEvent{createdAt}}}
 commits(first:100){pageInfo{hasNextPage} nodes{commit{author{name}}}}
 head:commits(last:1){nodes{commit{oid statusCheckRollup{state}}}}`

const readyQuery = `query($owner:String!,$name:String!,$n:Int!){repository(owner:$owner,name:$name){
 nameWithOwner pullRequest(number:$n){` + readyFields + `}}}`

var errReadyCI = errors.New("Multica requires green CI on the current head")

type readyPage[T any] struct {
	PageInfo struct{ HasNextPage *bool }
	Nodes    []T
}

func (p readyPage[T]) complete() bool {
	return p.PageInfo.HasNextPage != nil && !*p.PageInfo.HasNextPage && p.Nodes != nil
}

type readyComment struct {
	Author struct {
		Login    string
		Typename string `json:"__typename"`
	}
	Body      string
	CreatedAt time.Time
}

type readyPR struct {
	Author struct {
		Login    string
		Typename string `json:"__typename"`
	}
	HeadRepository                struct{ NameWithOwner string }
	Number                        int
	IsDraft                       bool
	State, HeadRefOid, BaseRefOid string
	HeadRefName, BaseRefName      string
	Mergeable                     string
	Labels                        readyPage[struct{ Name string }]
	ReviewThreads                 readyPage[struct{ IsResolved *bool }]
	Comments                      readyPage[readyComment]
	TimelineItems                 readyPage[struct{ CreatedAt time.Time }]
	Commits                       readyPage[struct {
		Commit struct{ Author struct{ Name string } }
	}]
	Head readyPage[struct {
		Commit struct {
			OID               string
			StatusCheckRollup struct{ State string }
		}
	}]
}

func checkGHReady(args []string, getenv func(string) string, read func([]string) ([]byte, error)) error {
	return checkGHReadyWithPolicy(args, getenv, read, readReadyBillingPolicy)
}

func checkGHReadyWithPolicy(args []string, getenv func(string) string, read func([]string) ([]byte, error), loadPolicy func(string, string, string) *readyBillingPolicy) error {
	return checkGHReadyWithEvidence(args, getenv, read, loadPolicy, func(repo string, pr readyPR, author, lab string) bool {
		return readReadyPushEvidence(getenv, repo, pr, author, lab)
	})
}

func checkGHReadyWithEvidence(args []string, getenv func(string) string, read func([]string) ([]byte, error), loadPolicy func(string, string, string) *readyBillingPolicy, pushed func(string, readyPR, string, string) bool) error {
	call, err := prtitle.ParseGH(args)
	if call.Command != "ready" || call.Help {
		return nil
	}
	undo, _ := call.Flag("undo")
	if on, _ := strconv.ParseBool(undo); on && err == nil {
		return nil
	}
	repo, _ := call.Flag("repo")
	number := 0
	if len(call.Args) == 1 {
		number, _ = strconv.Atoi(call.Args[0])
	}
	host := ghDefaultHost(getenv)
	if err != nil || number <= 0 || call.Args[0] != strconv.Itoa(number) || !readyRepo.MatchString(repo) ||
		(host != "" && !strings.EqualFold(host, "github.com")) {
		return fmt.Errorf("Multica could not identify the pull request to check. Use %s", readyCommand)
	}
	owner, name, _ := strings.Cut(repo, "/")
	raw, err := read([]string{"api", "graphql", "--hostname", "github.com", "-f", "query=" + readyQuery,
		"-f", "owner=" + owner, "-f", "name=" + name, "-F", "n=" + strconv.Itoa(number)})
	var response struct {
		Errors []json.RawMessage
		Data   struct {
			Repository struct {
				NameWithOwner string
				PullRequest   readyPR
			}
		}
	}
	result := &response.Data.Repository
	if err != nil || json.Unmarshal(raw, &response) != nil || len(response.Errors) != 0 ||
		!strings.EqualFold(result.NameWithOwner, repo) || result.PullRequest.Number != number {
		return errors.New("Multica could not read readiness evidence from GitHub")
	}
	pr := result.PullRequest
	if pr.HeadRefName == "" || pr.BaseRefName == "" {
		return errors.New("Multica could not read pull request branches from GitHub")
	}
	if strings.HasPrefix(strings.ToLower(pr.HeadRefName), "release/") {
		return errors.New("a human must mark a release pull request ready in GitHub")
	}
	err = pr.readiness()
	waiverCandidate := err == errReadyCI && len(pr.Head.Nodes) == 1 &&
		pr.Head.Nodes[0].Commit.OID == pr.HeadRefOid && pr.Head.Nodes[0].Commit.StatusCheckRollup.State == "FAILURE"
	if err != nil && !waiverCandidate {
		return err
	}
	author, lab := pr.passAuthor()
	if author == "" {
		if err != nil {
			return err
		}
		return errors.New("Multica requires a current cross-lab PASS or a same-lab clean-session PASS on this head and base")
	}
	if ownershipErr := pr.checkPush(repo, author, lab, pushed); ownershipErr != nil {
		return ownershipErr
	}
	if waiverCandidate && readyBillingWaiver(repo, read, pr, loadPolicy) {
		return nil
	}
	return err
}

var errReadyPush = errors.New("Multica could not verify that the current pull request head was pushed by a run for this issue")

func (p readyPR) checkPush(repo, author, lab string, pushed func(string, readyPR, string, string) bool) error {
	if strings.HasPrefix(strings.ToLower(repo), "tevo-studio/") {
		if p.Author.Typename != "Bot" || p.Author.Login == "" ||
			!strings.EqualFold(p.HeadRepository.NameWithOwner, repo) || !pushed(repo, p, author, lab) {
			return errReadyPush
		}
		return nil
	}
	for _, node := range p.Commits.Nodes {
		if node.Commit.Author.Name != author+" (Multica)" {
			return errors.New("Multica requires every commit to match the author named in the PASS")
		}
	}
	return nil
}

func readReadyPushEvidence(getenv func(string) string, repo string, pr readyPR, author, lab string) bool {
	port, err := strconv.Atoi(getenv("MULTICA_DAEMON_PORT"))
	token := getenv("MULTICA_TOKEN")
	if err != nil || port <= 0 || port > 65535 || token == "" {
		return false
	}
	q := url.Values{
		"repo": {strings.ToLower(repo)}, "ref": {"refs/heads/" + pr.HeadRefName}, "head": {pr.HeadRefOid},
		"base": {pr.BaseRefOid}, "author": {author}, "lab": {lab},
		"bot": {strings.TrimSuffix(strings.ToLower(pr.Author.Login), "[bot]")},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("http://127.0.0.1:%d/repo/git-push-evidence?%s", port, q.Encode()), nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var evidence struct {
		Recorded bool
	}
	return resp.StatusCode == http.StatusOK &&
		json.NewDecoder(io.LimitReader(resp.Body, 1024)).Decode(&evidence) == nil && evidence.Recorded
}

func (p readyPR) readiness() error {
	if p.State != "OPEN" || !p.IsDraft || !readySHA.MatchString(p.HeadRefOid) || !readySHA.MatchString(p.BaseRefOid) {
		return errors.New("Multica requires an open draft with a readable head and base")
	}
	if p.Mergeable != "MERGEABLE" || !p.Labels.complete() || !p.ReviewThreads.complete() {
		return errors.New("Multica requires a conflict-free PR and a complete list of labels and review threads")
	}
	for _, label := range p.Labels.Nodes {
		if label.Name == "" || strings.EqualFold(label.Name, "hold") {
			return errors.New("Multica requires readable labels and no hold label")
		}
	}
	for _, thread := range p.ReviewThreads.Nodes {
		if thread.IsResolved == nil || !*thread.IsResolved {
			return errors.New("Multica requires all review threads to be resolved")
		}
	}
	if !p.Commits.complete() || len(p.Commits.Nodes) == 0 {
		return errors.New("Multica requires the complete pull request commit list")
	}
	if len(p.Head.Nodes) != 1 || p.Head.Nodes[0].Commit.OID != p.HeadRefOid ||
		p.Head.Nodes[0].Commit.StatusCheckRollup.State != "SUCCESS" {
		return errReadyCI
	}
	return nil
}

func (p readyPR) passAuthor() (string, string) {
	if p.TimelineItems.Nodes == nil {
		return "", ""
	}
	for i := len(p.Comments.Nodes) - 1; i >= 0; i-- {
		comment := p.Comments.Nodes[i]
		login := comment.Author.Login
		if !(login == "congvc-dev" && comment.Author.Typename == "User" ||
			login == "re-cheese-dev" && comment.Author.Typename == "Bot") {
			continue
		}
		header, body, _ := strings.Cut(comment.Body, "\n")
		verdict := readyVerdict.FindStringSubmatch(strings.TrimSpace(header))
		if verdict == nil || !strings.HasPrefix(p.HeadRefOid, strings.Trim(verdict[2], "`")) {
			continue
		}
		reviewer := readyReviewer.FindStringSubmatch(verdict[1])
		base := readyBase.FindAllStringSubmatch(body, 2)
		if verdict[2] != p.HeadRefOid || strings.TrimSpace(verdict[3]) != ": PASS" || reviewer == nil ||
			len(base) != 1 || base[0][1] != p.BaseRefOid || comment.CreatedAt.IsZero() {
			return "", ""
		}
		for _, event := range p.TimelineItems.Nodes {
			if event.CreatedAt.IsZero() || !comment.CreatedAt.After(event.CreatedAt) {
				return "", ""
			}
		}
		attribution := readyAttribution.FindStringSubmatch(body)
		app, _, _ := strings.Cut(reviewer[2], " ")
		if app == "agy" {
			app = "antigravity"
		}
		if attribution == nil || strings.TrimSpace(attribution[1]) != reviewer[1] || strings.TrimSpace(attribution[3]) == reviewer[1] {
			return "", ""
		}
		reviewerLabs, authorLabs := readyLab.FindAllString(attribution[2], 2), readyLab.FindAllString(attribution[4], 2)
		if len(reviewerLabs) != 1 || len(authorLabs) != 1 || agentreview.LabForProvider(app) != strings.ToLower(reviewerLabs[0]) ||
			(strings.EqualFold(reviewerLabs[0], authorLabs[0]) && !readyCleanSession.MatchString(body)) {
			return "", ""
		}
		return strings.TrimSpace(attribution[3]), strings.ToLower(authorLabs[0])
	}
	return "", ""
}
