package domain

import (
	"time"

	"github.com/google/uuid"
)

// AuditAction — tipo de ação auditada.
type AuditAction string

const (
	ActionTenantCreated       AuditAction = "tenant.created"
	ActionTenantDeactivated   AuditAction = "tenant.deactivated"
	ActionTenantSuspended     AuditAction = "tenant.suspended"
	ActionTenantInboxSettings AuditAction = "tenant.inbox_settings_updated"
	ActionContactKindChanged  AuditAction = "contact.kind_changed"
	ActionContactUpdated      AuditAction = "contact.updated"
	ActionContactNoteChanged  AuditAction = "contact.note_changed"
	// ADR-0018: accounts, classification, company links and internal identities.
	ActionAccountCreated           AuditAction = "account.created"
	ActionAccountUpdated           AuditAction = "account.updated"
	ActionContactClassified        AuditAction = "contact.classified"
	ActionContactReclassified      AuditAction = "contact.reclassified"
	ActionContactAccountLinked     AuditAction = "contact.account_linked"
	ActionContactAccountUnlinked   AuditAction = "contact.account_unlinked"
	ActionContactPrimaryAccount    AuditAction = "contact.primary_account_changed"
	ActionUserIdentityCreated      AuditAction = "user.identity_created"
	ActionUserIdentityVerified     AuditAction = "user.identity_verified"
	ActionUserIdentityRevoked      AuditAction = "user.identity_revoked"
	ActionIdentityConflictFound    AuditAction = "identity.conflict_found"
	ActionIdentityConflictResolved AuditAction = "identity.conflict_resolved"
	ActionConversationKindChanged  AuditAction = "conversation.kind_changed"
	ActionTopicAccountLinked       AuditAction = "topic.account_linked"
	ActionTopicAccountUnlinked     AuditAction = "topic.account_unlinked"
	ActionTenantAIIntegration      AuditAction = "tenant.ai_integration_updated"
	ActionGroupEnabled             AuditAction = "group.enabled"
	ActionGroupDisabled            AuditAction = "group.disabled"
	ActionGroupHistoryDeleted      AuditAction = "group.history_deleted"
	// GROUPCONV.1: an attendance (a 'group' conversation) was opened for a group. Metadata: conversation id, created, queue id.
	ActionGroupAttendanceOpened AuditAction = "group.attendance_opened"
	// ADR-0060: the group copilot. Metadata is ids, enums and counts only, never a message or a memory text.
	ActionGroupAIEnabled         AuditAction = "group.ai_enabled"
	ActionGroupAIDisabled        AuditAction = "group.ai_disabled"
	ActionGroupMemoryErased      AuditAction = "group.memory_erased"
	ActionGroupMemoryItemChanged AuditAction = "group.memory_item_changed"
	ActionGroupImportUploaded    AuditAction = "group.import_uploaded"
	ActionGroupImportDiscarded   AuditAction = "group.import_discarded"
	ActionGroupImportReprocessed AuditAction = "group.import_reprocessed"
	ActionGroupProposalApproved  AuditAction = "group.proposal_approved"
	ActionGroupProposalRejected  AuditAction = "group.proposal_rejected"
	ActionGroupPurposeSet        AuditAction = "group.purpose_set"
	ActionGroupAccountLinked     AuditAction = "group.account_linked"
	ActionGroupAccountUnlinked   AuditAction = "group.account_unlinked"
	// ActionGroupAdditionalAccountLinked/Unlinked: a SECOND (or further) client linked to a group that
	// represents more than one at once (ADR-0059 addendum 8 — e.g. a "swap"/peering group between two of the
	// tenant's own clients). Distinct from ActionGroupAccountLinked/Unlinked, which is the group's ONE
	// primary client (wa_groups.account_id) — this never touches that column.
	ActionGroupAdditionalAccountLinked   AuditAction = "group.additional_account_linked"
	ActionGroupAdditionalAccountUnlinked AuditAction = "group.additional_account_unlinked"
	ActionGroupAIObserverEnabled         AuditAction = "group.ai_observer_enabled"
	ActionGroupAIObserverDisabled        AuditAction = "group.ai_observer_disabled"
	ActionGroupAlertChannelEnabled       AuditAction = "group.alert_channel_enabled"
	ActionGroupAlertChannelDisabled      AuditAction = "group.alert_channel_disabled"
	// ADR-0015 addendum: identifying who writes in a group — alias (apparent name) and company/role, kept on
	// channel_participants, never on contacts (author_jid is often an opaque @lid, not a phone).
	ActionGroupParticipantAliasSet        AuditAction = "group.participant_alias_set"
	ActionGroupParticipantCompanyLinked   AuditAction = "group.participant_company_linked"
	ActionGroupParticipantCompanyUnlinked AuditAction = "group.participant_company_unlinked"
	// ADR-0061: Comunidades Operacionais — agrupador organizacional (nunca concede acesso a dados).
	ActionCommunityCreated          AuditAction = "community.created"
	ActionCommunityUpdated          AuditAction = "community.updated"
	ActionCommunityArchived         AuditAction = "community.archived"
	ActionCommunityItemLinked       AuditAction = "community.item_linked"
	ActionCommunityItemUnlinked     AuditAction = "community.item_unlinked"
	ActionCommunityItemReclassified AuditAction = "community.item_reclassified"
	// ActionAttendanceOpenedFromGroup: a group never gets a queue/SLA on its own (ADR-0015) — this fires only
	// when an agent explicitly clicks "abrir atendimento", creating a real Conversation+Ticket.
	ActionAttendanceOpenedFromGroup    AuditAction = "community.attendance_opened_from_group"
	ActionCommunityRuleCreated         AuditAction = "community.rule_created"
	ActionCommunityRuleUpdated         AuditAction = "community.rule_updated"
	ActionCommunityRuleDeleted         AuditAction = "community.rule_deleted"
	ActionCommunityRulesApplied        AuditAction = "community.rules_applied"
	ActionCommunitySuggestionGenerated AuditAction = "community.suggestion_generated"
	ActionCommunitySuggestionApproved  AuditAction = "community.suggestion_approved"
	ActionCommunitySuggestionRejected  AuditAction = "community.suggestion_rejected"
	ActionMembershipGranted            AuditAction = "membership.granted"
	ActionMembershipRevoked            AuditAction = "membership.revoked"
	ActionMembershipDeactivated        AuditAction = "membership.deactivated"
	ActionMembershipReactivated        AuditAction = "membership.reactivated"
	ActionMembershipRoleChanged        AuditAction = "membership.role_changed"
	ActionDeviceRevokedByAdmin         AuditAction = "device.revoked_by_admin"
	ActionInvitationCreated            AuditAction = "membership.invitation.created"
	ActionInvitationRevoked            AuditAction = "membership.invitation.revoked"
	ActionInvitationResent             AuditAction = "membership.invitation.resent"
	ActionInvitationAccepted           AuditAction = "membership.invitation.accepted"
	// ADR-0046: the invitee's sign-in account at the identity provider (prepared = created or refreshed, or left as the person's own).
	ActionInvitationLoginPrepared  AuditAction = "membership.invitation.login_prepared"
	ActionInvitationLoginDisabled  AuditAction = "membership.invitation.login_disabled"
	ActionConversationAssigned     AuditAction = "conversation.assigned"
	ActionConversationUnassigned   AuditAction = "conversation.unassigned"
	ActionConversationTransferred  AuditAction = "conversation.transferred"
	ActionConversationQueueChanged AuditAction = "conversation.queue_changed"
	ActionAgentEnabled             AuditAction = "agent.enabled"
	ActionAgentDisabled            AuditAction = "agent.disabled"
	ActionAgentQueueAssigned       AuditAction = "agent.queue_assigned"
	ActionAgentQueueRemoved        AuditAction = "agent.queue_removed"
	ActionAgentQueueAvailability   AuditAction = "agent.queue_availability_changed"
	ActionAgentQueueCapacity       AuditAction = "agent.queue_capacity_changed"
	ActionQueueCreated             AuditAction = "queue.created"
	ActionQueueUpdated             AuditAction = "queue.updated"
	ActionQueueDefaultChanged      AuditAction = "queue.default_changed"
	ActionQueueDeleted             AuditAction = "queue.deleted"
	ActionQueueSectorChanged       AuditAction = "queue.sector_changed"
	ActionQueueCalendarChanged     AuditAction = "queue.calendar_changed"
	ActionSectorCreated            AuditAction = "sector.created"
	ActionSectorUpdated            AuditAction = "sector.updated"
	ActionQuickReplyCreated        AuditAction = "quick_reply.created"
	ActionQuickReplyUpdated        AuditAction = "quick_reply.updated"
	// E1.3: the company's attendance header (switch and line) and a person's attendance name. Metadata never carries a message.
	ActionAttendanceHeaderUpdated  AuditAction = "attendance_header.updated"
	ActionAttendanceNameUpdated    AuditAction = "attendance_name.updated"
	ActionCalendarCreated          AuditAction = "calendar.created"
	ActionCalendarUpdated          AuditAction = "calendar.updated"
	ActionCalendarDeleted          AuditAction = "calendar.deleted"
	ActionCalendarSuspended        AuditAction = "calendar.suspension_added"
	ActionCalendarResumed          AuditAction = "calendar.suspension_removed"
	ActionShiftSet                 AuditAction = "agent.shift_set"
	ActionSLASaved                 AuditAction = "sla.policy_saved"
	ActionSLARemoved               AuditAction = "sla.policy_removed"
	ActionOverflowSaved            AuditAction = "overflow.policy_saved"
	ActionClosedNoticeSaved        AuditAction = "queue.closed_notice_saved"
	ActionOpenNoticeSaved          AuditAction = "queue.open_notice_saved"
	ActionOverflowRemoved          AuditAction = "overflow.policy_removed"
	ActionShiftCleared             AuditAction = "agent.shift_cleared"
	ActionRosterCreated            AuditAction = "oncall.roster_created"
	ActionRosterUpdated            AuditAction = "oncall.roster_updated"
	ActionOnCallAdded              AuditAction = "oncall.period_added"
	ActionOnCallRemoved            AuditAction = "oncall.period_removed"
	ActionTenantDefaultCalendar    AuditAction = "tenant.default_calendar_changed"
	ActionChannelLineQueueChanged  AuditAction = "channel.line_queue_changed"
	ActionParticipantInvited       AuditAction = "participant.invited"
	ActionParticipantAccepted      AuditAction = "participant.accepted"
	ActionParticipantRejected      AuditAction = "participant.rejected"
	ActionParticipantLeft          AuditAction = "participant.left"
	ActionChannelConnectionCreated AuditAction = "channel.connection_created"
	ActionChannelSessionStarted    AuditAction = "channel.session_started"
	ActionChannelSessionStopped    AuditAction = "channel.session_stopped"
	// ActionAIConversationSummarize (PRODUCT.7C1): recorded twice per
	// request — once BEFORE the provider call (metadata phase="requested",
	// never skippable: internal/ai/adapters.SummaryHandler refuses to call
	// the provider at all if this write fails) and once AFTER (metadata
	// phase="completed", with the real outcome/result_category). Metadata
	// never contains message content, the generated summary, or any PII —
	// see internal/ai/adapters/http.go's audit helpers.
	ActionAIConversationSummarize AuditAction = "ai.conversation.summarize"
	// OMNIRA Copilot (docs/product/COPILOT-WORKSPACE-API-CONTRACT.md): a question to the private assistant (counts and tool names only, never the text or
	// the answer) and the decisions on its proposals (the proposal id and kind, never the content).
	ActionCopilotAsk             AuditAction = "copilot.ask"
	ActionCopilotProposalConfirm AuditAction = "copilot.proposal_confirm"
	ActionCopilotProposalCancel  AuditAction = "copilot.proposal_cancel"
	ActionCopilotProposalEdit    AuditAction = "copilot.proposal_edit"

	// Retention policy (OMNIRA Copilot homologation): administration of how long each kind of data is kept. Counts and ids only, never content or a hold's reason.
	ActionRetentionPolicyUpdated    AuditAction = "retention.policy_updated"
	ActionRetentionSimulated        AuditAction = "retention.simulated"
	ActionRetentionExecuted         AuditAction = "retention.executed"
	ActionRetentionExecutionRefused AuditAction = "retention.execution_refused"
	ActionRetentionHoldCreated      AuditAction = "retention.hold_created"
	ActionRetentionHoldReleased     AuditAction = "retention.hold_released"

	// ADR-0048 (Headless): administration of external applications. Never carries a secret or a token.
	ActionExternalAppCreated           AuditAction = "external_app.created"
	ActionExternalAppUpdated           AuditAction = "external_app.updated"
	ActionExternalAppSuspended         AuditAction = "external_app.suspended"
	ActionExternalAppReactivated       AuditAction = "external_app.reactivated"
	ActionExternalAppRevoked           AuditAction = "external_app.revoked"
	ActionExternalAppCredentialIssued  AuditAction = "external_app.credential_issued"
	ActionExternalAppCredentialRevoked AuditAction = "external_app.credential_revoked"
	ActionConversationTakenOver        AuditAction = "conversation.takeover_external"
	ActionExternalWebhookCreated       AuditAction = "external_app.webhook_created"
	ActionExternalWebhookUpdated       AuditAction = "external_app.webhook_updated"
	ActionExternalWebhookDeleted       AuditAction = "external_app.webhook_deleted"
	ActionExternalWebhookSecretRotated AuditAction = "external_app.webhook_secret_rotated"
	ActionExternalWebhookRetried       AuditAction = "external_app.webhook_delivery_retried"
	// ActionTicketCreateAttemptReconciled: a person with ticket.reconcile recorded what a stuck ERP create attempt really became (the
	// external ticket exists, or it was not created). Metadata: resolution, from_state, verified, provider/external id; never a note text.
	ActionTicketCreateAttemptReconciled AuditAction = "ticket.create_attempt_reconciled"
	// ActionTicketNoteSubmitted: a person (or a Hub agent) sent a note to the CRM ticket of a conversation. Written BEFORE the request leaves (no audit, no send).
	// Metadata: local_ticket_id, provider, external_ticket_id, content_chars, private; NEVER the text. The outcome lives on the attempt (the resource id).
	ActionTicketNoteSubmitted AuditAction = "ticket.note_submitted"
	// ActionTicketFollowupSubmitted: a follow-up WITH FILES was sent to the CRM ticket of a conversation. Written BEFORE the first request leaves. Metadata: ids of the
	// attempt/ticket/conversation, counts of selected messages and files, size and sha256 of each file, private; NEVER the text nor a file name's content.
	ActionTicketFollowupSubmitted AuditAction = "ticket.followup_submitted"
	// ActionTicketFollowupFilesRetried: a person asked to send again files the CRM had refused (same follow-up). Metadata: attempt id, file ids, counts, result per class.
	ActionTicketFollowupFilesRetried AuditAction = "ticket.followup_files_retried"
	// ActionTicketFollowupResolved: a person recorded what they found in the CRM about an uncertain follow-up or files (exists / missing). A record, never a send.
	ActionTicketFollowupResolved AuditAction = "ticket.followup_resolved"
	// ActionTicketFollowupReadChecked: the CRM ticket's timeline was READ to settle an uncertain follow-up or files. Metadata: ids, counts and the result, never the
	// text, a file name or a URL. Nothing is sent to the CRM.
	ActionTicketFollowupReadChecked AuditAction = "ticket.followup_read_checked"
)

