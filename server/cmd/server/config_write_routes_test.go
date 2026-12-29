package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var updateConfigWriteRoutes = flag.Bool("update-config-write-routes", false, "rewrite the reviewed HTTP write route inventory")

// A new or replaced writer needs a classification even when the runtime
// defaults to the gate. The fixture also pins the protocol entry points
// that carry their own credentials, including daemon and public MCP.
func TestConfigWriteRouteInventory(t *testing.T) {
	t.Setenv("COLLAB_INTERNAL_URL", "http://collab.example.test")
	t.Setenv("COLLAB_SECRET", "test-collaboration-secret")
	t.Setenv("MULTICA_RUNTIME_ENROLLMENT_ENABLED", "true")
	r, h := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{})
	const fixture = "testdata/config_write_routes.tsv"
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var rows []string
	for _, check := range []struct {
		name   string
		routes chi.Routes
	}{
		{"http", r},
		{"collab", collabCallbackRouter(h).(chi.Routes)},
		{"mcp", newPublicMCPBackendRouter(h, db.New(testPool), nil)},
	} {
		err := chi.Walk(check.routes, func(method, route string, endpoint http.Handler, mws ...func(http.Handler) http.Handler) error {
			class := "protocol"
			for _, mw := range mws {
				name := middlewareName(mw)
				switch {
				case strings.Contains(name, "configWriteGate.requireConfirmation"):
					class = "gated"
				case strings.HasSuffix(name, ".markNonConfigWrite"):
					if class == "gated" {
						return fmt.Errorf("%s %s marks a gated route as exempt", method, route)
					}
					class = "non-config"
				}
			}
			name := configEndpointName(endpoint)
			switch method {
			case http.MethodOptions, http.MethodHead:
				return nil
			case http.MethodGet:
				// Some existing GET routes initiate or finish authenticated
				// handshakes. Include those and explicit gated GETs.
				if class != "gated" && !strings.Contains(name, "Callback") {
					return nil
				}
			}
			row := strings.Join([]string{check.name, method, route, class, name}, "\t")
			if class == "protocol" {
				if _, reviewed := slices.BinarySearch(want, row); !reviewed {
					return fmt.Errorf("classify this writer explicitly before updating the inventory: %s", row)
				}
			}
			rows = append(rows, row)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(rows)
	if *updateConfigWriteRoutes {
		if err := os.WriteFile(fixture, []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, row := range rows {
		if _, found := slices.BinarySearch(want, row); !found {
			t.Errorf("write route needs classification: %s", row)
		}
	}
	for _, row := range want {
		if _, found := slices.BinarySearch(rows, row); !found {
			t.Errorf("obsolete write route classification: %s", row)
		}
	}
}

func configEndpointName(endpoint http.Handler) string {
	if fn, ok := endpoint.(http.HandlerFunc); ok {
		name := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()
		if _, method, ok := strings.Cut(name, ")."); ok {
			return strings.TrimSuffix(method, "-fm")
		}
		return "handler"
	}
	return fmt.Sprintf("%T", endpoint)
}
