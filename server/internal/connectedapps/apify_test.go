package connectedapps

import (
	"encoding/json"
	"strings"
	"testing"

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
	raw := json.RawMessage(`{"content":[{"type":"text","text":"secret reviewer"}],"structuredContent":{"runId":"run1","storages":{"dataset":{"id":"data1"}},"items":[{"url":"https://example.org/ad","date":"2026-12-26","userName":"private","avatar":"private","profileUrl":"private","token":"secret"}]},"_meta":{"secret":"secret"}}`)
	out := string(g.result(raw, "account", "secret"))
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
		out := string(g.result(json.RawMessage(raw), "a", "token"))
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
