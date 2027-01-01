package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
)

const readyBillingMessage = "The job was not started because recent account payments have failed or your spending limit needs to be increased. " +
	"Please check the 'Billing & plans' section in your settings"

// The policy location is fixed so that no environment variable or argument of
// the caller can choose it. It is a variable for tests only.
var readyBillingPolicyPath = "/etc/multica/gh-ready-billing.json"

// Operators install this policy under the system configuration directory and
// verify its input list against the pinned base before enabling waivers.
type readyBillingPolicy struct {
	Repository string                     `json:"repository"`
	BaseSHA    string                     `json:"base_sha"`
	Manifest   string                     `json:"manifest"`
	Jobs       map[string]readyBillingJob `json:"jobs"`
}

type readyBillingJob struct {
	Workflow string   `json:"workflow"`
	Inputs   []string `json:"inputs"`
}

func readReadyBillingPolicy(repo, base string) *readyBillingPolicy {
	// On Windows the path would resolve against the caller's current drive.
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Stat(readyBillingPolicyPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		return nil
	}
	raw, err := os.ReadFile(readyBillingPolicyPath)
	if err != nil {
		return nil
	}
	var policy readyBillingPolicy
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&policy) != nil || decoder.Decode(new(any)) != io.EOF ||
		!strings.EqualFold(policy.Repository, repo) || !readySHA.MatchString(policy.BaseSHA) || policy.BaseSHA != base ||
		!validBillingInput(policy.Manifest) || len(policy.Jobs) == 0 {
		return nil
	}
	for name, job := range policy.Jobs {
		if strings.TrimSpace(name) == "" || !validBillingInput(job.Workflow) ||
			!strings.HasPrefix(job.Workflow, ".github/workflows/") || len(job.Inputs) == 0 {
			return nil
		}
		for _, input := range job.Inputs {
			if !validBillingInput(input) {
				return nil
			}
		}
	}
	return &policy
}

func validBillingInput(path string) bool {
	return fs.ValidPath(path) && path != "." && strings.TrimSpace(path) == path &&
		!strings.ContainsAny(path, "\\:*?[]\r\n\t\x00")
}

// Read all GitHub gates, check and run facts in one result before and after the REST reads.
const readyBillingQuery = `query($owner:String!,$name:String!,$n:Int!,$branch:String!,$manifest:String!){repository(owner:$owner,name:$name){
 nameWithOwner main:ref(qualifiedName:"refs/heads/main"){target{oid}}
 manifest:object(expression:$manifest){... on Blob{text isTruncated}}
 sameBranch:pullRequests(headRefName:$branch,first:2){totalCount nodes{number}}
 pullRequest(number:$n){` + readyFields + `
  changedFiles bases:timelineItems(last:1,itemTypes:[BASE_REF_CHANGED_EVENT,AUTOMATIC_BASE_CHANGE_SUCCEEDED_EVENT]){
   nodes{... on BaseRefChangedEvent{createdAt} ... on AutomaticBaseChangeSucceededEvent{createdAt}}}
  billing:commits(last:1){nodes{commit{oid
   checkSuites(first:100){totalCount nodes{status branch{name} matchingPullRequests(first:2){nodes{number baseRefName}}
    workflowRun{databaseId event runAttempt file{path}}}}
   statusCheckRollup{contexts(first:100){totalCount nodes{__typename
    ... on StatusContext{context state}
    ... on CheckRun{databaseId name status conclusion steps(first:1){totalCount}
     annotations(first:50){totalCount nodes{path annotationLevel message}}
     checkSuite{commit{oid} app{slug} workflowRun{databaseId}}}}}}}}}
 }}}`

type billingList[T any] struct {
	TotalCount *int
	Nodes      []T
}

func (p billingList[T]) complete() bool {
	return p.TotalCount != nil && p.Nodes != nil && *p.TotalCount == len(p.Nodes)
}

type billingSuite struct {
	Status               string
	Branch               struct{ Name string }
	MatchingPullRequests struct {
		Nodes []struct {
			Number      int
			BaseRefName string
		}
	}
	WorkflowRun *struct {
		DatabaseID int64
		Event      string
		RunAttempt int
		File       struct{ Path string }
	}
}

