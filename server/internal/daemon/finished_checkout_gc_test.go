package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFinishedCheckoutEstimate(t *testing.T) {
	seed := createGCGitRepo(t)
	root := t.TempDir()
	checkout := filepath.Join(root, "workdir", "repo")
	runGitForGC(t, "", "clone", "--no-hardlinks", seed, checkout)
	useLiveGCOrigin(t, checkout)
	origins := map[string]struct{}{runGitForGC(t, checkout, "remote", "get-url", "origin"): {}}
	if err := os.WriteFile(filepath.Join(root, "report.txt"), []byte("report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, candidate, err := estimateFinishedCheckouts(t.Context(), root, origins)
	if err != nil || candidate <= 0 || before <= candidate {
		t.Fatalf("before=%d candidate=%d err=%v", before, candidate, err)
	}
	t.Logf("fixture logical bytes: before=%d candidate=%d retained=%d", before, candidate, before-candidate)
	if got := dirSize(root); got != before {
		t.Fatalf("dry run changed the fixture size: got %d, want %d", got, before)
	}
	if _, candidate, err := estimateFinishedCheckouts(t.Context(), root, map[string]struct{}{}); err != nil || candidate != 0 {
		t.Fatalf("unassigned origin: candidate=%d err=%v", candidate, err)
	}
	for _, name := range []string{"dirty", "ignored", "outside-symlink"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(checkout, name)
			if name == "outside-symlink" {
				if err := os.Symlink(root, path); err != nil {
					t.Fatal(err)
				}
			} else {
				if name == "ignored" {
					if err := os.WriteFile(filepath.Join(checkout, ".git", "info", "exclude"), []byte("/ignored\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(path, []byte("keep\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			defer os.Remove(path)
			_, candidate, err := estimateFinishedCheckouts(t.Context(), root, origins)
			if err != nil || candidate != 0 {
				t.Fatalf("candidate=%d err=%v", candidate, err)
			}
		})
	}
}
