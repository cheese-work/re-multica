//go:build unix

package releasechannel

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestDeployPublisherVerifier(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	dir := t.TempDir()
	key, _ := x509.MarshalPKCS8PrivateKey(priv)
	keyPath := filepath.Join(dir, "key.pem")
	os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600)
	bin := filepath.Join(dir, "multica")
	os.WriteFile(bin, []byte(goodScript), 0700)
	script, _ := filepath.Abs("../../../../scripts/daemon-release.mjs")
	cfg := map[string]any{"root": filepath.Join(dir, "public"), "state": filepath.Join(dir, "private"), "key": keyPath, "origin": "https://releases.example.ts.net", "binary": bin, "version": "1.3.0", "channel": "stable"}
	publish := func() []byte {
		t.Helper()
		input, _ := json.Marshal(cfg)
		out, err := exec.Command("node", "--input-type=module", "-e", "import {publish} from "+fmtQuote(script)+"; publish(JSON.parse(process.argv[1]));", string(input)).CombinedOutput()
		if err != nil {
			t.Fatalf("publisher: %s: %v", out, err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, "public", "policy.json"))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	raw := publish()
	c := Config{PublicKey: pub, Channel: "stable", ArtifactOrigin: "https://releases.example.ts.net", CurrentVersion: "1.2.0", ServerVersion: "1.3.0"}
	st := State{}
	p, err := verifyPolicy(c, &st, raw)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(filepath.Join(dir, "public", filepath.Base(p.ArtifactURL)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = extractBinary(archive, p, DefaultMaxArchiveBytes); err != nil {
		t.Fatal(err)
	}
	wrong, _, _ := ed25519.GenerateKey(nil)
	bad := c
	bad.PublicKey = wrong
	if _, err = verifyPolicy(bad, &State{}, raw); err == nil {
		t.Fatal("wrong key accepted")
	}
	newer := publish()
	p2, err := verifyPolicy(c, &st, newer)
	if err != nil || p2.Generation <= p.Generation {
		t.Fatalf("generation: %v", err)
	}
	if _, err = verifyPolicy(c, &st, raw); err == nil {
		t.Fatal("lower generation accepted")
	}
	cfg["now"] = time.Now().Add(-48 * time.Hour).Format(time.RFC3339)
	if _, err = verifyPolicy(c, &State{}, publish()); err == nil {
		t.Fatal("expired accepted")
	}
	// A server rollback publishes a fresh generation, but never permits a host downgrade.
	delete(cfg, "now")
	cfg["version"] = "1.1.0"
	c.ServerVersion = "1.1.0"
	rollback := publish()
	if _, err = verifyPolicy(c, &st, rollback); !errors.Is(err, ErrNoUpdate) {
		t.Fatalf("rollback must be authentic but never downgrade: %v", err)
	}
	c.CurrentVersion = "1.0.0"
	if _, err = verifyPolicy(c, &State{}, rollback); err != nil {
		t.Fatalf("rollback policy invalid: %v", err)
	}
	var env Envelope
	json.Unmarshal(rollback, &env)
	var rp Policy
	json.Unmarshal(env.Payload, &rp)
	if rp.Generation <= p2.Generation {
		t.Fatal("rollback did not advance generation")
	}
}

func fmtQuote(s string) string { b, _ := json.Marshal(s); return string(b) }
