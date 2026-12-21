package daemon

import "github.com/multica-ai/multica/server/internal/cli"

const UpdateSourceServer = "server"

var (
	fetchMirrorManifest = cli.FetchMirrorManifest
	updateViaMirror     = cli.UpdateViaMirror
)

func parseUpdateSource(raw string) (string, error) { return raw, nil }
