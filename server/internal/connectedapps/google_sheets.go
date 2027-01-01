package connectedapps

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/util"
)

const sheetsSlug = "google-sheets-readonly"

var (
	sheetsSpreadsheetID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	sheetsPackageName   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)
)

func googleSheetsConnector(getenv func(string) string) (Connector, bool) {
	c := Connector{
		Slug: sheetsSlug, Name: "Google Sheets (read-only)", Category: "data", RunReadable: true,
		WorkspaceID: strings.ToLower(strings.TrimSpace(getenv("MULTICA_GOOGLE_SHEETS_WORKSPACE_ID"))),
		BaseURL:     "https://sheets.googleapis.com",
	}
	id := strings.TrimSpace(getenv("MULTICA_GOOGLE_SHEETS_SPREADSHEET_ID"))
	cellRange := strings.TrimSpace(getenv("MULTICA_GOOGLE_SHEETS_RANGE"))
	if _, err := util.ParseUUID(c.WorkspaceID); err != nil || !sheetsSpreadsheetID.MatchString(id) || cellRange == "" {
		return c, false
	}
	c.client = sheetsServiceClient(getenv("MULTICA_GOOGLE_SHEETS_SERVICE_ACCOUNT_JSON"), connectorHTTP)
	if c.client == nil {
		return c, false
	}
	path := "/v4/spreadsheets/" + id + "/values/" + url.PathEscape(cellRange)
	fields := []Field{{Name: "package_name", Type: "string"}, {Name: "active", Type: "boolean"}}
	c.Queries = []Query{{
		Name: "get_pilot_row", Description: "Read one app status row from the configured values-only range.",
		Fields: fields,
		Run: func(ctx context.Context, get Get, _ time.Time) ([]Row, error) {
			var response struct {
				Values [][]any `json:"values"`
			}
			options := url.Values{"majorDimension": {"ROWS"}, "valueRenderOption": {"UNFORMATTED_VALUE"}}
			if err := get(ctx, path, options, &response); err != nil {
				return nil, err
			}
			return sheetsPilotRow(response.Values, fields)
		},
	}}
	return c, true
}

func sheetsServiceClient(raw string, upstream *http.Client) *http.Client {
	client, _ := googleServiceClient(raw, upstream, "spreadsheets.readonly")
	return client
}

func sheetsPilotRow(values [][]any, fields []Field) ([]Row, error) {
	drift := errors.New("google-sheets-readonly: expected a header and one app status row matching the pilot schema")
	if len(values) != 2 {
		return nil, drift
	}
	row := Row{}
	for i, header := range values[0] {
		for _, field := range fields {
			if header != field.Name {
				continue
			}
			if _, duplicate := row[field.Name]; duplicate || i >= len(values[1]) || !fieldAccepts(field, values[1][i]) {
				return nil, drift
			}
			row[field.Name] = values[1][i]
		}
	}
	// Restrict the string column to package identifiers and keep arbitrary
	// text from appearing in this query's output.
	name, _ := row["package_name"].(string)
	if len(row) != len(fields) || len(name) > 255 || !sheetsPackageName.MatchString(name) {
		return nil, drift
	}
	return []Row{row}, nil
}
