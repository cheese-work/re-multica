package ghsnapshot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// MergedInto reads the pull request's merge commit and asks GitHub's compare
// whether the deployed commit is ahead of (or equal to) it (RC-308).
func TestMergedIntoComparesMergeCommitWithDeployedCommit(t *testing.T) {
	var compared []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_x","expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`))
		case r.URL.Path == "/repos/acme/web/pulls/7":
			_, _ = w.Write([]byte(`{"merged":true,"merge_commit_sha":"m1"}`))
		case r.URL.Path == "/repos/acme/web/pulls/8":
			_, _ = w.Write([]byte(`{"merged":false,"merge_commit_sha":"tmp"}`))
		case strings.HasPrefix(r.URL.Path, "/repos/acme/web/compare/"):
			spec := strings.TrimPrefix(r.URL.Path, "/repos/acme/web/compare/")
			compared = append(compared, spec)
			status := map[string]string{"m1...d-new": "ahead", "m1...m1": "identical", "m1...d-old": "behind"}[spec]
			_, _ = w.Write([]byte(`{"status":"` + status + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	ctx := context.Background()

	for deployed, want := range map[string]bool{"d-new": true, "m1": true, "d-old": false} {
		merge, ok, err := c.MergedInto(ctx, 42, "acme", "web", 7, deployed)
		if err != nil || merge != "m1" || ok != want {
			t.Fatalf("MergedInto(%s) = %q, %v, %v; want m1, %v", deployed, merge, ok, err, want)
		}
	}
	if _, ok, err := c.MergedInto(ctx, 42, "acme", "web", 8, "d-new"); ok || err != nil {
		t.Fatalf("unmerged PR reported deployed (ok=%v err=%v)", ok, err)
	}
	if len(compared) != 3 {
		t.Fatalf("compare calls = %v, want 3 (none for an unmerged PR)", compared)
	}
	if _, _, err := c.MergedInto(ctx, 42, "acme", "web", 9, "d-new"); err == nil {
		t.Fatal("a missing PR did not return an error")
	}
}
