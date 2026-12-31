package handler

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestConfigApprovalRendererCoverage(t *testing.T) {
	renderers, err := os.ReadFile("../../../packages/views/common/config-approval-card.tsx")
	if err != nil {
		t.Fatal(err)
	}
	rendererKey := regexp.MustCompile(`(?m)^  "([a-z0-9.-]+\.v[0-9]+)": `)
	covered := map[string]bool{}
	for _, match := range rendererKey.FindAllStringSubmatch(string(renderers), -1) {
		covered[match[1]] = true
	}
	// RC-333 shipped these approval operations before the card. New operations
	// need a renderer; remove an exemption when its existing card ships.
	legacy := map[string]bool{
		"agent.task-cap.update.v1":      true,
		"agent.model-args.update.v1":    true,
		"agent.model-args.resend.v1":    true,
		"agent.runtime-order.update.v1": true,
		"workspace.settings.patch.v1":   true, // Server path shipped in #621.
		"workspace.repo.add.v1":         true, // Renderer lands in the repository card follow-up.
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	operation := regexp.MustCompile(`\b\w+Operation\s*=\s*"([a-z0-9.-]+\.v[0-9]+)"`)
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range operation.FindAllStringSubmatch(string(source), -1) {
			if id := match[1]; !covered[id] && !legacy[id] {
				t.Errorf("%s: %s needs a config approval card renderer", name, id)
			}
		}
	}
	if !covered[agentProfileOperation] {
		t.Errorf("missing required card renderer for %s", agentProfileOperation)
	}
}