// AuditOutcome — resultado da operação.
type AuditOutcome string

const (
	OutcomeSuccess AuditOutcome = "success"
	OutcomeFailure AuditOutcome = "failure"
)

// ResourceType — tipo de recurso sendo modificado.
type ResourceType string

const (
	ResourceTenant              ResourceType = "tenant"
	ResourceMembership          ResourceType = "membership"
	ResourceDevice              ResourceType = "device"
	ResourceRole                ResourceType = "role"
	ResourceConversation        ResourceType = "conversation"
	ResourceChannelConnection   ResourceType = "channel_connection"
	ResourceAgentProfile        ResourceType = "agent_profile"
	ResourceQueue               ResourceType = "queue"
	ResourceContact             ResourceType = "contact"
	ResourceGroup               ResourceType = "wa_group"
	ResourceAccount             ResourceType = "customer_account"
	ResourceUserIdentity        ResourceType = "user_channel_identity"
	ResourceIdentityConflict    ResourceType = "identity_conflict"
	ResourceTopic               ResourceType = "topic_thread"
	ResourceSector              ResourceType = "sector"
	ResourceCalendar            ResourceType = "calendar"
	ResourceOnCallRoster        ResourceType = "on_call_roster"
	ResourceAgentShift          ResourceType = "agent_shift"
	ResourceOverflowPolicy      ResourceType = "overflow_policy"
	ResourceSLAPolicy           ResourceType = "sla_policy"
	ResourceExternalApp         ResourceType = "external_app"
	ResourceChannelParticipant  ResourceType = "channel_participant"
	ResourceTicketCreateAttempt ResourceType = "ticket_external_create_attempt"
	ResourceTicketNoteAttempt   ResourceType = "ticket_external_note_attempt"
	ResourceQuickReply          ResourceType = "quick_reply"
	// ADR-0061.
	ResourceCommunity         ResourceType = "operational_community"
	ResourceCommunityItemLink ResourceType = "community_item_link"
)

