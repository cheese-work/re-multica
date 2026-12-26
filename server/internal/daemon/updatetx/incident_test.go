//go:build unix

package updatetx

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/selfexec"
)

// One attempt can raise two results, and neither may overwrite the other.
func TestOutboxKeepsOneIncidentPerResult(t *testing.T) {
	s, _ := newInstall(t, newImage)
	cfg, j := s.config(), &journal{ID: "a1"}
	s.write(t, "collector-down", "")
	cfg.alert(context.Background(), j, "blocked")
	cfg.alert(context.Background(), j, "rolled_back")
	if err := os.Remove(s.file("collector-down")); err != nil {
		t.Fatal(err)
	}
	cfg.flush(context.Background())
	got := s.read("alerts")
	if !strings.Contains(got, "a1 blocked") || !strings.Contains(got, "a1 rolled_back") {
		t.Fatalf("alerts = %q", got)
	}
}

func TestGuardRefusesAnotherImageOnAnUntouchedAttempt(t *testing.T) {
	s, _ := newInstall(t, newImage)
	prior, err := hashFile(s.file("bin/multica"))
	if err != nil {
		t.Fatal(err)
	}
	if err := journalDir(s.file("state")).save(&journal{ID: "a1", PriorSHA: prior}, phaseUntouched); err != nil {
		t.Fatal(err)
	}
	if err := Guard(s.file("state"), s.file("bin/multica")); err != nil {
		t.Fatalf("prior image: %v", err)
	}
	s.write(t, "bin/multica", newImage)
	if err := Guard(s.file("state"), s.file("bin/multica")); !errors.Is(err, ErrBlocked) {
		t.Fatalf("another image: %v", err)
	}
}

// os.Executable alone fails in launch environments that omit its metadata.
func TestSelfIsResolvedWithTheFallback(t *testing.T) {
	if reflect.ValueOf(resolveSelf).Pointer() != reflect.ValueOf(selfexec.Resolve).Pointer() {
		t.Fatal("resolveSelf is not selfexec.Resolve")
	}
}
