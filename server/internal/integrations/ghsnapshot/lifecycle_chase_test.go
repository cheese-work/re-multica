package ghsnapshot

import (
	"context"
	"testing"
	"time"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// A PR read that reports the PR closed stops the mergeability chase only when
// it was applied to the row. A read the row rejected (an old head after a
// reopen and push, or a close older than the stored state) says nothing about
// the open PR, so the bounded chase must still run.
func TestProcessKeepsChaseWhenClosedReadIsRejected(t *testing.T) {
	for _, tc := range []struct {
		name    string
		rowHead string
	}{
		{name: "old head after reopen and push", rowHead: "B"},
		{name: "close older than the stored state", rowHead: "A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := testDBPool(t)
			q := db.New(pool)
			ctx := context.Background()
			pr := seedPRAt(t, pool, q, 7_878_000_002, "chase-"+randHex(t), 3, tc.rowHead)
			t.Cleanup(func() {
				_, _ = pool.Exec(context.Background(), `DELETE FROM github_pull_request_check_run WHERE pr_id=$1`, pr.ID)
				_, _ = pool.Exec(context.Background(), `DELETE FROM github_pull_request WHERE id=$1`, pr.ID)
			})
			// The stored open state is newer than the close the read reports.
			if _, err := pool.Exec(ctx, `UPDATE github_pull_request SET pr_updated_at=$2 WHERE id=$1`, pr.ID, pr.PrUpdatedAt.Time.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			closedAt := pr.PrUpdatedAt.Time.Add(time.Minute)
			m := NewManager(enabledClient(t), q, pool, nil)
			m.jitter = func() time.Duration { return 0 }
			m.chaseBackoff = []time.Duration{time.Hour}
			m.fetch = func(context.Context, *Client, int64, string, string, int32) (*PRSnapshot, error) {
				return &PRSnapshot{HeadSHA: "A", Mergeable: "UNKNOWN", MergeStateStatus: "UNKNOWN",
					Lifecycle: &PRLifecycle{State: "closed", ClosedAt: closedAt, UpdatedAt: closedAt}}, nil
			}
			addr := address{InstallationID: pr.InstallationID, Owner: pr.RepoOwner, Repo: pr.RepoName, Number: pr.PrNumber}

			m.finish(addr, m.process(ctx, addr))

			got, err := q.GetGitHubPullRequestByID(ctx, pr.ID)
			if err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			attempts := m.attempts[addr]
			m.cancelChaseLocked(addr)
			m.mu.Unlock()
			if got.State != "open" || attempts != 1 {
				t.Fatalf("state=%q chase attempts=%d, want open and 1", got.State, attempts)
			}
		})
	}
}