// AuditEvent — evento de auditoria.
type AuditEvent struct {
	ID            uuid.UUID
	TenantID      uuid.UUID
	ActorID       uuid.UUID // UserID que executou a ação
	Action        AuditAction
	ResourceType  ResourceType
	ResourceID    uuid.UUID
	Outcome       AuditOutcome
	CorrelationID uuid.UUID // ID para correlacionar operações relacionadas
	CausationID   uuid.UUID // ID da operação que causou esta (para rastreabilidade)
	Metadata      map[string]interface{}
	CreatedAt     time.Time
}

// NewAuditEvent — factory com validação básica.
func NewAuditEvent(
	tenantID uuid.UUID,
	actorID uuid.UUID,
	action AuditAction,
	resourceType ResourceType,
	resourceID uuid.UUID,
	outcome AuditOutcome,
	correlationID uuid.UUID,
) (*AuditEvent, error) {
	if tenantID == uuid.Nil {
		return nil, ErrInvalidTenantID
	}
	if actorID == uuid.Nil {
		return nil, ErrInvalidActorID
	}

	// Se correlationID não for fornecido, gerar um novo
	if correlationID == uuid.Nil {
		correlationID = uuid.New()
	}

	return &AuditEvent{
		ID:            uuid.New(),
		TenantID:      tenantID,
		ActorID:       actorID,
		Action:        action,
		ResourceType:  resourceType,
		ResourceID:    resourceID,
		Outcome:       outcome,
		CorrelationID: correlationID,
		Metadata:      make(map[string]interface{}),
		CreatedAt:     time.Now().UTC(),
	}, nil
}

// SetMetadata — adiciona metadados ao evento.
func (e *AuditEvent) SetMetadata(key string, value interface{}) {
	e.Metadata[key] = value
}

// SetCausationID — rastreia origem da ação.
func (e *AuditEvent) SetCausationID(id uuid.UUID) {
	e.CausationID = id
}
