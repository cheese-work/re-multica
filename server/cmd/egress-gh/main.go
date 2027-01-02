// egress-gh is built as gh for an isolated run. Its only transport is the
// run's broker socket. The broker authorizes every request independently.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const usage = "usage: gh api repos/OWNER/REPO[/pulls[/NUMBER]] [-X GET] | gh api repos/OWNER/REPO/pulls -X POST --input -"

func main() {
	if err := run(os.Args[1:], os.Getenv("RC_EGRESS_SOCKET"), os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "gh:", err)
		os.Exit(1)
	}
}

func run(args []string, socket string, stdin io.Reader, stdout io.Writer) error {
	if len(args) < 2 || args[0] != "api" {
		return errors.New(usage)
	}
	path := "/" + strings.TrimPrefix(args[1], "/")
	if !strings.HasPrefix(path, "/repos/") || strings.ContainsAny(path, "?#") {
		return errors.New(usage)
	}
	method := http.MethodGet
	var body io.Reader
	switch {
	case len(args) == 2:
	case len(args) == 4 && isMethodFlag(args[2]) && args[3] == "GET":
	case len(args) == 6 && isMethodFlag(args[2]) && args[3] == "POST" && args[4] == "--input" && args[5] == "-":
		method, body = http.MethodPost, stdin
	default:
		return errors.New(usage)
	}
	if !filepath.IsAbs(socket) {
		return errors.New("broker socket unavailable")
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   35 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequest(method, "http://egress"+path, body)
	if err != nil {
		return errors.New(usage)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("broker request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		return fmt.Errorf("broker refused request (HTTP %d)", res.StatusCode)
	}
	if _, err := io.Copy(stdout, res.Body); err != nil {
		return errors.New("broker response could not be written")
	}
	_, err = fmt.Fprintln(stdout)
	if err != nil {
		return errors.New("broker response could not be written")
	}
	return nil
}

func isMethodFlag(flag string) bool { return flag == "-X" || flag == "--method" }
