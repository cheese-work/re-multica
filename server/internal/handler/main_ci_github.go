package handler

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
)

const mainCIRepo = "cheese-work/re-multica"
const mainCIPath = ".github/workflows/ci.yml"
const mainCIAPI = "/repos/" + mainCIRepo + "/actions"
const mainCIWeb = "https://github.com/" + mainCIRepo

const mainCIGateBackend = "backend"
const mainCIGateFrontend = "frontend"

type mainCIRun struct {
	ID         int64     `json:"id"`
	Number     int64     `json:"run_number"`
	Attempt    int       `json:"run_attempt"`
	Event      string    `json:"event"`
	Path       string    `json:"path"`
	Branch     string    `json:"head_branch"`
	Head       string    `json:"head_sha"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func (r mainCIRun) url() string {
	return fmt.Sprintf("%s/actions/runs/%d/attempts/%d", mainCIWeb, r.ID, r.Attempt)
}

func (r mainCIRun) mainPush() bool {
	return r.ID > 0 && r.Attempt > 0 && r.Event == "push" && r.Path == mainCIPath &&
		r.Branch == "main" && r.Status == "completed" && deploySHARe.MatchString(r.Head) &&
		(r.Conclusion == "success" || mainCIFailed(r.Conclusion))
}

type mainCIJob struct {
	ID         int64  `json:"id"`
	RunID      int64  `json:"run_id"`
	Attempt    int    `json:"run_attempt"`
	Name       string `json:"name"`
	Head       string `json:"head_sha"`
	Conclusion string `json:"conclusion"`
}

func mainCIFailed(conclusion string) bool {
	return conclusion == "failure" || conclusion == "timed_out" || conclusion == "startup_failure"
}

type mainCIGitHub struct {
	get  func(context.Context, string, any) error
	logs func(context.Context, int64) ([]byte, error)
}

func newMainCIGitHub(client *ghsnapshot.Client, installationID int64) mainCIGitHub {
	return mainCIGitHub{
		get: func(ctx context.Context, path string, dest any) error {
			return client.GetFreshJSON(ctx, installationID, path, dest)
		},
		logs: func(ctx context.Context, jobID int64) ([]byte, error) {
			return client.GetActionsJobLog(ctx, installationID, mainCIRepo, jobID)
		},
	}
}

func (g mainCIGitHub) attemptJobs(ctx context.Context, run mainCIRun, attempt int) ([]mainCIJob, error) {
	var jobs []mainCIJob
	for page := 1; ; page++ {
		var result struct {
			Jobs  []mainCIJob `json:"jobs"`
			Total int         `json:"total_count"`
		}
		path := fmt.Sprintf("%s/runs/%d/attempts/%d/jobs?per_page=100&page=%d", mainCIAPI, run.ID, attempt, page)
		if err := g.get(ctx, path, &result); err != nil {
			return nil, err
		}
		for _, job := range result.Jobs {
			if job.ID <= 0 || job.RunID != run.ID || job.Attempt != attempt || job.Head != run.Head {
				return nil, fmt.Errorf("CI job does not match run %d attempt %d", run.ID, attempt)
			}
		}
		jobs = append(jobs, result.Jobs...)
		if len(jobs) == result.Total {
			return jobs, nil
		}
		if len(jobs) > result.Total || len(result.Jobs) == 0 {
			return nil, fmt.Errorf("incomplete CI jobs for run %d attempt %d", run.ID, attempt)
		}
	}
}

// effectiveMainCIGates matches latestGreenMain in scripts/ci-scope.mjs. A rerun
// inherits a gate only when that gate is absent from the newer attempt.
func (g mainCIGitHub) effectiveMainCIGates(ctx context.Context, run mainCIRun) (map[string]mainCIJob, []mainCIJob, error) {
	gates := make(map[string]mainCIJob, 2)
	var jobs []mainCIJob
	for attempt := run.Attempt; attempt > 0 && len(gates) < 2; attempt-- {
		batch, err := g.attemptJobs(ctx, run, attempt)
		if err != nil {
			return nil, nil, err
		}
		jobs = append(jobs, batch...)
		for _, job := range batch {
			if job.Name == mainCIGateBackend || job.Name == mainCIGateFrontend {
				if prior, ok := gates[job.Name]; !ok {
					gates[job.Name] = job
				} else if prior.Attempt == attempt {
					return nil, nil, fmt.Errorf("multiple %s gates in run %d attempt %d", job.Name, run.ID, attempt)
				}
			}
		}
	}
	return gates, jobs, nil
}

func mainCIGreen(gates map[string]mainCIJob) bool {
	return gates[mainCIGateBackend].Conclusion == "success" && gates[mainCIGateFrontend].Conclusion == "success"
}

func (g mainCIGitHub) latestGreen(ctx context.Context, before mainCIRun) (mainCIRun, error) {
	for page := 1; page <= 10; page++ {
		var result struct {
			Runs []mainCIRun `json:"workflow_runs"`
		}
		path := fmt.Sprintf("%s/workflows/ci.yml/runs?branch=main&event=push&status=success&per_page=100&page=%d", mainCIAPI, page)
		if err := g.get(ctx, path, &result); err != nil {
			return mainCIRun{}, err
		}
		slices.SortFunc(result.Runs, func(a, b mainCIRun) int { return cmp.Compare(b.Number, a.Number) })
		for _, run := range result.Runs {
			if !run.mainPush() || run.Number <= 0 || run.Conclusion != "success" ||
				(before.Number > 0 && (run.Number >= before.Number || run.UpdatedAt.After(before.UpdatedAt))) {
				continue
			}
			gates, _, err := g.effectiveMainCIGates(ctx, run)
			if err != nil {
				return mainCIRun{}, err
			}
			if mainCIGreen(gates) {
				return run, nil
			}
		}
		if len(result.Runs) < 100 {
			break
		}
	}
	return mainCIRun{}, nil
}

var (
	mainCILogTimestamp = regexp.MustCompile(`^\d{4}-\d\d-\d\dT[0-9:.]+Z `)
	mainCIGoFailure    = regexp.MustCompile(`^--- FAIL: (Test[A-Za-z0-9_]+(?:/[A-Za-z0-9_.,=+~:/@#()-]+)?)[[:space:]]+\(`)
	mainCIGoPackage    = regexp.MustCompile(`^FAIL[[:space:]]+(github\.com/multica-ai/multica/server/[A-Za-z0-9_./-]+)[[:space:]]`)
)

func mainCIGoFailures(log []byte, fallbackPackage string) []string {
	var tests, failures []string
	appendFailures := func(pkg string) {
		for _, test := range tests {
			fingerprint := "go:" + pkg + ":" + test
			if len(fingerprint) <= 240 {
				failures = append(failures, fingerprint)
			}
		}
		tests = tests[:0]
	}
	for line := range strings.SplitSeq(string(log), "\n") {
		line = strings.TrimSpace(mainCILogTimestamp.ReplaceAllString(line, ""))
		if match := mainCIGoFailure.FindStringSubmatch(line); match != nil {
			test := match[1]
			if n := len(tests); n > 0 && strings.HasPrefix(test, tests[n-1]+"/") {
				tests = tests[:n-1]
			}
			tests = append(tests, test)
		}
		if match := mainCIGoPackage.FindStringSubmatch(line); match != nil {
			appendFailures(match[1])
		}
	}
	if fallbackPackage != "" {
		appendFailures(fallbackPackage)
	}
	return failures
}

func mainCIPRRunPath(head string) string {
	return mainCIAPI + "/workflows/ci.yml/runs?event=pull_request&head_sha=" + url.QueryEscape(head) + "&status=completed&per_page=10"
}
