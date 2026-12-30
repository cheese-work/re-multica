package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

const (
	enrollmentFlag = "enroll"
	enrollmentPath = "/auth/cli-login/enrollment"
	enrollmentTTL  = 5 * time.Minute
	enrollmentPoll = 2 * time.Second
)

var enrollmentMatchCode = regexp.MustCompile(`^[A-Z2-7]{8}$`)

func addEnrollmentLoginFlag(cmd *cobra.Command) {
	cmd.Flags().Bool(enrollmentFlag, false, "Request machine enrollment")
	_ = cmd.Flags().MarkHidden(enrollmentFlag)
	for _, other := range []string{remoteLoginFlag, "token", callbackHostFlag} {
		cmd.MarkFlagsMutuallyExclusive(enrollmentFlag, other)
	}
}

func runEnrollmentLogin(cmd *cobra.Command, args []string) error {
	workspace, err := uuid.Parse(strings.TrimSpace(cli.FlagOrEnv(cmd, "workspace-id", "MULTICA_WORKSPACE_ID", "")))
	if err != nil || workspace == uuid.Nil || len(args) != 0 {
		return errors.New("Run 'multica login --enroll --workspace-id <workspace UUID>'")
	}
	serverURL, appURL := tryResolveHumanServerURL(cmd), tryResolveAppURL(cmd)
	if !validEnrollmentURL(serverURL) || !validEnrollmentURL(appURL) {
		return errors.New("Set MULTICA_SERVER_URL and MULTICA_APP_URL to your server and app HTTPS URLs, then run enrollment again (HTTP is allowed on loopback)")
	}
	hostname, err := os.Hostname()
	hostname = strings.TrimSpace(hostname)
	if err != nil || hostname == "" || len(hostname) > 128 || strings.ContainsFunc(hostname, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return errors.New("Set a hostname with 1–128 printable bytes, then run enrollment again")
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	client := cli.NewAPIClient(serverURL, "", "")
	// Redirects can replay a POST body to a different endpoint.
	client.HTTPClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errors.New("enrollment endpoint redirected")
	}
	var start struct {
		RequestID    string `json:"request_id"`
		MatchCode    string `json:"match_code"`
		DeviceSecret string `json:"device_secret"`
	}
	if err := postEnrollment(ctx, client, "/start", map[string]string{
		"workspace_id": workspace.String(), "host_label": hostname,
	}, &start); err != nil {
		return err
	}
	requestID, err := uuid.Parse(start.RequestID)
	if err != nil || requestID == uuid.Nil || !enrollmentMatchCode.MatchString(start.MatchCode) || start.DeviceSecret == "" {
		return errors.New("The server returned an invalid enrollment response. Check the server version and run enrollment again")
	}
	link := appURL + "/cli/authorize?request_id=" + requestID.String() + "&workspace_id=" + workspace.String()
	fmt.Fprintf(cmd.ErrOrStderr(), "Open this link and compare the match code before approving:\n  %s\nMatch code: %s\n", link, start.MatchCode)

	wait, cancel := context.WithTimeout(ctx, enrollmentTTL)
	defer cancel()
	timer := time.NewTimer(enrollmentPoll)
	defer timer.Stop()
	for {
		select {
		case <-wait.Done():
			return enrollmentContextError(wait.Err())
		case <-timer.C:
		}
		var poll struct {
			Status string `json:"status"`
		}
		if err := postEnrollment(wait, client, "/poll", map[string]string{"device_secret": start.DeviceSecret}, &poll); err != nil {
			return err
		}
		switch poll.Status {
		case "pending":
			timer.Reset(enrollmentPoll)
		case "approved":
			return errors.New("Enrollment was approved, but this server cannot issue a machine credential yet. Use 'multica login' for user sign-in")
		case "denied":
			return errors.New("Enrollment was denied. Contact a workspace admin before trying again")
		case "expired":
			return enrollmentContextError(context.DeadlineExceeded)
		default:
			return errors.New("The server returned an unknown enrollment status. Check the server version and run enrollment again")
		}
	}
}

func validEnrollmentURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() != "" && u.User == nil && !strings.Contains(raw, "#") && u.RawQuery == "" && !u.ForceQuery &&
		(u.Scheme == "https" || (u.Scheme == "http" && callbackHostIsLoopback(u.Hostname())))
}

func enrollmentContextError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("Enrollment expired. Run enrollment again and approve the new request within five minutes")
	}
	return errors.New("Enrollment was interrupted. Run enrollment again for a new request")
}

func postEnrollment(ctx context.Context, client *cli.APIClient, path string, body map[string]string, out any) error {
	requestCtx, cancel := cli.APIContext(ctx)
	defer cancel()
	err := client.PostJSON(requestCtx, enrollmentPath+path, body, out)
	if ctx.Err() != nil {
		return enrollmentContextError(ctx.Err())
	}
	if err == nil {
		return nil
	}
	// Never propagate the raw error, even in debug mode. The response body
	// can echo the submitted device secret.
	var apiErr *cli.HTTPError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case http.StatusNotFound:
			return errors.New("Enrollment request unavailable or not supported by this server. Check the server and workspace ID before trying again")
		case http.StatusTooManyRequests:
			return errors.New("Enrollment was rate limited. Wait a minute before running enrollment again")
		}
	}
	return errors.New("Could not complete the enrollment request. Check your connection and server URL, then run enrollment again")
}
