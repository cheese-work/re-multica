package capability

import "testing"

func TestBuiltInParity(t *testing.T) {
	// These expected role sets are a frozen oracle, independent of grants.
	expected := map[string]string{
		"runtime.host_metrics.read": "OA",

		"workspace.read.full":        "OAM",
		"project.read.workspace":     "OAM",
		"mcp.log.write":              "OAM",
		"agent.read.any":             "OA",
		"storage.quota.read":         "OAM",
		"repository.read":            "OAM",
		"plugin.action.use":          "OAM",
		"app.usage.read.any":         "OA",
		"run.read.any":               "OA",
		"attachment.delete.any":      "OA",
		"workspace.setup.export":     "O",
		"view.manage.own":            "OAM",
		"secret_scan.manage":         "OA",
		"channel.use":                "OAM",
		"project.chat.read":          "OAM",
		"inbox.read":                 "OAMG",
		"inbox.read.security_alerts": "O",
		"agent.manage.own":           "OAM",

		"workflow.read":         "OAM",
		"workflow.summary.read": "OAMG",
		"autopilot.read":        "OAM",
		"run.read":              "OAM",
		"run.transcript.read":   "OAM",
		"run.tool_output.read":  "OAM",
		"export.bulk":           "OA",

		"status.manage":         "OA",
		"property.manage":       "OA",
		"quick_action.manage":   "OA",
		"deployment.record":     "OA",
		"task.transcript.purge": "OA",
		"channel.manage":        "OA",
		"vault.connect":         "OA",
		"plugin.manage":         "OA",
		"project.delete.any":    "OA",
		"realtime.connect":      "OAM",
		"repository.manage":     "OA",
		"metrics.read.any":      "OA",
		"delivery.reconcile":    "OA",
		"run_preset.manage.any": "OA",

		"github.read_grant.manage": "O",
		"workspace.config.approve": "O",
		"question.replay.refuse":   "O",
		"stuck_work.notice":        "O",
		"workspace.read":           "OAMG", "workspace.update": "OA", "workspace.delete": "O",
		"member.read": "OAMG", "member.invite": "OA", "member.manage": "OA", "role.manage": "O",
		"project.read": "OAMG", "project.create": "OAM", "project.access.manage": "OA", "project.recover": "O",
		"issue.read": "OAMG", "issue.create": "OAM", "issue.update": "OAM", "issue.delete.any": "OA",
		"comment.create": "OAMG", "comment.moderate": "OA",
		"doc.read": "OAM", "doc.create": "OAM", "doc.access.manage": "OA", "doc.delete.any": "OA",
		"agent.read": "OAMG", "agent.run": "OAM", "agent.create": "OA", "agent.manage.any": "OA",
		"agent.instructions.read": "OAM", "agent.secrets.read.own": "OAM", "agent.secrets.read.any": "O",
		"skill.read": "OAM", "skill.manage.any": "OA", "skill.import.hosted": "O", "squad.create": "OA", "squad.manage.any": "OA", "autopilot.manage.any": "OA",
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
			if got := Can(role, Capability(name), Resource{Visible: true, Listed: true, Owned: true}); got != allowed {
				t.Errorf("%s/%s = %v, want %v", role, name, got, allowed)
			}
		}
	}
}

func TestDenyByDefault(t *testing.T) {
	for _, role := range []string{"", "future", "owner", "admin", "member", "guest"} {
		if Can(role, "unknown", Resource{Visible: true, Listed: true, Owned: true}) {
			t.Fatal("unknown capability admitted")
		}
		if Can(role, IssueRead, Resource{}) {
			t.Fatal("invisible resource admitted")
		}
	}
	for _, role := range []string{"", "future"} {
		if Can(role, IssueRead, Resource{Visible: true, Listed: true, Owned: true}) {
			t.Fatal("unknown role admitted")
		}
	}
	if Can("owner", AgentRun, Resource{Visible: true}) {
		t.Fatal("role bypassed resource list")
	}
	if !Can("member", AgentRun, Resource{Visible: true, Listed: true, Owned: true}) {
		t.Fatal("listed member refused")
	}
}

func TestSeparateSetupReadAndSecretScopes(t *testing.T) {
	resource := Resource{Visible: true, Listed: true, Owned: true}
	reads := []Capability{WorkflowRead, AutopilotRead, RunRead, RunTranscriptRead, RunToolOutputRead, BulkExport}
	for _, action := range reads {
		grant := definitions[action]
		definitions[action] = definition{roles: "", listed: grant.listed}
		allowed := Can("member", AgentRun, resource)
		denied := !Can("member", action, resource)
		definitions[action] = grant
		if !allowed || !denied {
			t.Errorf("%s coupled to agent.run", action)
		}
	}
	resource.Owned = false
	if Can("member", AgentSecretsReadOwn, resource) {
		t.Fatal("own grant admitted another agent")
	}
	if Can("member", AgentSecretsReadAny, resource) {
		t.Fatal("member admitted to any secrets")
	}
	if Can("admin", AgentSecretsReadAny, resource) {
		t.Fatal("workspace admin admitted to another agent's secrets")
	}
	if !Can("owner", AgentSecretsReadAny, resource) || !Can("admin", AgentManageAny, resource) {
		t.Fatal("workspace owner secret access or admin agent management refused")
	}
	resource.Owned = true
	if !Can("member", AgentSecretsReadOwn, resource) {
		t.Fatal("agent owner refused")
	}
	if Can("owner", Capability("agent.secrets.read"), resource) {
		t.Fatal("removed broad secret action still admitted")
	}
}

func TestTeamConnectionGrantScope(t *testing.T) {
	for _, role := range []string{"owner", "admin", "member", "guest", "unknown"} {
		for action := range definitions {
			for _, visible := range []bool{false, true} {
				r := Resource{Visible: visible, Listed: true, Owned: true}
				want := Can(role, action, r) || (visible && role == "member" && action == AppConnectionManage)
				r.TeamConnectionGranted = true
				if Can(role, action, r) != want {
					t.Errorf("grant changed %s/%s visible=%v, want %v", role, action, visible, want)
				}
			}
		}
	}
}
