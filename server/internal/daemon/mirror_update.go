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
	if v := strings.ToLower(strings.TrimSpace(raw)); v == "" || v == UpdateSourceServer {
		return v, nil
	}
	return "", fmt.Errorf("MULTICA_DAEMON_UPDATE_SOURCE must be empty or %q (got %q)", UpdateSourceServer, raw)
}

// Stamped builds qualified by the server always use its mirror. Public fork
// builds default to GitHub unless the operator explicitly opts into the mirror.
func (d *Daemon) updatesFromMirror() bool {
	return d.cfg.UpdateSource == UpdateSourceServer || (!cli.UsesForkCLIRelease() && cli.IsMirrorVersion(d.cfg.CLIVersion))
}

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
	if d.updatesFromMirror() || cli.UsesForkCLIRelease() {
		return cli.IsNewerMirrorVersion(target, d.cfg.CLIVersion)
	}
	return isNewerVersion(target, d.cfg.CLIVersion)
}

// reportedUpdateSource tells the server where this daemon updates from, so the
// web UI compares only mirror-mode machines with the server pin.
func (d *Daemon) reportedUpdateSource() string {
	if d.updatesFromMirror() {
		return UpdateSourceServer
	}
	return "release"
}
