package service

import (
	"testing"
	"time"
)

func TestRuntimeFallbackProviderHold(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(map[bool]string{true: "enabled", false: "disabled"}[enabled], func(t *testing.T) {
			f := newFallbackFixture(t, enabled)
			f.exec(`UPDATE agent_runtime_pool_member SET position = CASE runtime_id WHEN $2::uuid THEN 2 WHEN $3::uuid THEN 1 ELSE position END WHERE agent_id = $1`, f.agentID, f.runtimes[1], f.runtimes[2])
			f.queue("queued", nil)
			f.exec(`UPDATE agent_runtime SET metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), '{provider_hold_since}', to_jsonb($2::text)) WHERE id = $1`, f.runtimes[0], f.now.UTC().Format(time.RFC3339Nano))
			f.sweep(59 * time.Second)
			f.wantAt(0, "hold under 60 seconds")
			f.sweep(time.Second)
			f.wantAt(0, "hold exactly 60 seconds")
			f.sweep(time.Second)
			if !enabled {
				f.wantAt(0, "feature disabled")
				return
			}
			f.wantAt(2, "hold over 60 seconds with a second provider")
			if _, reason := f.logged(); reason != "provider_held" {
				t.Fatalf("reason = %q", reason)
			}
			f.setOnline(2, false)
			f.sweep(time.Second)
			f.wantAt(1, "other machine on the same provider is not held")
			f.setOnline(2, true)
			f.exec(`UPDATE agent_runtime SET metadata = metadata - 'provider_hold_since' WHERE id = $1`, f.runtimes[0])
			f.sweep(time.Second)
			f.wantAt(1, "hold lifted but not yet stable")
			f.sweep(runtimeFallbackStable - time.Second)
			f.wantAt(1, "just before stable interval")
			f.sweep(time.Second)
			f.wantAt(0, "hold lifted and stable")
		})
	}
}
