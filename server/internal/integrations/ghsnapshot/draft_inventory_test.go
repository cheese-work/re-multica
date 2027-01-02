package ghsnapshot

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
)

func TestOpenDraftInventory(t *testing.T) {
	for _, name := range []string{"complete", "forbidden second page", "repeated row", "missing draft flag", "null page"} {
		t.Run(name, func(t *testing.T) {
			server := snapshotServer(t, func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				if r.URL.Path != "/repos/o/r/pulls" || query.Get("state") != "open" || query.Get("per_page") != "100" {
					t.Errorf("unexpected request %s", r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				row := func(number int, draft bool) map[string]any {
					return map[string]any{
						"number": number, "draft": draft, "state": "open",
						"head": map[string]string{"label": "o:fix-" + strconv.Itoa(number)},
						"base": map[string]any{"ref": "main", "repo": map[string]string{"full_name": "O/R"}},
					}
				}
				switch query.Get("page") {
				case "1":
					rows := make([]map[string]any, 100)
					for i := range rows {
						rows[i] = row(i+1, i == 0)
					}
					_ = json.NewEncoder(w).Encode(rows)
				case "2":
					switch name {
					case "forbidden second page":
						w.WriteHeader(http.StatusForbidden)
					case "repeated row":
						_ = json.NewEncoder(w).Encode([]any{row(100, true)})
					case "missing draft flag":
						entry := row(101, true)
						delete(entry, "draft")
						_ = json.NewEncoder(w).Encode([]any{entry})
					case "null page":
						_, _ = w.Write([]byte("null"))
					default:
						_ = json.NewEncoder(w).Encode([]any{row(101, true)})
					}
				default:
					t.Errorf("unexpected page %s", query.Get("page"))
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			defer server.Close()
			rows, err := newTestClient(t, server.URL).ListOpenDrafts(t.Context(), 1, "o", "r")
			if name != "complete" {
				if err == nil || rows != nil {
					t.Fatalf("partial inventory was accepted: rows=%+v err=%v", rows, err)
				}
				return
			}
			if err != nil || len(rows) != 2 || rows[0].Number != 1 ||
				rows[1].Number != 101 || rows[1].Head != "o:fix-101" || rows[1].Base != "main" {
				t.Fatalf("inventory = %+v, err = %v", rows, err)
			}
		})
	}
}
