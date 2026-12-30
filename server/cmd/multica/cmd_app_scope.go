package main

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"

	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/internal/prtitle"
	"github.com/multica-ai/multica/server/internal/upstreampr"
)

var scopeMergePath = regexp.MustCompile("^/?(?:api/v3/)?repos/([^/]+)/([^/]+)/pulls/[0-9]+/merge/?$")

func checkGHAppScope(args []string, getenv func(string) string) error {
	scope := ciguard.TaskAppScope(getenv, nil)
	if !scope.Enabled() {
		return nil
	}
	current := func() string {
		if repo := getenv("GH_REPO"); repo != "" {
			return repo
		}
		return defaultGHRepo()
	}
	var target string
	host := ghDefaultHost(getenv)
	call, err := prtitle.ParseGH(args)
	if call.Command == "merge" && !call.Help {
		if err != nil {
			return err
		}
		target, _ = call.Flag("repo")
		if target == "" {
			target = current()
		}
		for _, arg := range call.Args {
			if u, err := url.Parse(arg); err == nil && u.Host != "" {
				p := strings.SplitN(strings.TrimPrefix(u.Path, "/"), "/", 3)
				if len(p) == 3 {
					target = u.Host + "/" + p[0] + "/" + p[1]
				}
			}
		}
		if _, name := upstreampr.Split(target); name == "" {
			return errors.New("app scope: cannot identify the merge repository; pass gh pr merge <number> -R <owner>/<repo>")
		}
	} else {
		method, endpoint, apiHost := upstreampr.ParseAPI(args)
		u, err := url.Parse(endpoint)
		if err != nil || method == "GET" || method == "HEAD" {
			return nil
		}
		if apiHost != "" {
			host = apiHost
		}
		if u.Host != "" {
			host = u.Host
		}
		if match := scopeMergePath.FindStringSubmatch(strings.ToLower(u.Path)); match != nil {
			target = match[1] + "/" + match[2]
			if strings.ContainsAny(target, "{:") {
				owner, repo, _ := strings.Cut(upstreampr.Name(current()), "/")
				if owner == "" || repo == "" {
					return errors.New("app scope: cannot identify the merge repository; pass its full owner and name")
				}
				target = strings.NewReplacer("{owner}", owner, ":owner", owner, "{repo}", repo, ":repo", repo).Replace(target)
			}
		}
	}
	if target == "" {
		return nil
	}
	if h, name := upstreampr.Split(target); h == "" && host != "" {
		target = host + "/" + name
	}
	if why := scope.Check(context.Background(), target); why != "" {
		return errors.New(why)
	}
	return nil
}
