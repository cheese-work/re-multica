package a2uiexpress

import (
	"encoding/json"
	"strings"
	"testing"
)

var queries = map[string]bool{"delivery.usd_per_merged_pr": true, "sub2api.quota_pace_7d": true}

func compile(src string) (Surface, error) {
	return Compile(src, func(q string) error {
		if !queries[q] {
			return errUnknown(q)
		}
		return nil
	})
}

type errUnknown string

func (e errUnknown) Error() string { return "unknown query " + string(e) }

func TestCompileProducesA2UI(t *testing.T) {
	got, err := compile(`
		// the 100x numbers
		cost = Number("Cost per PR", "delivery.usd_per_merged_pr")
		root = Column([cost, Status(title="Quota pace", query="sub2api.quota_pace_7d")]);
	`)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got)
	want := `{"version":"1.0","createSurface":{"surfaceId":"dashboard","catalogId":"multica.ai:dashboard_v1","components":[` +
		`{"id":"root","component":"Column","children":["cost","card1"]},` +
		`{"id":"cost","component":"Number","title":"Cost per PR","query":"delivery.usd_per_merged_pr"},` +
		`{"id":"card1","component":"Status","title":"Quota pace","query":"sub2api.quota_pace_7d"}]}}`
	if string(raw) != want {
		t.Fatalf("got  %s\nwant %s", raw, want)
	}
}

func TestCompileRefuses(t *testing.T) {
	card := `Number("t", "delivery.usd_per_merged_pr")`
	for name, tc := range map[string]struct{ src, want string }{
		"unknown query":     {`root = Column([Number("t", "secrets.all")])`, "unknown query secrets.all"},
		"unknown component": {`root = Column([Iframe("t", "delivery.usd_per_merged_pr")])`, `unknown component "Iframe"`},
		"unused card":       {`x = ` + card + "\n" + `root = Column([Html("<b>")])`, `unknown component "Html"`},
		"no root":           {`a = ` + card, "root"},
		"root not column":   {`root = ` + card, "root"},
		"nested column":     {`root = Column([Column([])])`, "Column"},
		"unknown reference": {`root = Column([nope])`, `"nope"`},
		"data path":         {`root = Column([Number("t", $/rows)])`, "line 1"},
		"extra argument":    {`root = Column([Number("t", "delivery.usd_per_merged_pr", "x")])`, "title and query"},
		"duplicate name":    {`a = ` + card + "\n" + `a = ` + card + "\n" + `root = Column([a])`, "twice"},
		"empty":             {`root = Column([])`, "1 to 20"},
		"sql":               {`root = Column([Number("t", "SELECT 1")])`, "unknown query"},
		"huge":              {"//" + strings.Repeat("x", 9000), "too long"},
	} {
		if _, err := compile(tc.src); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want %q", name, err, tc.want)
		}
	}
}
