package localenv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
)

const (
	// KindServer is reached at its URL; KindApp is a desktop app, whose window
	// only the machine running it can bring forward.
	KindServer = "server"
	KindApp    = "app"
)

// ErrAppGone means the app an environment names is no longer running.
var ErrAppGone = errors.New("the app is no longer running")

// ErrFocusUnsupported is returned where the daemon cannot bring a window
// forward.
var ErrFocusUnsupported = errors.New("bringing an app forward is not supported on this platform yet")

// Process is what detection learns about a listening process.
type Process struct {
	Args string
	// App names the desktop app the process is and Bundle is where that app
	// lives; both are empty for a process without windows of its own.
	App    string
	Bundle string
	// Unsettled marks a process that may yet turn out to be an app: its
	// executable lives in an app bundle, but it has not shown itself as an
	// app so far, as one that is still starting has not.
	Unsettled bool
}

var remoteDebuggingPort = regexp.MustCompile(`--remote-debugging-port[= ]+(\d+)`)

// debugs reports whether the process was told to serve the Chrome DevTools
// Protocol on port: a debugger endpoint, not something to open.
func (p Process) debugs(port int) bool {
	for _, m := range remoteDebuggingPort.FindAllStringSubmatch(p.Args, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && n == port {
			return true
		}
	}
	return false
}

// probeCDP reports whether port answers as a DevTools endpoint, for an app
// that turned debugging on from its own code rather than its arguments.
func probeCDP(ctx context.Context, port int) bool {
	devTools, _ := askDevTools(ctx, port)
	return devTools
}

// metroBrowser is how Metro, the React Native bundler, names itself. It serves
// the DevTools version on the same port as the web build, so it is a dev server
// to link, not a debugger.
const metroBrowser = "Mobile JavaScript"

// askDevTools asks port for its DevTools version, which browsers and runtime
// inspectors both serve. answered is false when the port gave no HTTP answer.
func askDevTools(ctx context.Context, port int) (devTools, answered bool) {
	return askDevToolsAt(ctx, webProbeClient, fmt.Sprintf("http://localhost:%d", port))
}

func askDevToolsAt(ctx context.Context, client *http.Client, base string) (devTools, answered bool) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/json/version", nil)
	if err != nil {
		return false, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, true
	}
	var version struct {
		Browser  string `json:"Browser"`
		Protocol string `json:"Protocol-Version"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&version)
	return err == nil && version.Protocol != "" && version.Browser != metroBrowser, true
}

// Focus brings the desktop app the environment names to the front.
func (e Environment) Focus(ctx context.Context) error {
	if e.Kind != KindApp || e.pid <= 0 {
		return ErrAppGone
	}
	return focusApp(ctx, e.pid, e.bundle)
}
