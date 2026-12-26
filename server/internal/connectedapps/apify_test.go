package connectedapps

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestApifyGuard(t *testing.T) {
	g := newApifyGuard()
	valid := map[string]any{"actor": "apify/facebook-ads-scraper", "input": map[string]any{"resultsLimit": float64(3), "startUrls": []any{map[string]any{"url": "https://www.facebook.com/ads/library/?id=123"}}}, "callOptions": map[string]any{"maxItems": float64(3), "maxTotalChargeUsd": 0.1}}
	if !g.allow("call-actor", valid, "account") {
		t.Fatal("valid call refused")
	}
	for _, name := range []string{"delete-dataset", "run-code", "call-actor-mcp-tool"} {
		if g.allow(name, valid, "account") {
			t.Fatal(name)
		}
	}
	input := valid["input"].(map[string]any)
	for _, n := range []float64{0, -1, 101, 1.5} {
		input["resultsLimit"] = n
		if g.allow("call-actor", valid, "account") {
			t.Fatal(n)
		}
	}
	delete(input, "resultsLimit")
	if g.allow("call-actor", valid, "account") {
		t.Fatal("missing limit")
	}
	input["resultsLimit"] = float64(3)
	valid["actor"] = "other/actor"
	if g.allow("call-actor", valid, "account") {
		t.Fatal("unknown actor")
	}
	if g.allow("get-dataset-items", map[string]any{"datasetId": "private", "limit": float64(3)}, "account") {
		t.Fatal("private dataset")
	}
	raw := json.RawMessage(`{"content":[{"type":"text","text":"secret reviewer"}],"structuredContent":{"runId":"run1","storages":{"datasets":{"default":{"id":"data1"}}},"items":[{"url":"https://example.org/ad","date":"2026-12-26","userName":"private","avatar":"private","profileUrl":"private","token":"secret"}]},"_meta":{"secret":"secret"}}`)
	out := string(g.result(raw, "account", "secret", map[string]any{"actor": "apify/facebook-ads-scraper"}))
	if strings.Contains(out, "private") || strings.Contains(out, "secret") || strings.Contains(out, "reviewer") {
		t.Fatal(out)
	}
	if !strings.Contains(out, "https://example.org/ad") || !strings.Contains(out, "2026-12-26") {
		t.Fatal(out)
	}
	if !g.allow("get-dataset-items", map[string]any{"datasetId": "data1", "limit": float64(3)}, "account") {
		t.Fatal("own dataset refused")
	}
	if g.allow("get-dataset-items", map[string]any{"datasetId": "data1", "limit": float64(3)}, "other") {
		t.Fatal("cross account")
	}
}
func TestBuiltinRemoteGuardContract(t *testing.T) {
	for _, app := range BuiltinRemoteApps {
		if app.Slug != "mobbin" && (app.guard == nil || !app.TeamOnly()) {
			t.Fatalf("unguarded builtin %s", app.Slug)
		}
	}
}

func TestApifyGuardBoundaries(t *testing.T) {
	for _, app := range BuiltinRemoteApps {
		if app.Slug == "apify" {
			svc := &Service{remote: &remoteSupport{apps: map[string]RemoteApp{"apify": app}}}
			if _, err := svc.BeginRemoteConnect(t.Context(), "apify", ScopePersonal, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}, "", false); err == nil {
				t.Fatal("personal connect admitted")
			}
			if _, err := svc.resolveRemoteAccount(t.Context(), pgtype.UUID{}, pgtype.UUID{}, "apify", ScopePersonal); err != ErrAccountMissing {
				t.Fatal(err)
			}
		}
	}
	g := newApifyGuard()
	for _, raw := range []string{`not json`, `{"isError":true,"content":[{"type":"text","text":"token reviewer"}]}`, `{"content":[{"type":"text","text":"token reviewer"}]}`} {
		out := string(g.result(json.RawMessage(raw), "a", "token", nil))
		if strings.Contains(out, "reviewer") || strings.Contains(out, "token") || !strings.Contains(out, `"isError":true`) {
			t.Fatal(out)
		}
	}
	for actor, field := range apifyActors {
		host := "play.google.com/store/apps/details?id=com.example.app"
		if actor == "apify/facebook-ads-scraper" {
			host = "www.facebook.com/ads/library/?id=1"
		}
		if actor == "lexis-solutions/google-ads-scraper" {
			host = "adstransparency.google.com/advertiser/AR123"
		}
		input := map[string]any{field: float64(3), "startUrls": []any{map[string]any{"url": "https://" + host}}}
		if actor == "webdatalabs/google-play-reviews-scraper" {
			input["includeAuthorNames"] = false
		}
		args := map[string]any{"actor": actor, "input": input, "callOptions": map[string]any{"maxItems": float64(3), "maxTotalChargeUsd": 0.1}}
		if !g.allow("call-actor", args, "a") {
			t.Fatal(actor)
		}
		input["cookies"] = "private"
		if g.allow("call-actor", args, "a") {
			t.Fatal("cookies")
		}
		delete(input, "cookies")
		options := args["callOptions"].(map[string]any)
		options["maxTotalChargeUsd"] = 0.2
		if g.allow("call-actor", args, "a") {
			t.Fatal("excess charge cap")
		}
		delete(args, "callOptions")
		if g.allow("call-actor", args, "a") {
			t.Fatal("missing charge cap")
		}
	}
}