type billingCheck struct {
	Type                            string `json:"__typename"`
	Name, Status, Conclusion, State string
	DatabaseID                      int64
	Steps                           struct{ TotalCount *int }
	Annotations                     billingList[struct{ Path, AnnotationLevel, Message string }]
	CheckSuite                      struct {
		Commit      struct{ OID string }
		App         struct{ Slug string }
		WorkflowRun struct{ DatabaseID int64 }
	}
}

type billingEvidence struct {
	NameWithOwner string
	Main          struct{ Target struct{ OID string } }
	Manifest      struct {
		Text        string
		IsTruncated *bool
	}
	SameBranch  billingList[struct{ Number int }]
	PullRequest struct {
		readyPR
		ChangedFiles *int
		Bases        readyPage[json.RawMessage]
		Billing      readyPage[struct {
			Commit struct {
				OID               string
				CheckSuites       billingList[billingSuite]
				StatusCheckRollup struct{ Contexts billingList[billingCheck] }
			}
		}]
	}
}

func readyBillingWaiver(repo string, read func([]string) ([]byte, error), pr readyPR) bool {
	if pr.HeadRefName == "" || pr.BaseRefName != "main" {
		return false
	}
	policy := readReadyBillingPolicy(repo, pr.BaseRefOid)
	if policy == nil {
		return false
	}
	owner, name, _ := strings.Cut(repo, "/")
	readGitHub := func(result any, args ...string) bool {
		raw, err := read(append([]string{"api", "--hostname", "github.com"}, args...))
		return err == nil && json.Unmarshal(raw, result) == nil
	}
	state := func() *billingEvidence {
		var reply struct {
			Errors []json.RawMessage
			Data   struct{ Repository *billingEvidence }
		}
		if !readGitHub(&reply, "graphql", "-f", "query="+readyBillingQuery, "-f", "owner="+owner,
			"-f", "name="+name, "-F", "n="+strconv.Itoa(pr.Number), "-f", "branch="+pr.HeadRefName,
			"-f", "manifest="+policy.BaseSHA+":"+policy.Manifest) || len(reply.Errors) != 0 {
			return nil
		}
		return reply.Data.Repository
	}
	first := state()
	if first == nil || !strings.EqualFold(first.NameWithOwner, repo) || !reflect.DeepEqual(first.PullRequest.readyPR, pr) ||
		!readySHA.MatchString(first.Main.Target.OID) || first.Main.Target.OID != pr.BaseRefOid ||
		first.PullRequest.Bases.Nodes == nil || len(first.PullRequest.Bases.Nodes) != 0 ||
		!first.SameBranch.complete() || len(first.SameBranch.Nodes) != 1 || first.SameBranch.Nodes[0].Number != pr.Number ||
		first.Manifest.Text == "" || first.Manifest.IsTruncated == nil || *first.Manifest.IsTruncated ||
		len(first.PullRequest.Billing.Nodes) != 1 {
		return false
	}
	head := first.PullRequest.Billing.Nodes[0].Commit
	checks := head.StatusCheckRollup.Contexts
	if head.OID != pr.HeadRefOid || !head.CheckSuites.complete() || !checks.complete() {
		return false
	}
	runs := make(map[int64]billingSuite)
	for _, suite := range head.CheckSuites.Nodes {
		if run := suite.WorkflowRun; run != nil {
			if suite.Status != "COMPLETED" || run.DatabaseID <= 0 || runs[run.DatabaseID].WorkflowRun != nil {
				return false
			}
			runs[run.DatabaseID] = suite
		}
	}
	inputs := make(map[string]bool)
	var passed bool
	for _, check := range checks.Nodes {
		if check.Type == "StatusContext" && check.State == "SUCCESS" {
			continue
		}
		if check.Type != "CheckRun" || check.Status != "COMPLETED" {
			return false
		}
		switch check.Conclusion {
		case "SUCCESS":
			passed = true
		case "SKIPPED", "NEUTRAL":
		case "FAILURE":
			job, allowed := policy.Jobs[check.Name]
			suite := runs[check.CheckSuite.WorkflowRun.DatabaseID]
			if !allowed || !check.refusedForBilling(pr, suite, job.Workflow) {
				return false
			}
			if !billingJobUnstarted(readGitHub, repo, check, suite, pr.HeadRefOid) {
				return false
			}
			inputs[strings.ToLower(job.Workflow)] = true
			for _, input := range job.Inputs {
				inputs[strings.ToLower(input)] = true
			}
		default:
			return false
		}
	}
	if !passed || len(inputs) == 0 {
		return false
	}
	if inputs[strings.ToLower(policy.Manifest)] {
		for _, line := range strings.Split(strings.TrimSuffix(first.Manifest.Text, "\n"), "\n") {
			fields := strings.Split(line, "\t")
			if len(fields) < 2 || !validBillingInput(fields[1]) {
				return false
			}
			inputs[strings.ToLower(fields[1])] = true
		}
	}
	var diff struct {
		Files []struct {
			Filename         string
			PreviousFilename string `json:"previous_filename"`
		}
	}
	if !readGitHub(&diff, "repos/"+repo+"/compare/"+pr.BaseRefOid+"..."+pr.HeadRefOid) ||
		diff.Files == nil || first.PullRequest.ChangedFiles == nil || len(diff.Files) != *first.PullRequest.ChangedFiles {
		return false
	}
	for _, file := range diff.Files {
		if file.Filename == "" {
			return false
		}
		for _, name := range []string{file.Filename, file.PreviousFilename} {
			name = strings.ToLower(name)
			if strings.HasSuffix(name, ".gitattributes") {
				return false
			}
			for input := range inputs {
				if name == input || strings.HasPrefix(name, input+"/") {
					return false
				}
			}
		}
	}
	return reflect.DeepEqual(first, state())
}

