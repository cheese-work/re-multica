package connectedapps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/util"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jwt"
)

const firebaseSlug = "firebase-crashlytics"

var (
	firebaseAndroidID  = regexp.MustCompile(`^1:([0-9]+):android:[0-9a-f]+$`)
	firebaseIssueID    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	firebaseEmail      = regexp.MustCompile(`[\w.+-]+@[\w-]+\.[\w.-]+`)
	firebaseControl    = regexp.MustCompile(`[[:cntrl:]]`)
	firebaseMainThread = regexp.MustCompile(`^main($|\s*\()`)
)

func firebaseConnector(getenv func(string) string) (Connector, bool) {
	c := Connector{
		Slug: firebaseSlug, Name: "Firebase Crashlytics", Category: "data", RunReadable: true,
		client:      firebaseServiceClient(getenv("MULTICA_FIREBASE_SERVICE_ACCOUNT_JSON"), connectorHTTP),
		WorkspaceID: strings.ToLower(strings.TrimSpace(getenv("MULTICA_FIREBASE_WORKSPACE_ID"))),
	}
	app := firebaseAndroidID.FindStringSubmatch(strings.TrimSpace(getenv("MULTICA_FIREBASE_ANDROID_APP_ID")))
	_, workspaceErr := util.ParseUUID(c.WorkspaceID)
	if len(app) == 0 || workspaceErr != nil || c.client == nil {
		return c, false
	}
	appID, parent := app[0], "/projects/"+app[1]
	crashApp := "https://firebasecrashlytics.googleapis.com/v1alpha" + parent + "/apps/" + appID
	stack := func(ctx context.Context, get Get, _ time.Time, issue string) ([]Row, error) {
		return firebaseStack(ctx, get, crashApp, issue)
	}
	c.Queries = []Query{
		{
			Name: "get_android_app", Description: "Read the configured Firebase Android app.",
			Fields: firebaseFields("app_id", "package_name"),
			Run: func(ctx context.Context, get Get, _ time.Time) ([]Row, error) {
				var response struct{ AppID, PackageName string }
				err := get(ctx, "https://firebase.googleapis.com/v1beta1"+parent+"/androidApps/"+appID, nil, &response)
				if err != nil {
					return nil, err
				}
				if response.AppID != appID || response.PackageName == "" {
					return nil, errors.New("firebase-crashlytics: configured app was missing from the response")
				}
				return []Row{{"app_id": appID, "package_name": firebaseClean(response.PackageName)}}, nil
			},
		},
		{
			Name: "list_crashlytics_issues", Description: "Read up to ten top crash, exception or ANR issues from the last seven days.",
			Fields: append(firebaseFields("issue_id", "error_type", "tags"), Field{Name: "event_count", Type: "number"}),
			Run: func(ctx context.Context, get Get, _ time.Time) ([]Row, error) {
				return firebaseIssues(ctx, get, crashApp, url.Values{"page_size": {"10"}})
			},
		},
		{
			Name: "get_crashlytics_stack", Description: "Read one retained event with stacks. Supply an issue_id from list_crashlytics_issues or omit it to try the top eight ANRs from the last seven days. Identical traces share a frame list. Shortened stacks show an omission count.",
			Fields:    append(firebaseFields("issue_id", "event_time", "device", "os", "app_version", "process_state", "tags", "stack"), Field{Name: "thread_count", Type: "number"}),
			Run:       func(ctx context.Context, get Get, now time.Time) ([]Row, error) { return stack(ctx, get, now, "") },
			inputName: "issue_id", inputPattern: firebaseIssueID, runWithInput: stack,
		},
	}
	return c, true
}

// The credential belongs to the server. Explicit service-account credentials
// keep this connector independent of Firebase CLI and ambient Google logins.
func firebaseServiceClient(raw string, upstream *http.Client) *http.Client {
	client, _ := googleServiceClient(raw, upstream, "firebase")
	return client
}

