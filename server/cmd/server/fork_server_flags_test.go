package main

import (
	"context"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func TestForkServerDisablesUpstreamRunVerification(t *testing.T) {
	t.Setenv("FF_TWO_FACTOR_RUNS", "true")
	t.Setenv(featureflag.EnvFlagFile, "")
	configured, err := featureflag.NewServiceFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if !featureflags.TwoFactorRunsEnabled(ctx, configured) {
		t.Fatal("fixture did not enable upstream verification")
	}
	if featureflags.TwoFactorRunsEnabled(ctx, forkServerFlags(configured)) {
		t.Fatal("upstream verification enabled on the fork")
	}
}
