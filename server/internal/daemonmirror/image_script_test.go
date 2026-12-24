package daemonmirror

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// The backend image builds its mirror with docker/daemon-mirror.sh. A manifest
// this package refuses would only show up as a 503 on a deployed server.
func TestImageMirrorScriptPassesValidation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the image build runs on Linux")
	}
	bin := t.TempDir()
	// A stub go writes the file -o names instead of cross-compiling.
	stub := "#!/bin/sh\nwhile [ \"$1\" != -o ]; do shift; done\necho \"$GOOS/$GOARCH\" >\"$2\"\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	script := filepath.Join("..", "..", "..", "docker", "daemon-mirror.sh")
	cmd := exec.Command("sh", script, out, "owner/fork", "0.17.2-20261224-2114", "0123456789abcdef", "2026-12-24T21:14:00+07:00")
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("daemon-mirror.sh: %v\n%s", err, output)
	}

	m, err := LoadManifest(out, "owner/fork")
	if err != nil {
		t.Fatal(err)
	}
	var targets []string
	for _, a := range m.Assets {
		targets = append(targets, a.OS+"/"+a.Arch)
		rec := get(t, New(out, "owner/fork").ServeAsset, AssetPathPrefix+a.Name)
		if rec.Code != http.StatusOK {
			t.Errorf("asset %s: status %d: %s", a.Name, rec.Code, rec.Body)
		}
	}
	if want := []string{"linux/amd64", "darwin/arm64"}; !slices.Equal(targets, want) {
		t.Errorf("targets = %v, want %v", targets, want)
	}
}
