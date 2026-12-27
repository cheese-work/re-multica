package capability

import "testing"

func TestBuiltInParity(t *testing.T) {
	// These expected role sets are a frozen oracle, independent of grants.
	expected := map[string]string{
		"status.manage":         "OA",
		"property.manage":       "OA",
		"quick_action.manage":   "OA",
		"deployment.record":     "OA",
		"task.transcript.purge": "OA",
		"channel.manage":        "OA",
		"plugin.manage":         "OA",
		"project.delete.any":    "OA",
		"realtime.connect":      "OAM",
		"repository.manage":     "OA",
		"metrics.read.any":      "OA",
		"delivery.reconcile":    "OA",
		"run_preset.manage.any": "OA",

		"workspace.read": "OAMG", "workspace.update": "OA", "workspace.delete": "O",
		"member.read": "OAMG", "member.invite": "OA", "member.manage": "OA", "role.manage": "O",
		"project.read": "OAMG", "project.create": "OAM", "project.access.manage": "OA", "project.recover": "O",
		"issue.read": "OAMG", "issue.create": "OAM", "issue.update": "OAM", "issue.delete.any": "OA",
		"comment.create": "OAMG", "comment.moderate": "OA",
		"doc.read": "OAM", "doc.create": "OAM", "doc.access.manage": "OA", "doc.delete.any": "OA",
		"agent.read": "OAMG", "agent.run": "OAM", "agent.create": "OAM", "agent.manage.any": "OA",
		"agent.instructions.read": "OAM", "agent.secrets.read": "OAM",
		"skill.read": "OAM", "skill.manage.any": "OA", "squad.manage": "OAM", "autopilot.manage.any": "OA",
		"runtime.read": "OAM", "runtime.manage.any": "OA", "runtime.tools.manage": "OA",
		"app.request.manage": "OA", "app.connection.manage": "OA", "mcp.configure": "OA", "mcp.log.read.any": "OA",
		"token.create": "OAM", "workflow.manage": "OA", "view.manage.shared": "OA", "wakeup.manage.any": "OA",
		"billing.manage": "OA", "storage.manage": "OA", "audit.read": "OA",
	}
	roles := []string{"owner", "admin", "member", "guest"}
	if len(expected) != len(definitions) {
		t.Fatalf("catalog changed without parity oracle: %d != %d", len(definitions), len(expected))
	}
	for name, want := range expected {
		for i, role := range roles {
			allowed := false
			for _, c := range want {
				if c == rune("OAMG"[i]) {
					allowed = true
				}
			}
			if got := Can(role, Capability(name), Resource{Visible: true, Listed: true}); got != allowed {
				t.Errorf("%s/%s = %v, want %v", role, name, got, allowed)
			}
		}
	}
}

func TestDenyByDefault(t *testing.T) {
	for _, role := range []string{"", "future", "owner", "admin", "member", "guest"} {
		if Can(role, "unknown", Resource{Visible: true, Listed: true}) {
			t.Fatal("unknown capability admitted")
		}
		if Can(role, IssueRead, Resource{}) {
			t.Fatal("invisible resource admitted")
		}
	}
	for _, role := range []string{"", "future"} {
		if Can(role, IssueRead, Resource{Visible: true, Listed: true}) {
			t.Fatal("unknown role admitted")
		}
	}
	if Can("owner", AgentRun, Resource{Visible: true}) {
		t.Fatal("role bypassed resource list")
	}
	if !Can("member", AgentRun, Resource{Visible: true, Listed: true}) {
		t.Fatal("listed member refused")
	}
}