// Published field shapes, with synthetic values only:
// https://github.com/apify/apify-mcp-server/blob/f55e411d/src/tools/actors/actor_run_response.ts
// https://apify.com/{actor} (the four publishers' Output / README samples).
func TestApifyPublishedActorRoundTrip(t *testing.T) {
	for _, tt := range []struct{ actor, row, linkField, link, dateField, date string }{
		{"automation-lab/google-play-app-catalog-details", `{"appId":"com.example.app","title":"Example App","appUrl":"https://play.google.com/store/apps/details?id=com.example.app","scrapedAt":"2026-12-26T12:00:00.000Z"}`, "appUrl", "https://play.google.com/store/apps/details?id=com.example.app", "scrapedAt", "2026-12-26T12:00:00.000Z"},
		{"webdatalabs/google-play-reviews-scraper", `{"appId":"com.example.app","reviewDate":"2026-12-26T12:00:00.000Z","rating":4,"userName":"private reviewer","userImage":"https://example.org/private","profileUrl":"https://example.org/profile","text":"private reviewer"}`, "sourceUrl", "https://play.google.com/store/apps/details?id=com.example.app", "reviewDate", "2026-12-26T12:00:00.000Z"},
		{"apify/facebook-ads-scraper", `{"inputUrl":"https://www.facebook.com/ads/library/?view_all_page_id=12345","adArchiveID":"123456789012345","startDate":1798286400,"startDateFormatted":"2026-12-26T12:00:00.000Z","snapshot":{"pageName":"Example Publisher","pageProfilePictureUrl":"https://example.org/private"}}`, "sourceUrl", "https://www.facebook.com/ads/library/?id=123456789012345", "startDateFormatted", "2026-12-26T12:00:00.000Z"},
		{"lexis-solutions/google-ads-scraper", `{"advertiserName":"Example Publisher","url":"https://adstransparency.google.com/advertiser/AR123/creative/CR123","firstShownAt":"1798286400","lastShownAt":"1798286400"}`, "url", "https://adstransparency.google.com/advertiser/AR123/creative/CR123", "firstShownAt", "1798286400"},
	} {
		t.Run(tt.actor, func(t *testing.T) {
			g := newApifyGuard()
			host := "play.google.com/store/apps/details?id=com.example.app"
			if tt.actor == "apify/facebook-ads-scraper" {
				host = "www.facebook.com/ads/library/?id=12345"
			}
			if tt.actor == "lexis-solutions/google-ads-scraper" {
				host = "adstransparency.google.com/advertiser/AR123"
			}
			input := map[string]any{apifyActors[tt.actor]: float64(3), "startUrls": []any{map[string]any{"url": "https://" + host}}}
			if tt.actor == "webdatalabs/google-play-reviews-scraper" {
				input["includeAuthorNames"] = false
			}
			args := map[string]any{"actor": tt.actor, "input": input, "callOptions": map[string]any{"maxItems": float64(3), "maxTotalChargeUsd": 0.1}}
			if !g.allow("call-actor", args, "account") {
				t.Fatal("approved public Actor refused")
			}
			run := g.result(json.RawMessage(`{"structuredContent":{"runId":"run1","storages":{"datasets":{"default":{"id":"data1"}}}}}`), "account", "secret", map[string]any{"actor": tt.actor})
			var runReply struct {
				StructuredContent struct {
					Storages struct {
						Datasets struct{ Default struct{ ID string } }
					}
				}
			}
			if err := json.Unmarshal(run, &runReply); err != nil {
				t.Fatal(err)
			}
			if runReply.StructuredContent.Storages.Datasets.Default.ID != "data1" {
				t.Errorf("published dataset id lost: %s", run)
			}
			if !g.allow("get-dataset-items", map[string]any{"datasetId": "data1", "limit": float64(3)}, "account") {
				t.Error("dataset from approved run refused")
			}
			out := g.result(json.RawMessage(`{"structuredContent":{"datasetId":"data1","items":[`+tt.row+`]}}`), "account", "secret", map[string]any{"datasetId": "data1"})
			var reply struct {
				StructuredContent struct{ Items []map[string]any }
			}
			if err := json.Unmarshal(out, &reply); err != nil {
				t.Fatal(err)
			}
			if len(reply.StructuredContent.Items) != 1 {
				t.Fatalf("row lost: %s", out)
			}
			row := reply.StructuredContent.Items[0]
			if row[tt.linkField] != tt.link || row[tt.dateField] != tt.date {
				t.Errorf("source/date lost: %s", out)
			}
			if strings.Contains(string(out), "private") || strings.Contains(string(out), "secret") {
				t.Errorf("sensitive output: %s", out)
			}
			g.datasets["account:data1"] = apifyDataset{time.Now().Add(-time.Minute), tt.actor}
			if g.allow("get-dataset-items", map[string]any{"datasetId": "data1", "limit": float64(3)}, "account") {
				t.Fatal("expired capability admitted")
			}
		})
	}
}

func TestApifyProjectedDescriptor(t *testing.T) {
	raw := apifyDescriptor(json.RawMessage(`{"name":"call-actor","inputSchema":{"type":"object"},"outputSchema":{"type":"object","required":["summary","nextStep","actorId"]}}`))
	var tool map[string]any
	if err := json.Unmarshal(raw, &tool); err != nil {
		t.Fatal(err)
	}
	if _, ok := tool["outputSchema"]; ok {
		t.Fatalf("upstream schema retained after projection: %s", raw)
	}
	if tool["inputSchema"] == nil || tool["name"] != "call-actor" {
		t.Fatal(string(raw))
	}
}
