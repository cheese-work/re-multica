package connectedapps

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"time"

	"github.com/multica-ai/multica/server/internal/util"
)

// GA4 is deliberately outside the run gateway and metric collector.
// Access discovery exposes metadata only, before a Numbers room link exists.
type GA4 struct {
	connector Connector
	email     string
}

type GA4Property struct {
	Account     string `json:"account"`
	Property    string `json:"property"`
	DisplayName string `json:"display_name"`
}

type GA4Access struct {
	Email      string        `json:"email"`
	Properties []GA4Property `json:"properties"`
	Partial    bool          `json:"partial,omitempty"`
}

func GA4FromEnv() *GA4 {
	return newGA4(os.Getenv("MULTICA_GA4_WORKSPACE_ID"), os.Getenv("MULTICA_GA4_SERVICE_ACCOUNT_JSON"), connectorHTTP)
}

func newGA4(workspace, raw string, upstream *http.Client) *GA4 {
	client, email := googleServiceClient(raw, upstream, "analytics.readonly")
	if _, err := util.ParseUUID(workspace); err != nil || client == nil || email == "" || firebaseEmail.FindString(email) != email || credentialShape.MatchString(email) {
		return nil
	}
	return &GA4{Connector{Slug: "ga4", WorkspaceID: workspace, BaseURL: "https://analyticsadmin.googleapis.com/v1beta", client: client}, email}
}

var gaAccount = regexp.MustCompile(`^accounts/[1-9][0-9]*$`)
var gaProperty = regexp.MustCompile(`^properties/[1-9][0-9]*$`)
var ErrGA4Unavailable = errors.New("GA4 not configured")

// ViewerEmail is scoped to the configured workspace and makes no network request.
func (g *GA4) ViewerEmail(workspace string) string {
	if g == nil || workspace != g.connector.WorkspaceID {
		return ""
	}
	return g.email
}

func (g *GA4) Check(ctx context.Context, workspace string) (*GA4Access, error) {
	if g.ViewerEmail(workspace) == "" {
		return nil, ErrGA4Unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	result := &GA4Access{Email: g.email, Properties: []GA4Property{}}
	q := url.Values{"pageSize": {"200"}}
	for range 10 {
		var page struct {
			AccountSummaries []struct {
				Account           string
				PropertySummaries []struct{ Property, DisplayName string }
			}
			NextPageToken string
		}
		if err := g.connector.get(ctx, "/accountSummaries", q, &page); err != nil {
			if len(result.Properties) > 0 {
				result.Partial = true
				return result, nil
			}
			return nil, err
		}
		for _, account := range page.AccountSummaries {
			for _, p := range account.PropertySummaries {
				if !gaAccount.MatchString(account.Account) || !gaProperty.MatchString(p.Property) || p.DisplayName == "" || len(p.DisplayName) > 512 || credentialShape.MatchString(p.DisplayName) || firebaseControl.MatchString(p.DisplayName) {
					return nil, errors.New("invalid GA4 property")
				}
				if len(result.Properties) >= 1000 {
					return nil, errors.New("too many GA4 properties")
				}
				result.Properties = append(result.Properties, GA4Property{account.Account, p.Property, p.DisplayName})
			}
		}
		if page.NextPageToken == "" {
			return result, nil
		}
		q.Set("pageToken", page.NextPageToken)
	}
	return nil, errors.New("too many GA4 pages")
}
