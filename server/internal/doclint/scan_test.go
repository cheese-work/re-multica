package doclint

import "testing"

func TestFingerprintMatchesFirstObservationFormat(t *testing.T) {
	result, err := Scan(nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Digest(); got != "7f37e5ba122695e8bb879983c4136606fc3137d2cd7c6058d9d96d0e7a35d134" {
		t.Fatalf("empty observation digest = %s", got)
	}
}

func TestRulesAndLegacyFingerprint(t *testing.T) {
	result, err := Scan([]Document{{
		ID: "a", Title: "[Việt 😀 < > \x7f", FolderID: "child",
		Content: "# [VIỆT 😀 < > \x7f\nPhụ trách · Checked 01/02",
	}}, map[string]Folder{
		"child": {Title: "Child", ParentID: "root"},
		"root":  {Title: "6. Evidence"},
	}, []string{"Evidence"})
	if err != nil {
		t.Fatal(err)
	}
	counts := result.Counts()
	if counts["title"] != 1 || counts["repeats its title"] != 1 || counts["nothing links to it"] != 0 ||
		counts["outside a folder"] != 0 || counts["no owner line"] != 0 || counts["no check date"] != 0 {
		t.Fatalf("unexpected counts: %v", counts)
	}
	// The same observations as Python's json.dumps(..., sort_keys=True).
	if got := result.Digest(); got != "0535ecbedf94fd867ba8805b92f3151f4514162dd4a219703a3d65d199ae87e4" {
		t.Fatalf("legacy digest mismatch: %s", got)
	}
}

func TestDocLintLinksAndFolderPlacement(t *testing.T) {
	const linkedID = "11e29504-47da-49e4-a36c-e47055a86e0e"
	result, err := Scan([]Document{
		{ID: linkedID, Title: "Linked"},
		{ID: "other", Title: "Other", FolderID: "f", Content: "mention://doc/" + linkedID},
	}, map[string]Folder{"f": {Title: "Evidence"}}, []string{"Evidence"})
	if err != nil {
		t.Fatal(err)
	}
	counts := result.Counts()
	if counts["outside a folder"] != 1 || counts["nothing links to it"] != 0 ||
		counts["no owner line"] != 2 || counts["no check date"] != 2 {
		t.Fatalf("unexpected counts: %v", counts)
	}
}