func googleServiceClient(raw string, upstream *http.Client, scope string) (*http.Client, string) {
	var key struct {
		Type       string
		Email      string `json:"client_email"`
		PrivateKey string `json:"private_key"`
		KeyID      string `json:"private_key_id"`
	}
	if json.Unmarshal([]byte(raw), &key) != nil || key.Type != "service_account" || key.Email == "" || key.PrivateKey == "" {
		return nil, ""
	}
	credentials := jwt.Config{
		Email: key.Email, PrivateKey: []byte(key.PrivateKey), PrivateKeyID: key.KeyID,
		Scopes:   []string{"https://www.googleapis.com/auth/" + scope},
		TokenURL: "https://oauth2.googleapis.com/token",
	}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, upstream)
	client := *upstream
	client.Transport = &oauth2.Transport{Source: credentials.TokenSource(ctx), Base: upstream.Transport}
	return &client, key.Email
}

func firebaseFields(names ...string) []Field {
	fields := make([]Field, 0, len(names))
	for _, name := range names {
		fields = append(fields, Field{Name: name, Type: "string"})
	}
	return fields
}

func firebaseIssues(ctx context.Context, get Get, app string, query url.Values) ([]Row, error) {
	var report struct {
		Groups []struct {
			Issue   struct{ ID, ErrorType, Title, Subtitle string }
			Metrics []struct {
				EventsCount int64 `json:",string"`
			}
		}
	}
	if err := get(ctx, app+"/reports/topIssues", query, &report); err != nil {
		return nil, err
	}
	rows := []Row{}
	for _, group := range report.Groups {
		issue := group.Issue
		if !firebaseIssueID.MatchString(issue.ID) {
			continue
		}
		var count int64
		if len(group.Metrics) > 0 {
			count = group.Metrics[0].EventsCount
		}
		rows = append(rows, Row{"issue_id": issue.ID, "error_type": firebaseClean(issue.ErrorType),
			"event_count": count, "tags": firebaseTags(issue.Title + "\n" + issue.Subtitle)})
	}
	return rows, nil
}

type firebaseTrace struct {
	Name, ExceptionMessage string
	Crashed, Blamed        bool
	Frames                 []struct {
		Symbol, File string
		Line         int64 `json:",string"`
	}
}

type firebaseEvent struct {
	EventTime                        time.Time
	Device, OperatingSystem, Version struct{ DisplayName string }
	ProcessState                     string
	Issue                            struct{ ErrorType string }
	Threads, Exceptions              []firebaseTrace
}

func firebaseStack(ctx context.Context, get Get, app, issue string) ([]Row, error) {
	candidates := []Row{{"issue_id": issue}}
	if issue == "" {
		var err error
		candidates, err = firebaseIssues(ctx, get, app, url.Values{"page_size": {"8"}, "filter.issue.error_types": {"ANR"}})
		if err != nil || len(candidates) == 0 {
			return candidates, err
		}
	}
	query := url.Values{
		"page_size": {"3"},
		"fields":    {"events(eventTime,device(displayName),operatingSystem(displayName),version(displayName),processState,issue(errorType),threads(name,crashed,blamed,frames(symbol,file,line)),exceptions(exceptionMessage,frames(symbol,file,line)))"},
	}
	for _, candidate := range candidates {
		id := candidate["issue_id"].(string)
		query.Set("filter.issue.id", id)
		var response struct{ Events []firebaseEvent }
		if err := get(ctx, app+"/events", query, &response); err != nil {
			return nil, err
		}
		if issue != "" && len(response.Events) == 0 {
			return []Row{}, nil
		}
		for _, event := range response.Events {
			if row, ok := firebaseEventRow(event, id, issue == ""); ok {
				return []Row{row}, nil
			}
		}
	}
	return nil, errors.New("firebase-crashlytics: retained samples have no usable stack within the output limit")
}

