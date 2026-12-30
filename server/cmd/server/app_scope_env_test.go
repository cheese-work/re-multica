package main

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestAppScopeBackendEnvironment(t *testing.T) {
	var compose struct {
		Services map[string]struct{ Environment map[string]string }
	}
	if err := yaml.Unmarshal([]byte(strings.Join(readRepoFile(t, "docker-compose.selfhost.yml"), "\n")), &compose); err != nil {
		t.Fatal(err)
	}
	example := readRepoFile(t, ".env.example")
	for _, key := range []string{"MULTICA_APP_SCOPE_ORG", "MULTICA_APP_SCOPE_SOURCE"} {
		if got := compose.Services["backend"].Environment[key]; got != "${"+key+":-}" {
			t.Errorf("backend does not forward %s, got %q", key, got)
		}
		if !hasLinePrefix(example, key+"=") {
			t.Errorf(".env.example missing %s", key)
		}
	}
}
