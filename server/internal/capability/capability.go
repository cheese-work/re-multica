// Package capability contains the built-in workspace capability policy.
// Callers resolve current membership and resource access before asking Can.
package capability

// Capability names an action, independently of a workspace role.
type Capability string

const (
	WorkflowRead        Capability = "workflow.read"
	WorkflowSummaryRead Capability = "workflow.summary.read"
	AutopilotRead       Capability = "autopilot.read"
	RunRead             Capability = "run.read"
	RunTranscriptRead   Capability = "run.transcript.read"
	RunToolOutputRead   Capability = "run.tool_output.read"
	BulkExport          Capability = "export.bulk"

	StatusManage        Capability = "status.manage"
	PropertyManage      Capability = "property.manage"
	QuickActionManage   Capability = "quick_action.manage"
	DeploymentRecord    Capability = "deployment.record"
	TaskTranscriptPurge Capability = "task.transcript.purge"
	ChannelManage       Capability = "channel.manage"
	PluginManage        Capability = "plugin.manage"
	ProjectDeleteAny    Capability = "project.delete.any"
	RealtimeConnect     Capability = "realtime.connect"
	RepositoryManage    Capability = "repository.manage"
	MetricsReadAny      Capability = "metrics.read.any"
	DeliveryReconcile   Capability = "delivery.reconcile"
	RunPresetManageAny  Capability = "run_preset.manage.any"

	WorkspaceRead         Capability = "workspace.read"
	WorkspaceUpdate       Capability = "workspace.update"
	WorkspaceDelete       Capability = "workspace.delete"
	MemberRead            Capability = "member.read"
	MemberInvite          Capability = "member.invite"
	MemberManage          Capability = "member.manage"
	RoleManage            Capability = "role.manage"
	ProjectRead           Capability = "project.read"
	ProjectCreate         Capability = "project.create"
	ProjectAccessManage   Capability = "project.access.manage"
	ProjectRecover        Capability = "project.recover"
	IssueRead             Capability = "issue.read"
	IssueCreate           Capability = "issue.create"
	IssueUpdate           Capability = "issue.update"
	IssueDeleteAny        Capability = "issue.delete.any"
	CommentCreate         Capability = "comment.create"
	CommentModerate       Capability = "comment.moderate"
	DocRead               Capability = "doc.read"
	DocCreate             Capability = "doc.create"
	DocAccessManage       Capability = "doc.access.manage"
	DocDeleteAny          Capability = "doc.delete.any"
	AgentRead             Capability = "agent.read"
	AgentRun              Capability = "agent.run"
	AgentCreate           Capability = "agent.create"
	AgentManageAny        Capability = "agent.manage.any"
	AgentInstructionsRead Capability = "agent.instructions.read"
	AgentSecretsReadOwn   Capability = "agent.secrets.read.own"
	AgentSecretsReadAny   Capability = "agent.secrets.read.any"
	SkillRead             Capability = "skill.read"
	SkillManageAny        Capability = "skill.manage.any"
	SquadManage           Capability = "squad.manage"
	AutopilotManageAny    Capability = "autopilot.manage.any"
	RuntimeRead           Capability = "runtime.read"
	RuntimeManageAny      Capability = "runtime.manage.any"
	RuntimeToolsManage    Capability = "runtime.tools.manage"
	AppRequestManage      Capability = "app.request.manage"
	AppConnectionManage   Capability = "app.connection.manage"
	MCPConfigure          Capability = "mcp.configure"
	MCPLogReadAny         Capability = "mcp.log.read.any"
	TokenCreate           Capability = "token.create"
	WorkflowManage        Capability = "workflow.manage"
	ViewManageShared      Capability = "view.manage.shared"
	WakeupManageAny       Capability = "wakeup.manage.any"
	BillingManage         Capability = "billing.manage"
	StorageManage         Capability = "storage.manage"
	AuditRead             Capability = "audit.read"
)

type definition struct {
	roles  string
	listed bool
}

