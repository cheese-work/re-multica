package ghsnapshot

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// deliveryServer serves a repository's delivery.toml and pull request files.
// An empty config means the repository has none.
func deliveryServer(t *testing.T, config *string, pages *[][]map[string]string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_x","expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`))
		case r.URL.Path == "/repos/acme/web/contents/.multica/delivery.toml" && *config != "":
			// GitHub wraps the base64 content in lines.
			enc := base64.StdEncoding.EncodeToString([]byte(*config))
			_ = json.NewEncoder(w).Encode(map[string]string{"encoding": "base64", "content": enc[:4] + "\n" + enc[4:]})
		case r.URL.Path == "/repos/acme/web/pulls/7/files":
			page := 0
			for _, c := range r.URL.Query().Get("page") {
				page = page*10 + int(c-'0')
			}
			files := []map[string]string{}
			if page >= 1 && page <= len(*pages) {
				files = (*pages)[page-1]
			}
			_ = json.NewEncoder(w).Encode(files)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return newTestClient(t, srv.URL)
}

func changed(names ...string) []map[string]string {
	files := make([]map[string]string, len(names))
	for i, name := range names {
		files[i] = map[string]string{"filename": name}
	}
	return files
}

func TestDeliveryClassTakesTheStrictestFile(t *testing.T) {
	config := "none = [\"docs/\", \"*.md\"]\npipeline = [\".github/\", \"scripts/ci-*.sh\"]\n"
	var pages [][]map[string]string
	c := deliveryServer(t, &config, &pages)

	hundred := make([]string, 100)
	for i := range hundred {
		hundred[i] = "docs/page.mdx"
	}
	full := make([][]map[string]string, 10)
	for i := range full {
		full[i] = changed(hundred...)
	}
	for name, tc := range map[string]struct {
		pages [][]map[string]string
		want  string
	}{
		"docs only":                  {[][]map[string]string{changed("docs/a/b.mdx", "server/README.md")}, DeliveryNone},
		"docs and workflows":         {[][]map[string]string{changed("docs/a.mdx", ".github/workflows/ci.yml")}, DeliveryPipeline},
		"stricter list wins":         {[][]map[string]string{changed(".github/README.md")}, DeliveryPipeline},
		"glob with a directory":      {[][]map[string]string{changed("scripts/ci-build.sh")}, DeliveryPipeline},
		"unlisted file":              {[][]map[string]string{changed("docs/a.mdx", "server/main.go")}, DeliveryLive},
		"rules cannot relax":         {[][]map[string]string{changed(".multica/delivery.toml")}, DeliveryLive},
		"moved out of product code":  {[][]map[string]string{{{"filename": "docs/main.go", "previous_filename": "server/main.go"}}}, DeliveryLive},
		"no files":                   {nil, DeliveryLive},
		"second page":                {[][]map[string]string{changed(hundred...), changed("server/main.go")}, DeliveryLive},
		"more files than it can see": {full, DeliveryLive},
	} {
		pages = tc.pages
		got, err := c.DeliveryClass(context.Background(), 42, "acme", "web", 7)
		if err != nil || got != tc.want {
			t.Errorf("%s: DeliveryClass = %q, %v; want %q", name, got, err, tc.want)
		}
	}
}

func TestDeliveryClassNeedsReadableRules(t *testing.T) {
	var config string
	pages := [][]map[string]string{changed("docs/a.mdx")}
	c := deliveryServer(t, &config, &pages)
	for name, content := range map[string]string{
		"no file":      "",
		"not toml":     "none = [",
		"unknown key":  "nnone = [\"docs/\"]\n",
		"bad pattern":  "none = [\"docs/[\"]\n",
		"wrong values": "none = \"docs/\"\n",
	} {
		config = content
		if got, err := c.DeliveryClass(context.Background(), 42, "acme", "web", 7); err == nil || got != "" {
			t.Errorf("%s: DeliveryClass = %q, %v; want an error", name, got, err)
		}
	}
}

func TestStricterDelivery(t *testing.T) {
	for _, tc := range [][3]string{
		{DeliveryNone, DeliveryPipeline, DeliveryPipeline},
		{DeliveryLive, DeliveryPipeline, DeliveryLive},
		{DeliveryNone, DeliveryNone, DeliveryNone},
	} {
		if got := StricterDelivery(tc[0], tc[1]); got != tc[2] {
			t.Errorf("StricterDelivery(%s, %s) = %s, want %s", tc[0], tc[1], got, tc[2])
		}
	}
}
