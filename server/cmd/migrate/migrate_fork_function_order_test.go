package main

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/migrations"
)

func TestForkFunctionDefinitionsSurviveUpstreamUpgrade(t *testing.T) {
	// Migration boundary on fork revision fa7dd6445. Upstream definitions
	// already present there ran before the fork's overrides.
	const lastDeployedUpstream = 1062
	const lastDeployedFork = 990125
	functionDefinition := regexp.MustCompile(`(?im)^\s*CREATE\s+(?:OR\s+REPLACE\s+)?FUNCTION\s+([\w."]+)\s*\(`)
	files, err := migrations.Files("up")
	if err != nil {
		t.Fatal(err)
	}

	deployedFork := make(map[string]string)
	newUpstream := make(map[string]string)
	pendingFork := make(map[string]string)
	for _, file := range files {
		version := migrations.ExtractVersion(file)
		prefix, _, _ := strings.Cut(version, "_")
		number, err := strconv.Atoi(prefix)
		if err != nil || number <= lastDeployedUpstream {
			continue
		}
		definitions := newUpstream
		switch {
		case number >= 990000 && number <= lastDeployedFork:
			definitions = deployedFork
		case number > lastDeployedFork:
			definitions = pendingFork
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range functionDefinition.FindAllSubmatch(source, -1) {
			name := strings.TrimPrefix(strings.ToLower(strings.ReplaceAll(string(match[1]), `"`, "")), "public.")
			definitions[name] = version
		}
	}
	for name, upstream := range newUpstream {
		if fork := deployedFork[name]; fork != "" && pendingFork[name] == "" {
			t.Errorf("%s from %s is replaced by upstream %s on upgrade; restore it in a new fork migration", name, fork, upstream)
		}
	}
}