// Resource carries a resolved resource decision, not a role bypass. Visible
// must include workspace binding, private membership and credential limits.
// Listed additionally requires the action's resource allow-list or ownership.
// Owned must be resolved from the agent owner for an own-secret decision.
// Failed lookups must leave these fields false.
type Resource struct{ Visible, Listed, Owned bool }

var definitions = map[Capability]definition{
	WorkflowRead:        {"OAM", true},
	WorkflowSummaryRead: {"OAMG", true},
	AutopilotRead:       {"OAM", true},
	RunRead:             {"OAM", true},
	RunTranscriptRead:   {"OAM", true},
	RunToolOutputRead:   {"OAM", true},
	BulkExport:          {"OAM", true},

	StatusManage:        {"OA", false},
	PropertyManage:      {"OA", false},
	QuickActionManage:   {"OA", false},
	DeploymentRecord:    {"OA", false},
	TaskTranscriptPurge: {"OA", false},
	ChannelManage:       {"OA", false},
	PluginManage:        {"OA", false},
	ProjectDeleteAny:    {"OA", false},
	RealtimeConnect:     {"OAM", false},
	RepositoryManage:    {"OA", false},
	MetricsReadAny:      {"OA", false},
	DeliveryReconcile:   {"OA", false},
	RunPresetManageAny:  {"OA", false},

	WorkspaceRead:         {"OAMG", false},
	WorkspaceUpdate:       {"OA", false},
	WorkspaceDelete:       {"O", false},
	MemberRead:            {"OAMG", false},
	MemberInvite:          {"OA", false},
	MemberManage:          {"OA", false},
	RoleManage:            {"O", false},
	ProjectRead:           {"OAMG", true},
	ProjectCreate:         {"OAM", false},
	ProjectAccessManage:   {"OA", true},
	ProjectRecover:        {"O", false},
	IssueRead:             {"OAMG", true},
	IssueCreate:           {"OAM", true},
	IssueUpdate:           {"OAM", true},
	IssueDeleteAny:        {"OA", true},
	CommentCreate:         {"OAMG", true},
	CommentModerate:       {"OA", true},
	DocRead:               {"OAM", true},
	DocCreate:             {"OAM", true},
	DocAccessManage:       {"OA", true},
	DocDeleteAny:          {"OA", true},
	AgentRead:             {"OAMG", true},
	AgentRun:              {"OAM", true},
	AgentCreate:           {"OAM", false},
	AgentManageAny:        {"OA", true},
	AgentInstructionsRead: {"OAM", true},
	AgentSecretsReadOwn:   {"OAM", true},
	AgentSecretsReadAny:   {"OA", true},
	SkillRead:             {"OAM", true},
	SkillManageAny:        {"OA", true},
	SquadManage:           {"OAM", false},
	AutopilotManageAny:    {"OA", true},
	RuntimeRead:           {"OAM", true},
	RuntimeManageAny:      {"OA", true},
	RuntimeToolsManage:    {"OA", true},
	AppRequestManage:      {"OA", false},
	AppConnectionManage:   {"OA", false},
	MCPConfigure:          {"OA", false},
	MCPLogReadAny:         {"OA", false},
	TokenCreate:           {"OAM", false},
	WorkflowManage:        {"OA", false},
	ViewManageShared:      {"OA", false},
	WakeupManageAny:       {"OA", true},
	BillingManage:         {"OA", false},
	StorageManage:         {"OA", false},
	AuditRead:             {"OA", false},
}

// Can denies unknown roles, unknown actions and unresolved resources.
// It is a role-level decision; existing actor, ownership and row-level checks
// remain necessary at callers until those areas are migrated.
func Can(role string, action Capability, resource Resource) bool {
	d, known := definitions[action]
	if !known || !resource.Visible || (d.listed && !resource.Listed) || (action == AgentSecretsReadOwn && !resource.Owned) {
		return false
	}
	var key rune
	switch role {
	case "owner":
		key = 'O'
	case "admin":
		key = 'A'
	case "member":
		key = 'M'
	case "guest":
		key = 'G'
	default:
		return false
	}
	for _, granted := range d.roles {
		if granted == key {
			return true
		}
	}
	return false
}
