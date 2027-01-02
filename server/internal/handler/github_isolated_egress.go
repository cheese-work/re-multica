package handler

const isolatedEgressPurpose = "isolated-egress"

// The host broker selects a profile after authorizing the route and, for
// writes, checking that the repository is eligible for isolated writes.
var isolatedEgressPermissions = map[string]map[string]string{
	"read":     {"metadata": "read", "contents": "read", "pull_requests": "read"},
	"push":     {"metadata": "read", "contents": "write"},
	"draft-pr": {"metadata": "read", "contents": "read", "pull_requests": "write"},
}

func isCanonicalIsolatedEgressRepo(urls []string) bool {
	if len(urls) != 1 {
		return false
	}
	owner, repo, ok := parseGitHubOwnerRepo(urls[0])
	return ok && urls[0] == "https://github.com/"+owner+"/"+repo
}