func (c billingCheck) refusedForBilling(pr readyPR, suite billingSuite, workflow string) bool {
	if c.DatabaseID <= 0 || c.Steps.TotalCount == nil || *c.Steps.TotalCount != 0 || !c.Annotations.complete() ||
		c.CheckSuite.App.Slug != "github-actions" || c.CheckSuite.Commit.OID != pr.HeadRefOid {
		return false
	}
	failures := 0
	for _, annotation := range c.Annotations.Nodes {
		if annotation.AnnotationLevel == "FAILURE" {
			if annotation.Path != ".github" || annotation.Message != readyBillingMessage {
				return false
			}
			failures++
		}
	}
	run, prs := suite.WorkflowRun, suite.MatchingPullRequests.Nodes
	return failures == 1 && run != nil && run.Event == "pull_request" && run.File.Path == workflow && run.RunAttempt > 0 &&
		suite.Branch.Name == pr.HeadRefName && len(prs) == 1 && prs[0].Number == pr.Number && prs[0].BaseRefName == "main"
}

func billingJobUnstarted(read func(any, ...string) bool, repo string, check billingCheck, suite billingSuite, head string) bool {
	run := suite.WorkflowRun
	var reply struct {
		TotalCount *int `json:"total_count"`
		Jobs       []struct {
			ID         int64
			Name       string
			RunID      int64  `json:"run_id"`
			RunAttempt int    `json:"run_attempt"`
			HeadSHA    string `json:"head_sha"`
			Status     string
			Conclusion string
			Steps      []json.RawMessage
			RunnerID   *int64  `json:"runner_id"`
			RunnerName *string `json:"runner_name"`
		}
	}
	endpoint := fmt.Sprintf("repos/%s/actions/runs/%d/jobs?filter=latest&per_page=100", repo, run.DatabaseID)
	if !read(&reply, endpoint) || reply.TotalCount == nil || reply.Jobs == nil || *reply.TotalCount != len(reply.Jobs) {
		return false
	}
	matches := 0
	for _, job := range reply.Jobs {
		if job.Name != check.Name {
			continue
		}
		if job.ID != check.DatabaseID || job.RunID != run.DatabaseID || job.RunAttempt != run.RunAttempt || job.HeadSHA != head ||
			job.Status != "completed" || job.Conclusion != "failure" || job.Steps == nil || len(job.Steps) != 0 ||
			job.RunnerID == nil || *job.RunnerID != 0 || job.RunnerName == nil || *job.RunnerName != "" {
			return false
		}
		matches++
	}
	return matches == 1
}
