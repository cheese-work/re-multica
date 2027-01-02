package handler

import (
	"reflect"
	"strings"
	"testing"
)

// Classify even non-wire fields. Any new field needs an explicit decision.
func TestPilotResponseFields(t *testing.T) {
	for _, tc := range []struct {
		typ        reflect.Type
		send, omit string
	}{
		{reflect.TypeOf(AgentTaskResponse{}),
			`ID AgentID RuntimeID IssueID WorkspaceID WorkspaceSlug IssueTitle Status DispatchedAt StartClaimSupported
Agent ProjectID`,
			`deliveredCommentRevisions observeDifficulty AuthToken Restricted ModelConnection CancelledByCommentChange
ReassignedToTaskID ReassignedToAgentID CancelledBy IssueIdentifier RemoteMCPConnections PluginHookTools
RemoteMCPDaemonToken WorkspaceContext IssueStatuses IssueStatusesOmitted ParkedStatusKeys ProjectWorkflow
ThreadName Priority StartedAt CompletedAt TranscriptPurgedAt TranscriptPurgedBy Result Error
FailureReason ProviderWaitReason QueueWait Attempt MaxAttempts ParentTaskID IsLeaderTask LeaderRoleResolved DocsEnabled
AgentQuestionsEnabled ReplyActionsEnabled ConnectedApps AppsGatewayToken Repos ProjectTitle
ProjectDescription ProjectArchived ProjectResources CreatedAt PriorSessionID IsProjectMainChat
ProjectChatMemberLocale PriorWorkDir ModelOverride PriorSessionResumeUnavailable WorkDir RelativeWorkDir
DurableWorkDir RelativeDurableWorkDir BranchName TriggerCommentID CoalescedCommentIDs CoalescedComments
DeliveredCommentIDs SupplementCapability SupplementCommentIDs CanSupplement TriggerThreadID
TriggerReplyOverride TriggerReplyParentID TriggerCommentContent TriggerSummary TriggerAuthorType
TriggerAuthorName NewCommentCount NewCommentsSince ProcessCleanupCapability StartProgressPublished
TriggerCommentEditedAt TriggerCommentRevision NewCommentsDeltaKnown IssueStateDeltaKnown
IssueChangedFields IssueStatus IssueAssigneeType IssueAssigneeID IssueDueDate IssueDeadlineBasis IssueDueDateLocked FirstTurnIssue ChatSessionID
ChatChannelType ChatChannelDeliversFiles ChatType ChatNoticeLocale ChatSource ChatInThread ChatMessage
ChatSkillMessage ChatResumeMessage ChatMessageAttachments ChatIntro AutopilotRunID AutopilotID
AutopilotTitle AutopilotDescription AutopilotSource AutopilotTriggerPayload DocID DocThreadID
DocCommentID DocTitle DocThreadQuote DocCommentContent DocCommentAuthorName QuickCreatePrompt
QuickCreatePriority QuickCreateDueDate QuickCreateAttachmentIDs QuickCreateSourceContext WakeupID
WakeupSystemRule WakeupJoined HandoffNote SquadID SquadName ParentIssueID ParentIssueIdentifier
ParentIssue ExperienceCards ConfirmedAnswers RequestingUserName RequestingUserProfileDescription InitiatorType
InitiatorID InitiatorName InitiatorEmail Kind Attribution Usage Preset stepPreset ChatFeishuSource
RuntimeMode RuntimeOwnerID AccountableUserID InitiatorGitHubLogin InitiatorGitName InitiatorGitEmail
AgentGitIdentityMode GitHubBotName GitHubBotEmail CodeVerification CapacitySpillFromRuntimeID CapacitySpillReason
NeedsVerificationFrom`},
		{reflect.TypeOf(TaskAgentData{}),
			`ID Name Instructions Model ThinkingLevel ServiceTier`,
			`Skills SkillRefs CustomEnv CustomArgs McpConfig DisabledRuntimeSkills RuntimeConfig AppsOverlayMerged
McpConfigWithoutApps`},
	} {
		seen := map[string]bool{}
		for _, name := range strings.Fields(tc.send + " " + tc.omit) {
			if _, ok := tc.typ.FieldByName(name); !ok || seen[name] {
				t.Fatalf("%s.%s unknown or repeated", tc.typ, name)
			}
			seen[name] = true
		}
		for i := 0; i < tc.typ.NumField(); i++ {
			if name := tc.typ.Field(i).Name; !seen[name] {
				t.Errorf("classify %s.%s for pilot claims", tc.typ, name)
			}
		}
	}
}
