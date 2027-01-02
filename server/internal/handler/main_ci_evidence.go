package handler

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

type mainCIFailure struct {
	fingerprint string
	job         string
	jobID       int64
}

var mainCIVitestFailure = regexp.MustCompile(`^FAIL[[:space:]]+([A-Za-z0-9_./-]+\.(?:test|spec)\.[a-z]+)[[:space:]]+>[[:space:]]+(.+)$`)

var mainCIANSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

func mainCIFingerprints(log []byte, job string) []string {
	var fallbackPackage string
	if strings.HasPrefix(job, "backend-handler-tests (") {
		fallbackPackage = "github.com/multica-ai/multica/server/internal/handler"
	}
	results := mainCIGoFailures(log, fallbackPackage)
	for line := range strings.SplitSeq(string(log), "\n") {
		line = strings.TrimSpace(mainCIANSI.ReplaceAllString(mainCILogTimestamp.ReplaceAllString(line, ""), ""))
		match := mainCIVitestFailure.FindStringSubmatch(line)
		if match == nil || strings.IndexFunc(match[2], func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			continue
		}
		fingerprint := "vitest:" + match[1] + ":" + match[2]
		if len(fingerprint) <= 240 {
			results = append(results, fingerprint)
		}
	}
	return results
}

func (g mainCIGitHub) mainCIFailure(ctx context.Context, gates map[string]mainCIJob, jobs []mainCIJob) mainCIFailure {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var fallback mainCIFailure
	for _, gate := range []string{mainCIGateBackend, mainCIGateFrontend} {
		if !mainCIFailed(gates[gate].Conclusion) {
			continue
		}
		if fallback.fingerprint == "" {
			fallback = mainCIFailure{fingerprint: "gate:" + gate, jobID: gates[gate].ID}
		}
		for _, job := range jobs {
			if job.Name == mainCIGateBackend || job.Name == mainCIGateFrontend || !mainCIFailed(job.Conclusion) {
				continue
			}
			log, err := g.logs(ctx, job.ID)
			if err == nil {
				if fingerprints := mainCIFingerprints(log, job.Name); len(fingerprints) > 0 {
					slices.Sort(fingerprints)
					return mainCIFailure{fingerprint: fingerprints[0], job: job.Name, jobID: job.ID}
				}
			}
		}
	}
	return fallback
}

type mainCIPullRequest struct {
	Number int64 `json:"number"`
	Head   struct {
		SHA string `json:"sha"`
		Ref string `json:"ref"`
	} `json:"head"`
}

func (g mainCIGitHub) mainCIMatchingPRs(ctx context.Context, failure mainCIFailure) ([]string, bool) {
	if failure.job == "" {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, 55*time.Second)
	defer cancel()
	var pulls []mainCIPullRequest
	complete := true
	for page := 1; ; page++ {
		var batch []mainCIPullRequest
		path := fmt.Sprintf("/repos/%s/pulls?state=open&base=main&per_page=100&page=%d", mainCIRepo, page)
		if err := g.get(ctx, path, &batch); err != nil {
			complete = false
			break
		}
		pulls = append(pulls, batch...)
		if len(batch) < 100 {
			break
		}
	}
	var matches []int64
	var mu sync.Mutex
	var group sync.WaitGroup
	queue := make(chan mainCIPullRequest, len(pulls))
	for _, pr := range pulls {
		queue <- pr
	}
	close(queue)
	for range min(6, len(pulls)) {
		group.Go(func() {
			for pr := range queue {
				matched, err := g.mainCIPRMatches(ctx, pr, failure)
				mu.Lock()
				if err != nil {
					complete = false
				} else if matched {
					matches = append(matches, pr.Number)
				}
				mu.Unlock()
			}
		})
	}
	group.Wait()
	slices.Sort(matches)
	links := make([]string, 0, len(matches))
	for _, number := range matches {
		links = append(links, fmt.Sprintf("[#%d](%s/pull/%d)", number, mainCIWeb, number))
	}
	return links, complete
}

func (g mainCIGitHub) mainCIPRMatches(ctx context.Context, pr mainCIPullRequest, failure mainCIFailure) (bool, error) {
	if pr.Number <= 0 || !deploySHARe.MatchString(pr.Head.SHA) || pr.Head.Ref == "" {
		return false, nil
	}
	var result struct {
		Runs []struct {
			mainCIRun
			Pulls []struct {
				Number int64 `json:"number"`
			} `json:"pull_requests"`
		} `json:"workflow_runs"`
	}
	if err := g.get(ctx, mainCIPRRunPath(pr.Head.SHA), &result); err != nil {
		return false, err
	}
	for _, checked := range result.Runs {
		run := checked.mainCIRun
		if run.ID <= 0 || run.Attempt <= 0 || run.Status != "completed" || run.Path != mainCIPath || run.Event != "pull_request" ||
			run.Head != pr.Head.SHA || run.Branch != pr.Head.Ref || !slices.ContainsFunc(checked.Pulls, func(p struct {
			Number int64 `json:"number"`
		}) bool {
			return p.Number == pr.Number
		}) {
			continue
		}
		if !mainCIFailed(run.Conclusion) {
			return false, nil
		}
		for attempt := run.Attempt; attempt > 0; attempt-- {
			jobs, err := g.attemptJobs(ctx, run, attempt)
			if err != nil {
				return false, err
			}
			for _, job := range jobs {
				if job.Name != failure.job {
					continue
				}
				if !mainCIFailed(job.Conclusion) {
					return false, nil
				}
				log, err := g.logs(ctx, job.ID)
				return err == nil && slices.Contains(mainCIFingerprints(log, job.Name), failure.fingerprint), err
			}
		}
		return false, nil
	}
	return false, nil
}
