package localenv

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const probeTimeout = time.Second

// webProbeClient asks a port on this machine whether it is a web server. The
// certificate of a local dev server is self-signed, and nothing is sent to it,
// so it is not verified. A redirect is already an HTTP answer.
var webProbeClient = &http.Client{
	Transport:     &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// webDevTools is what probeWeb returns for a debugger endpoint. It answers
// HTTP like a web server, but whoever reaches it drives the process, so it is
// neither listed nor bridged.
const webDevTools = "devtools"

// probeWeb returns the scheme port answers on loopback, whatever the status,
// webDevTools for a debugger, or "" while it cannot tell. HTTPS goes first:
// many TLS servers also answer plain HTTP, with an error saying to use HTTPS.
// Debuggers speak plain HTTP only, so only that answer is asked about, and a
// port that does not say is not linked on a guess.
func probeWeb(ctx context.Context, port int) string {
	if answers(ctx, fmt.Sprintf("https://localhost:%d/", port)) {
		return "https"
	}
	if !answers(ctx, fmt.Sprintf("http://localhost:%d/", port)) {
		return ""
	}
	switch devTools, answered := askDevTools(ctx, port); {
	case !answered:
		return ""
	case devTools:
		return webDevTools
	}
	return "http"
}

func answers(ctx context.Context, url string) bool {
	return answersWith(ctx, webProbeClient, url)
}

func answersWith(ctx context.Context, client *http.Client, url string) bool {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

// webSchemes returns the scheme of each listening pid and port that answers as
// a web server, probing the ports together so a hung one does not hold up the
// rest. An answer is remembered while the pid keeps the port; a port that did
// not answer may still be starting, so it is asked again per its recheck.
func (d *Detector) webSchemes(ctx context.Context, keys [][2]int) map[[2]int]string {
	d.mu.Lock()
	live := make(map[[2]int]bool, len(keys))
	var ask [][2]int
	for _, k := range keys {
		if live[k] {
			continue
		}
		live[k] = true
		if d.web[k] != "" {
			continue
		}
		check := d.webChecks[k]
		if check == nil {
			check = &recheck{}
			d.webChecks[k] = check
		}
		if check.due() {
			ask = append(ask, k)
		}
	}
	d.mu.Unlock()

	learned := make([]string, len(ask))
	var wg sync.WaitGroup
	for i, k := range ask {
		wg.Add(1)
		go func() {
			defer wg.Done()
			learned[i] = d.webScheme(ctx, k[1])
		}()
	}
	wg.Wait()

	d.mu.Lock()
	defer d.mu.Unlock()
	for i, k := range ask {
		if learned[i] != "" {
			d.web[k] = learned[i]
			delete(d.webChecks, k)
		}
	}
	for k := range d.web {
		if !live[k] {
			delete(d.web, k)
		}
	}
	for k := range d.webChecks {
		if !live[k] {
			delete(d.webChecks, k)
		}
	}
	out := make(map[[2]int]string, len(d.web))
	for k, scheme := range d.web {
		out[k] = scheme
	}
	return out
}
