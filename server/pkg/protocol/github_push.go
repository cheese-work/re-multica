package protocol

import (
	"regexp"
	"strings"
)

// GitHubPush identifies a branch update acknowledged by GitHub receive-pack.
type GitHubPush struct {
	Repo   string `json:"repo"`
	Ref    string `json:"ref"`
	Before string `json:"before"`
	Head   string `json:"head"`
}

const GitZeroOID = "0000000000000000000000000000000000000000"

var githubPushRepo = regexp.MustCompile(`^tevo-studio/[a-z0-9_.-]+$`)
var githubPushOID = regexp.MustCompile(`^[a-f0-9]{40}$`)

func (p GitHubPush) ValidHead() bool {
	branch, ok := strings.CutPrefix(p.Ref, "refs/heads/")
	return githubPushRepo.MatchString(p.Repo) && ok && branch != "" && len(branch) <= 512 &&
		!strings.ContainsAny(branch, " \t\r\n\x00") &&
		githubPushOID.MatchString(p.Head) && p.Head != GitZeroOID
}

func (p GitHubPush) ValidUpdate() bool {
	return p.ValidHead() && githubPushOID.MatchString(p.Before) && p.Before != p.Head
}
