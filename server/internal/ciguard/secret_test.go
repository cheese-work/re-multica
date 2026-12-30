package ciguard

import (
	"context"
	"strings"
	"testing"
)

func TestSecretScanTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	why := checkSecrets(ctx, "git commit -qm fixture", t.TempDir(), false, AppScope{})
	if why != scanUnavailable {
		t.Fatal("timeout did not explicitly refuse scan")
	}
	if checkSecrets(ctx, "echo ordinary", t.TempDir(), false, AppScope{}) != "" {
		t.Fatal("timeout blocked unrelated command")
	}
}

func TestSecretPathRedaction(t *testing.T) {
	key := "-----BEGIN " + "PRIVATE KEY-----"
	why := scanSecretPatch("+++ b/" + key + "\n@@ -0,0 +1 @@\n+" + key)
	if !strings.Contains(why, "private-key") || strings.Contains(why, key) {
		t.Fatal("unsafe finding metadata")
	}
}