// The allowlist and fixed tags follow the ANR export in tevo-vitals-data PR 40.
func firebaseEventRow(event firebaseEvent, issue string, expectANR bool) (Row, bool) {
	labels := map[string][]string{}
	priority := map[string]bool{}
	var stacks []string
	var tagText strings.Builder
	hasThreadFrames := false
	for i, trace := range slices.Concat(event.Threads, event.Exceptions) {
		label := "Exception"
		if i < len(event.Threads) {
			label = fmt.Sprintf("Thread thread-%d", i+1)
			hasThreadFrames = hasThreadFrames || len(trace.Frames) > 0
			if firebaseMainThread.MatchString(trace.Name) {
				label = "Thread main"
			}
		}
		if trace.Crashed {
			label += " (crashed)"
		}
		if trace.Blamed {
			label += " (blamed)"
		}
		fmt.Fprintln(&tagText, trace.ExceptionMessage)
		var frames strings.Builder
		for _, frame := range trace.Frames {
			fmt.Fprintln(&tagText, frame.Symbol)
			fmt.Fprint(&frames, "  at "+firebaseClean(frame.Symbol))
			if frame.File != "" {
				fmt.Fprintf(&frames, " (%s:%d)", firebaseClean(path.Base(strings.ReplaceAll(frame.File, "\\", "/"))), frame.Line)
			}
			fmt.Fprintln(&frames)
		}
		key := frames.String()
		if labels[key] == nil {
			stacks = append(stacks, key)
		}
		labels[key] = append(labels[key], label)
		priority[key] = priority[key] || trace.Crashed || trace.Blamed || firebaseMainThread.MatchString(trace.Name)
	}
	if (expectANR || event.Issue.ErrorType == "ANR") && !hasThreadFrames {
		return nil, false
	}
	row := Row{
		"issue_id": issue, "thread_count": int64(len(event.Threads)), "event_time": event.EventTime.UTC().Format(time.RFC3339),
		"device": firebaseClean(event.Device.DisplayName), "os": firebaseClean(event.OperatingSystem.DisplayName),
		"app_version": firebaseClean(event.Version.DisplayName), "process_state": firebaseClean(event.ProcessState),
		"tags": firebaseTags(tagText.String()),
	}
	// Collapse identical stacks first. On overflow limit only ordinary workers.
	for _, depth := range []int{maxResultBytes, 8, 4, 2, 1, 0} {
		var stack strings.Builder
		shown := false
		for _, frames := range stacks {
			fmt.Fprintln(&stack, strings.Join(labels[frames], ", "))
			lines := strings.SplitAfter(frames, "\n")
			shown = shown || frames != "" && (priority[frames] || depth > 0)
			if len(lines)-1 > depth && !priority[frames] {
				fmt.Fprintf(&stack, "%s  [%d frames omitted]\n", strings.Join(lines[:depth], ""), len(lines)-1-depth)
			} else {
				stack.WriteString(frames)
			}
		}
		row["stack"] = stack.String()
		raw, _ := json.MarshalIndent(row, "    ", "  ")
		if len(raw) < maxResultBytes-512 {
			return row, shown
		}
	}
	return nil, false
}

func firebaseClean(s string) string {
	return firebaseControl.ReplaceAllString(firebaseEmail.ReplaceAllString(s, "<email>"), " ")
}

func firebaseTags(s string) string {
	var tags []string
	if strings.Contains(s, "c2dm.intent.RECEIVE") || strings.Contains(s, "FirebaseInstanceIdReceiver") {
		tags = append(tags, "FCM-RECEIVER")
	}
	if strings.Contains(strings.ToLower(s), "input dispatching timed out") {
		tags = append(tags, "INPUT-DISPATCH")
	}
	if strings.Contains(s, "nativePollOnce") {
		tags = append(tags, "nativePollOnce")
	}
	return strings.Join(tags, " ")
}
