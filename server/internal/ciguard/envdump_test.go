package ciguard

import (
	"strings"
	"testing"
	"text/template"
)

func TestCheckEnvDump(t *testing.T) {
	// A line filter keeps the later lines of a value that spans lines.
	incident := `podman inspect backend --format '{{range .Config.Env}}{{println .}}{{end}}' | awk -F= '{print $1}' | sort`
	for _, tc := range []struct {
		command string
		deny    bool
	}{
		{incident, true},
		{`docker inspect backend`, true},
		{`docker container inspect backend | jq '.[0].Mounts'`, true},
		{`podman --remote inspect -l`, true},
		{`sudo docker -H unix:///run/docker.sock inspect --format='{{json .Config.Env}}' backend`, true},
		{`docker inspect -f '{{json .Config}}' backend`, true},
		{`docker inspect -f'{{json .}}' backend`, true},
		{`docker inspect -f '{{index .Config "Env"}}' backend`, true},
		{`podman inspect --format json backend`, true},
		{`names=$(docker inspect -f "{{range .Config.Env}}{{.}}{{end}}" backend)`, true},
		{`bash -lc 'docker inspect backend | cut -d= -f1'`, true},
		{`ssh host "podman inspect backend"`, true},

		{`podman inspect backend --format '` + envNamesFormat + `'`, false},
		{`docker inspect -f "{{range .Config.Env}}{{index (split . \"=\") 0}}{{println}}{{end}}" backend`, false},
		{`docker inspect -f '{{.State.Status}} {{.Config.Image}}' backend`, false},
		{`docker inspect --format '{{json .Config.Labels}}' backend`, false},
		{`docker inspect --format '{{range .Mounts}}{{.Source}}{{end}}' backend`, false},
		{`docker image inspect alpine`, false},
		{`docker network inspect bridge`, false},
		{`docker inspect --type image alpine`, false},
		{`docker inspect --help`, false},
		{`docker ps --format '{{json .}}'`, false},
		{`git commit -m "docker inspect backend"`, false},
		{`grep -rn 'docker inspect' docs`, false},
	} {
		if got := CheckEnvDump(tc.command); (got != "") != tc.deny {
			t.Errorf("CheckEnvDump(%q) = %q, want refusal %v", tc.command, got, tc.deny)
		}
	}
}

// The format the refusal suggests must print names only, also for a value that
// spans lines.
func TestEnvNamesFormatPrintsNoValues(t *testing.T) {
	var out strings.Builder
	format := template.Must(template.New("inspect").Funcs(template.FuncMap{"split": strings.Split}).Parse(envNamesFormat))
	data := map[string]any{"Config": map[string]any{"Env": []string{
		"APP_PRIVATE_KEY=-----BEGIN KEY-----\nbody=\nbody\n-----END KEY-----", "PORT=8080",
	}}}
	if err := format.Execute(&out, data); err != nil {
		t.Fatal(err)
	}
	if want := "APP_PRIVATE_KEY\nPORT\n"; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
}
