package main

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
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
	call, _ := prtitle.ParseGH(args)
	if call.Command == "merge" && !call.Help {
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
		graphHost, _ := upstreampr.Split(host + "/owner/repo")
		if (host == "" || graphHost == "github.com") && strings.EqualFold(strings.Trim(u.Path, "/"), "graphql") {
			target, err = graphQLMergeRepo(args, getenv)
			if err != nil {
				return err
			}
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

// Resolve ordinary inline merge inputs against GitHub. For ambiguous documents,
// require the standard merge command, where the PR target is explicit.
func graphQLMergeRepo(args []string, getenv func(string) string) (string, error) {
	fields, _ := ghGraphQLFields(args)
	tokens := slices.DeleteFunc(graphQLToken.FindAllString(fields["query"], -1), func(token string) bool {
		return strings.HasPrefix(token, "#")
	})
	unknown := errors.New("app scope: cannot identify the GraphQL merge repository; use gh pr merge")
	var id string
	for i, token := range tokens {
		switch token {
		case "mergePullRequest", "enqueuePullRequest", "enablePullRequestAutoMerge":
			input := []string{"(", "input", ":", "{", "pullRequestId", ":"}
			if id != "" || i+len(input)+1 >= len(tokens) || !slices.Equal(tokens[i+1:i+len(input)+1], input) {
				return "", unknown
			}
			value := tokens[i+len(input)+1]
			if variable, ok := strings.CutPrefix(value, "$"); ok {
				id = fields[variable]
			} else {
				id, _ = strconv.Unquote(value)
			}
			if id == "" || strings.HasPrefix(id, "@") {
				return "", unknown
			}
		}
	}
	if id == "" {
		return "", nil
	}
	read := ghReadyReader(cmp.Or(getenv("MULTICA_GH_PATH"), "gh"), nil, nil)
	raw, err := read([]string{"api", "graphql", "--hostname", "github.com", "-f",
		"query=query($id:ID!){node(id:$id){... on PullRequest{repository{nameWithOwner}}}}",
		"-f", "id=" + id, "--jq", ".data.node.repository.nameWithOwner // empty"})
	repo := strings.TrimSpace(string(raw))
	if err != nil || !readyRepo.MatchString(repo) {
		return "", unknown
	}
	return "github.com/" + repo, nil
}
