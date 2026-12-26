package connectedapps

import (
	"encoding/json"
	"math"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Apify exposes only bounded public-data Actors. Storage capabilities are
// account-scoped, short-lived and lost on restart (which fails closed).
type apifyGuard struct {
	mu       sync.Mutex
	datasets map[string]apifyDataset
}

type apifyDataset struct {
	expires time.Time
	actor   string
}

func newApifyGuard() *apifyGuard { return &apifyGuard{datasets: map[string]apifyDataset{}} }

var apifyActors = map[string]string{
	"automation-lab/google-play-app-catalog-details": "maxItems",
	"webdatalabs/google-play-reviews-scraper":        "maxReviews",
	"apify/facebook-ads-scraper":                     "resultsLimit",
	"lexis-solutions/google-ads-scraper":             "maxItems",
}

func apifyTool(name string) bool { return name == "call-actor" || name == "get-dataset-items" }
func bounded(v any, max float64) bool {
	n, ok := v.(float64)
	return ok && n > 0 && n <= max && math.Trunc(n) == n
}
func (g *apifyGuard) allow(name string, args map[string]any, account string) bool {
	if name == "get-dataset-items" {
		for k := range args {
			if k != "datasetId" && k != "limit" && k != "offset" {
				return false
			}
		}
		id, ok := args["datasetId"].(string)
		if !ok || !bounded(args["limit"], 100) {
			return false
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		return time.Now().Before(g.datasets[account+":"+id].expires)
	}
	if name != "call-actor" {
		return false
	}
	for k := range args {
		if k != "actor" && k != "input" && k != "callOptions" && k != "waitSecs" {
			return false
		}
	}
	actor, _ := args["actor"].(string)
	field, ok := apifyActors[actor]
	if !ok {
		return false
	}
	input, ok := args["input"].(map[string]any)
	if !ok || !bounded(input[field], 100) {
		return false
	}
	urls, ok := input["startUrls"].([]any)
	if !ok || len(urls) != 1 {
		return false
	}
	if actor == "webdatalabs/google-play-reviews-scraper" && input["includeAuthorNames"] != false {
		return false
	}
	// No credentials, cookies, webhooks, arbitrary proxy URLs or nested tasks.
	for k, v := range input {
		switch k {
		case "maxItems", "maxReviews", "resultsLimit":
			if k != field {
				return false
			}
		case "startUrls":
			urls, ok := v.([]any)
			if !ok || len(urls) != 1 {
				return false
			}
			item, ok := urls[0].(map[string]any)
			if !ok || len(item) != 1 {
				return false
			}
			s, _ := item["url"].(string)
			u, e := url.Parse(s)
			if e != nil || u.Scheme != "https" || u.User != nil {
				return false
			}
			host := "play.google.com"
			if actor == "apify/facebook-ads-scraper" {
				host = "www.facebook.com"
			}
			if actor == "lexis-solutions/google-ads-scraper" {
				host = "adstransparency.google.com"
			}
			if u.Host != host || (host == "play.google.com" && u.Path != "/store/apps/details") || (host == "www.facebook.com" && u.Path != "/ads/library/") {
				return false
			}
		case "includeAuthorNames":
			if actor != "webdatalabs/google-play-reviews-scraper" || v != false {
				return false
			}
		case "language", "country":
			s, ok := v.(string)
			if !ok || len(s) != 2 {
				return false
			}
		default:
			return false
		}
	}
	options, ok := args["callOptions"].(map[string]any)
	if !ok {
		return false
	}
	for k := range options {
		if k != "maxItems" && k != "maxTotalChargeUsd" {
			return false
		}
	}
	charge, ok := options["maxTotalChargeUsd"].(float64)
	return ok && charge > 0 && charge <= 0.1 && bounded(options["maxItems"], 100)
}

// Projection, rather than a blacklist, prevents unknown reviewer/credential
// fields and unstructured upstream errors from entering the model or logs.
func (g *apifyGuard) result(raw json.RawMessage, account, token string, args map[string]any) json.RawMessage {
	var envelope map[string]any
	if json.Unmarshal(raw, &envelope) != nil || envelope["isError"] == true {
		return json.RawMessage(`{"isError":true,"content":[{"type":"text","text":"Apify result unavailable"}]}`)
	}
	structured, ok := envelope["structuredContent"].(map[string]any)
	if !ok {
		return json.RawMessage(`{"isError":true,"content":[{"type":"text","text":"Apify structured result required"}]}`)
	}
	actor, _ := args["actor"].(string)
	if actor == "" {
		id, _ := args["datasetId"].(string)
		g.mu.Lock()
		actor = g.datasets[account+":"+id].actor
		g.mu.Unlock()
	}
	if storages, ok := structured["storages"].(map[string]any); ok {
		datasets, _ := storages["datasets"].(map[string]any)
		if dataset, ok := datasets["default"].(map[string]any); ok {
			if id, ok := dataset["id"].(string); ok && id != "" && (token == "" || !strings.Contains(id, token)) {
				g.mu.Lock()
				for key, expiry := range g.datasets {
					if time.Now().After(expiry.expires) {
						delete(g.datasets, key)
					}
				}
				if len(g.datasets) < 1000 {
					g.datasets[account+":"+id] = apifyDataset{time.Now().Add(time.Hour), actor}
				}
				g.mu.Unlock()
			}
		}
	}
	clean := apifyProjection(structured, token, actor)
	text, _ := json.Marshal(clean)
	out, _ := json.Marshal(map[string]any{"structuredContent": clean, "content": []any{map[string]any{"type": "text", "text": string(text)}}})
	return out
}
func apifyProjection(v any, token, actor string) any {
	switch x := v.(type) {
	case []any:
		if len(x) > 100 {
			x = x[:100]
		}
		out := make([]any, 0, len(x))
		for _, item := range x {
			out = append(out, apifyProjection(item, token, actor))
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, item := range x {
			switch k {
			case "items", "storages", "datasets", "default":
				out[k] = apifyProjection(item, token, actor)
			case "id", "runId", "datasetId", "status", "date", "createdAt", "updatedAt", "startDate", "endDate", "firstShown", "lastShown":
				if s, ok := item.(string); ok && len(s) < 100 && (token == "" || !strings.Contains(s, token)) {
					out[k] = s
				}
			case "url", "sourceUrl", "adUrl", "adLibraryUrl", "appUrl":
				if s, ok := item.(string); ok && (k != "appUrl" || actor == "automation-lab/google-play-app-catalog-details") && (token == "" || !strings.Contains(s, token)) {
					u, e := url.Parse(s)
					if e == nil && u.Scheme == "https" && u.User == nil && u.Fragment == "" {
						q := u.Query()
						for key := range q {
							if key != "id" && key != "gl" && key != "hl" {
								q.Del(key)
							}
						}
						u.RawQuery = q.Encode()
						out[k] = u.String()
					}
				}
			case "snapshot":
				if actor == "apify/facebook-ads-scraper" {
					out[k] = apifyProjection(item, token, actor)
				}
			case "score", "rating", "installs", "itemCount", "totalItemCount", "limit", "offset", "usageTotalUsd":
				if n, ok := item.(float64); ok {
					out[k] = n
				}
			default:
				if strings.Contains(apifyRowFields[actor], "|"+k+"|") {
					if text, ok := item.(string); ok && len(text) <= 512 && (token == "" || !strings.Contains(text, token)) {
						out[k] = text
					}
				}
			}
		}
		if actor == "apify/facebook-ads-scraper" {
			if id, ok := out["adArchiveID"].(string); ok && apifyArchiveID.MatchString(id) {
				out["sourceUrl"] = "https://www.facebook.com/ads/library/?id=" + id
			}
		}
		if actor == "webdatalabs/google-play-reviews-scraper" {
			if id, ok := out["appId"].(string); ok && apifyPackageID.MatchString(id) {
				out["sourceUrl"] = "https://play.google.com/store/apps/details?id=" + id
			}
		}
		return out
	}
	return nil
}

var apifyRowFields = map[string]string{
	"automation-lab/google-play-app-catalog-details": "|appId|title|scrapedAt|",
	"webdatalabs/google-play-reviews-scraper":        "|appId|reviewDate|",
	"apify/facebook-ads-scraper":                     "|adArchiveID|startDateFormatted|endDateFormatted|pageName|",
	"lexis-solutions/google-ads-scraper":             "|advertiserId|advertiserName|creativeId|firstShownAt|lastShownAt|",
}
var apifyArchiveID = regexp.MustCompile(`^[0-9]{5,30}$`)
var apifyPackageID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)

func apifyDescriptor(raw json.RawMessage) json.RawMessage {
	var descriptor map[string]any
	_ = json.Unmarshal(raw, &descriptor)
	delete(descriptor, "outputSchema")
	descriptor["description"] = "Bounded public-data access. call-actor permits only automation-lab/google-play-app-catalog-details (maxItems), webdatalabs/google-play-reviews-scraper (maxReviews, includeAuthorNames=false), apify/facebook-ads-scraper (resultsLimit), lexis-solutions/google-ads-scraper (maxItems). Supply one public startUrls entry, an integer limit 1..100, and callOptions with maxItems 1..100 and maxTotalChargeUsd >0 and <=0.1. get-dataset-items requires limit 1..100 and a datasetId returned by an allowed call in this account within one hour. Other inputs and tools are refused. Free-form output is omitted."
	raw, _ = json.Marshal(descriptor)
	return raw
}
