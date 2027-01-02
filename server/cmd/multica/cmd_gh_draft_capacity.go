package main

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/prtitle"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func isDraftCreate(args []string) bool {
	call, _ := prtitle.ParseGH(args)
	draft, _ := call.Flag("draft")
	on, _ := strconv.ParseBool(draft)
	dry, _ := call.Flag("dry-run")
	dryRun, _ := strconv.ParseBool(dry)
	return call.Command == "create" && !call.Help && on && !dryRun
}

func prepareManagedDraft(args []string, repoURL, port, token string, read func([]string) ([]byte, error)) ([]string, string, func(bool), error) {
	noop := func(bool) {}
	call, err := prtitle.ParseGH(args)
	if err != nil {
		return nil, "", noop, err
	}
	for _, flag := range []string{"web", "editor", "recover"} {
		if value, supplied := call.Flag(flag); supplied && value != "false" {
			return nil, "", noop, fmt.Errorf("managed draft creation cannot pin the destination and body with --%s", flag)
		}
	}
	repo, ok := strings.CutPrefix(repoURL, "https://github.com/")
	owner, _, names := strings.Cut(repo, "/")
	if !ok || !names || owner == "" {
		return nil, "", noop, fmt.Errorf("cannot resolve the draft repository")
	}
	head, _ := call.Flag("head")
	if head == "" {
		head, err = gitOutput("", "symbolic-ref", "--short", "HEAD")
		if err != nil {
			return nil, "", noop, fmt.Errorf("draft creation requires a head branch: %w", err)
		}
		head = strings.TrimSpace(head)
	}
	qualified := head
	if !strings.Contains(qualified, ":") {
		qualified = owner + ":" + head
	}
	base, _ := call.Flag("base")
	if base == "" {
		branch := qualified[strings.IndexByte(qualified, ':')+1:]
		config, _ := gitOutput("", "config", "--get", "branch."+branch+".gh-merge-base")
		base = strings.TrimSpace(config)
	}
	if base == "" {
		value, err := read([]string{"repo", "view", repo, "--json", "defaultBranchRef", "--jq", ".defaultBranchRef.name"})
		if err != nil {
			return nil, "", noop, fmt.Errorf("cannot resolve the draft base: %w", err)
		}
		base = strings.TrimSpace(string(value))
	}
	response, err := requestDaemonGHAuth(port, token, ghProxyAuthRequest{RepoURL: repoURL, Draft: &protocol.DraftReservationRequest{Head: qualified, Base: base}})
	if err != nil {
		return nil, "", noop, err
	}
	if response.Mode != "draft" || response.Draft == nil || !response.Draft.Checked {
		return nil, "", noop, fmt.Errorf("draft reservation unavailable: %s", response.Reason)
	}
	reservation := response.Draft
	if reservation.ExistingPR > 0 {
		return nil, fmt.Sprintf("%s/pull/%d", repoURL, reservation.ExistingPR), noop, nil
	}
	if reservation.ID == "" {
		return args, "", noop, nil
	}
	release := func() {
		_, _ = requestDaemonGHAuth(port, token, ghProxyAuthRequest{RepoURL: repoURL, Draft: &protocol.DraftReservationRequest{Release: reservation.ID}})
	}
	body, err := prBody(call)
	if err != nil {
		release()
		return nil, "", noop, err
	}
	_, supplied := call.Flag("body")
	if _, file := call.Flag("body-file"); !file && !supplied {
		release()
		return nil, "", noop, fmt.Errorf("managed draft creation requires --body or --body-file")
	}
	f, err := os.CreateTemp("", "multica-draft-*.md")
	if err != nil {
		release()
		return nil, "", noop, err
	}
	finish := func(started bool) {
		_ = os.Remove(f.Name())
		if !started {
			release()
		}
	}
	_, err = fmt.Fprintln(f, body+"\n\n"+ghsnapshot.DraftReservationMarker(reservation.ID))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		finish(false)
		return nil, "", noop, err
	}
	end := slices.Index(args, "--")
	if end < 0 {
		end = len(args)
	}
	return slices.Insert(slices.Clone(args), end, "--repo", repo, "--head", head, "--base", base, "--body-file", f.Name()), "", finish, nil
}
