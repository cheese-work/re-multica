package main

import (
	"regexp"
	"strings"
)

// A `gh api graphql` call names its repository only inside the query, so the
// -R / REST path / cwd resolution in classifyGHInvocation cannot see it.

// Strings and comments are whole tokens, so text inside them never reads as
// syntax. Whitespace and commas are insignificant in GraphQL.
var graphQLToken = regexp.MustCompile(`"""(?:\\"""|[\s\S])*?"""|"(?:\\.|[^"\\\r\n])*"|#[^\r\n]*|\$?[_A-Za-z][_0-9A-Za-z]*|[^\s,]`)

// graphQLQueryRepoURL returns the one repository a `gh api graphql` query names
// through repository(owner:, name:), with literals or -f/-F variables. It
// reports readOnly for inline queries even when it cannot resolve a repository.
func graphQLQueryRepoURL(args []string) (repo string, readOnly bool) {
	fields, ok := ghGraphQLFields(args)
	if !ok {
		return "", false
	}
	var tokens []string
	for _, t := range graphQLToken.FindAllString(fields["query"], -1) {
		switch {
		case t == "mutation" || t == "subscription":
			// Writes keep the credential they get today.
			return "", false
		case !strings.HasPrefix(t, "#"):
			tokens = append(tokens, t)
		}
	}

	if len(tokens) == 0 || (tokens[0] != "query" && tokens[0] != "{" && tokens[0] != "fragment") {
		return "", false
	}

	found := ""
	for i := 0; i+1 < len(tokens); i++ {
		if tokens[i] != "repository" || tokens[i+1] != "(" {
			continue
		}
		repoArgs := map[string]string{}
		for j := i + 2; j+2 < len(tokens) && tokens[j] != ")" && tokens[j+1] == ":"; j += 3 {
			value := tokens[j+2]
			if name, isVar := strings.CutPrefix(value, "$"); isVar {
				value = fields[name]
			} else {
				value = strings.Trim(value, `"`)
			}
			repoArgs[tokens[j]] = value
		}
		owner, name := repoArgs["owner"], repoArgs["name"]
		if !isSafeGitHubSlug(owner) || !isSafeGitHubSlug(name) {
			return "", true
		}
		repo := normalizeGHRepoSpec(owner + "/" + name)
		if repo == "" || (found != "" && repo != found) {
			return "", true
		}
		found = repo
	}
	return found, true
}

// ghGraphQLFields returns the -f/-F fields of a `gh api graphql` call.
func ghGraphQLFields(args []string) (map[string]string, bool) {
	fields := map[string]string{}
	var positionals []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			positionals = append(positionals, arg)
			continue
		}
		flag, value, attached := strings.Cut(arg, "=")
		if !strings.HasPrefix(arg, "--") && len(arg) > 2 {
			flag, value, attached = arg[:2], strings.TrimPrefix(arg[2:], "="), true
		}
		if flag == "--input" {
			// The body comes from a file and the fields become URL parameters.
			return nil, false
		}
		if !attached {
			if (!ghFlagTakesValueFor("api", "", flag) && flag != "-X" && flag != "--method") || i+1 >= len(args) {
				continue
			}
			i++
			value = args[i]
		}
		switch flag {
		case "-f", "--raw-field", "-F", "--field":
			key, val, _ := strings.Cut(value, "=")
			if _, seen := fields[key]; seen && !strings.HasSuffix(key, "[]") {
				return nil, false
			}
			fields[key] = val
		}
	}
	isGraphQL := len(positionals) == 2 && strings.EqualFold(positionals[0], "api") &&
		strings.Trim(positionals[1], "/") == "graphql"
	return fields, isGraphQL
}

// requestGHProxyAuth asks the daemon which credential gh should run with. The
// repository named by a GraphQL query wins only when the GitHub App covers it;
// otherwise the request is the one made without reading the query.
func requestGHProxyAuth(daemonPort, taskToken string, info ghInvocationInfo) (ghProxyAuthResponse, error) {
	request := func(repoURL string) (ghProxyAuthResponse, error) {
		return requestDaemonGHAuth(daemonPort, taskToken, ghProxyAuthRequest{
			RepoURL:       repoURL,
			OperationKind: info.OperationKind,
			ReadBucket:    info.ReadBucket,
		})
	}
	if len(info.ReviewThreadIDs) > 0 {
		resp, err := requestDaemonGHAuth(daemonPort, taskToken, ghProxyAuthRequest{ReviewThreadIDs: info.ReviewThreadIDs})
		if err != nil {
			return resp, err
		}
		if resp.Mode == "bot" {
			return resp, nil
		}
	}
	if info.QueryRepoURL != "" && info.QueryRepoURL != info.RepoURL {
		if resp, err := request(info.QueryRepoURL); err == nil && (resp.Mode == "bot" || resp.deferred) {
			return resp, nil
		}
	}
	return request(info.RepoURL)
}
