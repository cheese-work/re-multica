package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/multica-ai/multica/server/internal/cli"
)

// UpdateSourceServer: update only from the server's release mirror, no fallback.
const UpdateSourceServer = "server"

// Indirections so tests never reach a real mirror.
var (
	fetchMirrorManifest = cli.FetchMirrorManifest
	updateViaMirror     = cli.UpdateViaMirror
)

// parseUpdateSource reads MULTICA_DAEMON_UPDATE_SOURCE; unknown values fail.
func parseUpdateSource(raw string) (string, error) {
	switch v := strings.ToLower(strings.TrimSpace(raw)); v {
	case "", UpdateSourceServer:
		return v, nil
	default:
		return "", fmt.Errorf("MULTICA_DAEMON_UPDATE_SOURCE must be empty or %q (got %q)", UpdateSourceServer, raw)
	}
}

func (d *Daemon) updatesFromMirror() bool { return d.cfg.UpdateSource == UpdateSourceServer }

// latestUpdateTarget returns the poller's target from the mirror or GitHub.
func (d *Daemon) latestUpdateTarget(ctx context.Context) (string, error) {
	if d.updatesFromMirror() {
		m, err := fetchMirrorManifest(ctx, d.client.BaseURL(), d.client.Token())
		if err != nil {
			return "", err
		}
		return m.Version, nil
	}
	release, err := fetchLatestRelease()
	if err != nil || release == nil {
		return "", err
	}
	return release.TagName, nil
}

func (d *Daemon) isNewerUpdate(target string) bool {
	if d.updatesFromMirror() {
		return cli.IsNewerMirrorVersion(target, d.cfg.CLIVersion)
	}
	return isNewerVersion(target, d.cfg.CLIVersion)
}
