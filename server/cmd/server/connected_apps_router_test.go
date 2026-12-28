package main

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// A read-only connector needs the Apps secret and the flag, not a Composio
// account: the Composio-backed apps stay off.
func TestRouter_ConnectedAppsRunWithoutComposio(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	flags := featureflag.NewStaticProvider()
	flags.Set(featureflags.ComposioMCPApps, featureflag.Rule{Default: true})
	for name, tc := range map[string]struct {
		appsKey string
		want    bool
	}{
		"apps secret set":   {base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))), true},
		"apps secret unset": {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("MULTICA_PUBLIC_URL", "https://multica.example")
			t.Setenv("COMPOSIO_API_KEY", "")
			t.Setenv("MULTICA_APPS_SECRET_KEY", tc.appsKey)
			_, h := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil,
				RouterOptions{FeatureFlags: featureflag.NewService(flags)})
			if h.Composio != nil {
				t.Error("Composio must stay off without COMPOSIO_API_KEY")
			}
			if got := h.ConnectedApps != nil; got != tc.want {
				t.Errorf("connected apps on = %v, want %v", got, tc.want)
			}
		})
	}
}
