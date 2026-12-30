package capability

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"testing"
)

//go:generate go test -run ^TestMembersRoleFacts$ -args -update-members-role-facts

var updateMembersRoleFacts = flag.Bool("update-members-role-facts", false, "regenerate the Members role facts")

func TestMembersRoleFacts(t *testing.T) {
	actions := map[string]Capability{
		"open_any_agent_secrets": AgentSecretsReadAny,
		"open_own_agent_secrets": AgentSecretsReadOwn,
		"edit_any_agent":         AgentManageAny,
		"manage_members":         MemberManage,
		"delete_any_project":     ProjectDeleteAny,
	}
	resource := Resource{Visible: true, Listed: true, Owned: true}
	facts := make(map[string]map[string]bool, len(builtInRoles))
	for _, role := range builtInRoles {
		facts[role.name] = make(map[string]bool, len(actions))
		for key, action := range actions {
			facts[role.name][key] = Can(role.name, action, resource)
		}
	}
	want, err := json.MarshalIndent(facts, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	const path = "../../../packages/views/locales/role-facts.generated.json"
	if *updateMembersRoleFacts {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("Members role facts differ from the capability table. Run go generate ./internal/capability")
	}
}
