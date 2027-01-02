package ghsnapshot

import (
	"fmt"
	"net/http"
	"testing"
)

func TestFindDraftReservation(t *testing.T) {
	for _, tc := range []struct {
		name, body, state string
		draft             bool
		want              DraftObservation
	}{
		{name: "external PR", body: "same refs", state: "open", draft: true},
		{name: "open draft", body: DraftReservationMarker("receipt"), state: "open", draft: true, want: DraftObservation{Number: 34, OpenDraft: true}},
		{name: "already ready", body: DraftReservationMarker("receipt"), state: "open", want: DraftObservation{Number: 34}},
		{name: "already closed", body: DraftReservationMarker("receipt"), state: "closed", draft: true, want: DraftObservation{Number: 34}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := snapshotServer(t, func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.URL.Path != "/repos/o/r/pulls" || q.Get("head") != "o:topic" || q.Get("base") != "main" || q.Get("state") != "all" {
					t.Errorf("unexpected request %s", r.URL)
				}
				fmt.Fprintf(w, `[{"number":34,"state":%q,"draft":%t,"body":%q,"head":{"label":"O:topic"},"base":{"ref":"main","repo":{"full_name":"o/r"}}}]`,
					tc.state, tc.draft, tc.body)
			})
			defer srv.Close()
			got, err := newTestClient(t, srv.URL).FindDraftReservation(t.Context(), 1, "o", "r", "o:topic", "main", "receipt")
			if err != nil || got != tc.want {
				t.Fatalf("observation = %+v, err = %v, want %+v", got, err, tc.want)
			}
		})
	}
}
