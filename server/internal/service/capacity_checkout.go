package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func PendingCheckout(ctx context.Context, q *db.Queries, runtime, task pgtype.UUID) *protocol.CheckoutProbe {
	row, err := q.CapacityCheckoutProbe(ctx, db.CapacityCheckoutProbeParams{RuntimeID: runtime, TaskID: task})
	if err != nil || row.WorkDir.String == "" {
		return nil
	}
	key := sha256.Sum256([]byte(fmt.Sprintf("%x:%x:%x:%s:%s", runtime.Bytes, row.ID.Bytes, row.PriorID.Bytes, row.RepoUrl, row.WorkDir.String)))
	return &protocol.CheckoutProbe{Key: fmt.Sprintf("%x", key), WorkDir: row.WorkDir.String, URL: row.RepoUrl}
}

var checkoutSHA = regexp.MustCompile("^[a-f0-9]{40}$")
var checkoutBranch = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_./-]{0,199}$")

// Revalidate inside the move transaction. Never take a URL or a workdir
// from a daemon and never carry a session onto a different machine.
func allowCheckout(ctx context.Context, q *db.Queries, row *db.ListRuntimeCapacityWaitsRow, source pgtype.UUID, r RuntimeSlotReport, move *db.MoveCapacitySpillTaskParams) {
	if row.Blocker != "session_or_workdir" || r.Reason == "" {
		return
	}
	proof := r.Checkout
	if proof == nil || !checkoutSHA.MatchString(proof.SHA) || !checkoutBranch.MatchString(proof.Branch) {
		return
	}
	probe := PendingCheckout(ctx, q, source, row.ID)
	if probe == nil || proof.Key != probe.Key {
		return
	}
	if !proof.RemoteVerified {
		rowInfo, err := q.CapacityCheckoutProbe(ctx, db.CapacityCheckoutProbeParams{RuntimeID: source, TaskID: row.ID})
		if err != nil {
			return
		}
		prs, err := q.ListPullRequestsByIssue(ctx, rowInfo.IssueID)
		if err != nil {
			return
		}
		matched := false
		for _, pr := range prs {
			if (pr.State == "open" || pr.State == "draft") && pr.Branch.String == proof.Branch && pr.HeadSha == proof.SHA && pr.SnapshotHeadSha == proof.SHA && pr.SnapshotFetchedAt.Valid && time.Since(pr.SnapshotFetchedAt.Time) < time.Minute && strings.EqualFold(strings.TrimSuffix(probe.URL, ".git"), "https://github.com/"+pr.RepoOwner+"/"+pr.RepoName) {
				matched = true
				break
			}
		}
		if !matched {
			return
		}
	}
	row.Blocker = ""
	move.CheckoutSha, move.CheckoutUrl, move.CheckoutBranch = proof.SHA, probe.URL, proof.Branch
}
