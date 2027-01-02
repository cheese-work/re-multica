package a2uiexpress

import (
	"fmt"
	"testing"
)

func TestWorkspaceCardCompiler(t *testing.T) {
	allow := func(name string) error {
		if name != "delivery.merged_prs" {
			return fmt.Errorf("query refused: %s", name)
		}
		return nil
	}
	surface, err := Compile(`count = Number("Merged PRs", "delivery.merged_prs")
root = Column([count, Line(query="delivery.merged_prs", title="Trend")])`, allow)
	if err != nil {
		t.Fatal(err)
	}
	cards := surface.CreateSurface.Components
	if len(cards) != 3 || len(cards[0].Children) != 2 || cards[0].Children[0] != "count" || cards[2].Title != "Trend" {
		t.Fatalf("unexpected dashboard: %+v", cards)
	}
	for _, src := range []string{
		`root = Column([Html("x", "delivery.merged_prs")])`,
		`root = Column([Number("x", "private.quota")])`,
		`root = Column([missing])`,
		`root = Column([])`,
		`root = Column([Line(title="one", title="two")])`,
	} {
		if _, err := Compile(src, allow); err == nil {
			t.Errorf("accepted invalid source: %s", src)
		}
	}
}
