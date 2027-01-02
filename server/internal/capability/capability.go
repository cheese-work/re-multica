// Package capability contains the built-in workspace capability policy.
// Callers resolve current membership and resource access before asking Can.
package capability

import "strings"

// Capability names an action, independently of a workspace role.
type Capability string

const (
	WorkspaceConfigApprove Capability = "workspace.config.approve"
	OwnerQuestionReplay    Capability = "question.replay.refuse"

	WorkspaceReadFull    Capability = "workspace.read.full"
	ProjectReadWorkspace Capability = "project.read.workspace"
	MCPLogWrite          Capability = "mcp.log.write"
	AgentReadAny         Capability = "agent.read.any"
	StorageQuotaRead     Capability = "storage.quota.read"
	RepositoryRead       Capability = "repository.read"
	PluginActionUse      Capability = "plugin.action.use"
	AppUsageReadAny      Capability = "app.usage.read.any"
	RunReadAny           Capability = "run.read.any"
	AttachmentDeleteAny  Capability = "attachment.delete.any"
	WorkspaceSetupExport Capability = "workspace.setup.export"
	ViewManageOwn        Capability = "view.manage.own"
	SecretScanManage     Capability = "secret_scan.manage"
	ChannelUse           Capability = "channel.use"
	ProjectChatRead      Capability = "project.chat.read"
	InboxRead            Capability = "inbox.read"
	InboxSecurityRead    Capability = "inbox.read.security_alerts"
	AgentManageOwn       Capability = "agent.manage.own"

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
	VaultConnect        Capability = "vault.connect"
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
	GitHubReadGrantManage Capability = "github.read_grant.manage"
	StuckWorkNotice       Capability = "stuck_work.notice"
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
	SkillImportHosted     Capability = "skill.import.hosted"
	SkillRead             Capability = "skill.read"
	SkillManageAny        Capability = "skill.manage.any"
	SquadCreate           Capability = "squad.create"
	SquadManageAny        Capability = "squad.manage.any"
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

const RuntimeHostMetricsRead Capability = "runtime.host_metrics.read"

type definition struct {
	roles  string
	listed bool
}

// Resource carries a resolved resource decision, not a role bypass. Visible
// must include workspace binding, private membership and credential limits.
// Listed additionally requires the action's resource allow-list or ownership.
// Owned must be resolved from the resource owner for an own-scoped decision.
// Failed lookups must leave these fields false.
type Resource struct {
	Visible, Listed, Owned bool
	// Set only after resolving the member grant for a team connection operation.
	TeamConnectionGranted bool
}

var definitions = map[Capability]definition{
	RuntimeHostMetricsRead: {"OA", false},

	WorkspaceConfigApprove: {"O", false},
	OwnerQuestionReplay:    {"O", false},

	WorkspaceReadFull:    {"OAM", true},
	ProjectReadWorkspace: {"OAM", true},
	MCPLogWrite:          {"OAM", true},
	AgentReadAny:         {"OA", true},
	StorageQuotaRead:     {"OAM", true},
	RepositoryRead:       {"OAM", true},
	PluginActionUse:      {"OAM", true},
	AppUsageReadAny:      {"OA", true},
	RunReadAny:           {"OA", true},
	AttachmentDeleteAny:  {"OA", true},
	WorkspaceSetupExport: {"O", true},
	ViewManageOwn:        {"OAM", true},
	SecretScanManage:     {"OA", true},
	ChannelUse:           {"OAM", true},
	ProjectChatRead:      {"OAM", true},
	InboxRead:            {"OAMG", true},
	InboxSecurityRead:    {"O", false},
	AgentManageOwn:       {"OAM", true},

	WorkflowRead:        {"OAM", true},
	WorkflowSummaryRead: {"OAMG", true},
	AutopilotRead:       {"OAM", true},
	RunRead:             {"OAM", true},
	RunTranscriptRead:   {"OAM", true},
	RunToolOutputRead:   {"OAM", true},
	BulkExport:          {"OA", true},

	StatusManage:        {"OA", false},
	PropertyManage:      {"OA", false},
	QuickActionManage:   {"OA", false},
	DeploymentRecord:    {"OA", false},
	TaskTranscriptPurge: {"OA", false},
	ChannelManage:       {"OA", false},
	VaultConnect:        {"OA", false},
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
	GitHubReadGrantManage: {"O", false},
	StuckWorkNotice:       {"O", false},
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
	AgentCreate:           {"OA", false},
	AgentManageAny:        {"OA", true},
	AgentInstructionsRead: {"OAM", true},
	AgentSecretsReadOwn:   {"OAM", true},
	AgentSecretsReadAny:   {"O", true},
	SkillImportHosted:     {"O", false},
	SkillRead:             {"OAM", true},
	SkillManageAny:        {"OA", true},
	SquadCreate:           {"OA", false},
	SquadManageAny:        {"OA", true},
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

var builtInRoles = [...]struct {
	name string
	key  rune
}{
	{"owner", 'O'},
	{"admin", 'A'},
	{"member", 'M'},
	{"guest", 'G'},
}

// Can denies unknown roles, unknown actions and unresolved resources.
// It is a role-level decision; existing actor, ownership and row-level checks
// remain necessary at callers until those areas are migrated.
func Can(role string, action Capability, resource Resource) bool {
	d, known := definitions[action]
	if !known || !resource.Visible || (d.listed && !resource.Listed) || (strings.HasSuffix(string(action), ".own") && !resource.Owned) {
		return false
	}
	for _, builtIn := range builtInRoles {
		if role == builtIn.name {
			return strings.ContainsRune(d.roles, builtIn.key) || (action == AppConnectionManage && resource.TeamConnectionGranted && builtIn.key == 'M')
		}
	}
	return false
}

// BuiltInGrantees lists roles for authorization refusal messages.
func BuiltInGrantees(action Capability, resource Resource) []string {
	var grantees []string
	for _, builtIn := range builtInRoles {
		if Can(builtIn.name, action, resource) {
			grantees = append(grantees, builtIn.name)
		}
	}
	return grantees
}
