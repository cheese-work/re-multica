package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

type agentReviewGitObject struct{ SHA string }

type agentReviewGitActor struct{ Login, Type string }

type agentReviewCommit struct {
	SHA       string
	Author    agentReviewGitActor
	Committer agentReviewGitActor
	Parents   []agentReviewGitObject
	Commit    struct {
		Author struct {
			Name string
			Date time.Time
		}
		Committer struct {
			Name string
			Date time.Time
		}
		Message      string
		Tree         agentReviewGitObject
		Verification struct{ Verified bool }
	}
}

type agentReviewTreeEntry struct{ SHA, Mode, Type string }

type agentReviewGitRead func(context.Context, string, any) error

// Prove the second parent belongs to the reviewed base and that the signed
// merge contains exactly the two parents' changes. Missing evidence keeps the
// bot in the author list. The proof is intentionally limited to trees without
// deletions (which can trigger rename detection) and ordinary text merges.
func agentReviewCleanBaseMerge(ctx context.Context, read agentReviewGitRead, commit agentReviewCommit, baseSHA string) bool {
	if len(commit.Parents) != 2 || commit.Committer.Login != "web-flow" || !commit.Commit.Verification.Verified {
		return false
	}
	head, incoming := commit.Parents[0].SHA, commit.Parents[1].SHA
	if !agentReviewSHA.MatchString(head) || !agentReviewSHA.MatchString(incoming) || !agentReviewSHA.MatchString(baseSHA) || head == incoming {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var ancestry, common struct {
		MergeBaseCommit struct {
			SHA    string
			Commit struct{ Tree agentReviewGitObject }
		} `json:"merge_base_commit"`
	}
	if incoming != baseSHA && (read(ctx, "/compare/"+incoming+"..."+baseSHA+"?per_page=1", &ancestry) != nil || ancestry.MergeBaseCommit.SHA != incoming) {
		return false
	}
	if read(ctx, "/compare/"+head+"..."+incoming+"?per_page=1", &common) != nil {
		return false
	}

	parentTrees := make([]string, 0, 2)
	for _, sha := range []string{head, incoming} {
		var parent struct {
			SHA  string
			Tree agentReviewGitObject
		}
		if read(ctx, "/git/commits/"+sha, &parent) != nil || parent.SHA != sha {
			return false
		}
		parentTrees = append(parentTrees, parent.Tree.SHA)
	}
	ancestor := agentReviewReadTree(ctx, read, common.MergeBaseCommit.Commit.Tree.SHA)
	ours := agentReviewReadTree(ctx, read, parentTrees[0])
	theirs := agentReviewReadTree(ctx, read, parentTrees[1])
	merged := agentReviewReadTree(ctx, read, commit.Commit.Tree.SHA)
	if ancestor == nil || ours == nil || theirs == nil || merged == nil {
		return false
	}
	for path := range ancestor {
		if ours[path].SHA == "" || theirs[path].SHA == "" {
			return false
		}
	}

	// Check the union of both parent trees and exclude any third-party entry.
	textMerges := 0
	for path, oursEntry := range ours {
		theirsEntry, baseEntry, mergedEntry := theirs[path], ancestor[path], merged[path]
		switch {
		case theirsEntry.SHA == "" || oursEntry == theirsEntry || theirsEntry == baseEntry:
			if mergedEntry != oursEntry {
				return false
			}
		case oursEntry == baseEntry:
			if mergedEntry != theirsEntry {
				return false
			}
		default:
			textMerges++
			if textMerges > 4 || !agentReviewCleanTextMerge(ctx, read, oursEntry, baseEntry, theirsEntry, mergedEntry) {
				return false
			}
		}
	}
	for path, entry := range theirs {
		if ours[path].SHA == "" && merged[path] != entry {
			return false
		}
	}
	for path := range merged {
		if ours[path].SHA == "" && theirs[path].SHA == "" {
			return false
		}
	}
	return true
}

func agentReviewReadTree(ctx context.Context, read agentReviewGitRead, sha string) map[string]agentReviewTreeEntry {
	var tree struct {
		SHA       string
		Truncated *bool
		Tree      []struct {
			Path string
			agentReviewTreeEntry
		}
	}
	if !agentReviewSHA.MatchString(sha) || read(ctx, "/git/trees/"+sha+"?recursive=1", &tree) != nil ||
		tree.SHA != sha || tree.Truncated == nil || *tree.Truncated || tree.Tree == nil {
		return nil
	}
	entries := make(map[string]agentReviewTreeEntry, len(tree.Tree))
	for _, entry := range tree.Tree {
		if entry.Type == "tree" {
			continue
		}
		if entry.Path == "" || !agentReviewSHA.MatchString(entry.SHA) || entries[entry.Path].SHA != "" {
			return nil
		}
		entries[entry.Path] = entry.agentReviewTreeEntry
	}
	return entries
}

func agentReviewCleanTextMerge(ctx context.Context, read agentReviewGitRead, ours, base, theirs, merged agentReviewTreeEntry) bool {
	if base.Mode != "100644" && base.Mode != "100755" {
		return false
	}
	scratch, err := os.MkdirTemp("", "agent-review-merge-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(scratch)
	var expected []byte
	for i, entry := range []agentReviewTreeEntry{ours, base, theirs, merged} {
		var blob struct {
			SHA, Encoding, Content string
			Size                   int
		}
		if entry.Type != "blob" || entry.Mode != base.Mode || !agentReviewSHA.MatchString(entry.SHA) ||
			read(ctx, "/git/blobs/"+entry.SHA, &blob) != nil || blob.SHA != entry.SHA ||
			blob.Encoding != "base64" || blob.Size > 256<<10 {
			return false
		}
		content, err := base64.StdEncoding.DecodeString(blob.Content)
		if err != nil || len(content) != blob.Size {
			return false
		}
		if i == 3 {
			expected = content
		} else if os.WriteFile(filepath.Join(scratch, []string{"ours", "base", "theirs"}[i]), content, 0o600) != nil {
			return false
		}
	}
	cmd := exec.CommandContext(ctx, "git", "merge-file", "-p", "ours", "base", "theirs")
	cmd.Dir = scratch
	actual, err := cmd.Output()
	return err == nil && bytes.Equal(actual, expected)
}

// agentReviewCarryPass returns the clean first-parent suffix after the reviewed
// head. A non-nil, empty suffix proves a base-only advance.
func agentReviewCarryPass(ctx context.Context, read agentReviewGitRead, commits []agentReviewCommit, reviewedHead, reviewedBase, head, base string) map[string]struct{} {
	for _, sha := range []string{reviewedHead, reviewedBase, head, base} {
		if !agentReviewSHA.MatchString(sha) {
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if reviewedBase != base {
		var comparison struct {
			MergeBaseCommit agentReviewGitObject `json:"merge_base_commit"`
		}
		if read(ctx, "/compare/"+reviewedBase+"..."+base+"?per_page=1", &comparison) != nil ||
			comparison.MergeBaseCommit.SHA != reviewedBase {
			return nil
		}
	}

	bySHA := make(map[string]agentReviewCommit, len(commits))
	for _, commit := range commits {
		bySHA[commit.SHA] = commit
	}
	carried := make(map[string]struct{})
	for sha := head; sha != reviewedHead; {
		commit, found := bySHA[sha]
		if _, seen := carried[sha]; seen || !found || !agentReviewCleanBaseMerge(ctx, read, commit, base) {
			return nil
		}
		carried[sha] = struct{}{}
		sha = commit.Parents[0].SHA
	}
	return carried
}
