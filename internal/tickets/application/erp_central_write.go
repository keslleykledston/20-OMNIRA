package application

// Preview and confirmation of a write to an ERP ticket (group-operations F6, P07: "preview explícito do destino, texto/mídia selecionada, visibilidade e agente; confirmar
// mutação externa"). The preview writes NOTHING to the ERP: it answers what WILL be sent and a confirmation token. The write is the follow-up flow that already exists
// (one attempt before anything leaves, the text once, each file's own result, reconciliation by reading, retry of only the failed file); this file adds the door in front of it.
//
// The token is a random 32-byte secret shown once to the person who previewed. OMNIRA keeps only its sha256, with the hash of the payload (the follow-up's own request hash
// extended with the selected messages and the demand), the person, the conversation, the ticket and a short expiry (erp_write_intents, 000255): no text, no file and no secret
// is stored, and nothing is queued. The write needs the token AND an identical payload; the first write consumes it. The SAME idempotency key with the same payload still
// reaches the idempotent flow (it answers what already happened); another key is refused. A write refused before anything left gives the token back.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// Confirmation refusals (all 409 with a stable code, nothing sent).
var (
	ErrConfirmationRequired = errors.New("tickets: a confirmation token from the preview is required")
	ErrConfirmationInvalid  = errors.New("tickets: the confirmation token is not valid for this person, conversation and ticket")
	ErrConfirmationExpired  = errors.New("tickets: the confirmation token expired")
	ErrConfirmationUsed     = errors.New("tickets: the confirmation token was already used")
	ErrConfirmationMismatch = errors.New("tickets: what is being sent differs from what was previewed")
	// ErrEquivalentWriteInProgress: ANOTHER confirmation (another preview, another token) of the very same comment to the same ERP ticket is being sent or was confirmed by the ERP in
	// the last 10 minutes. Nothing is sent by this call; the person looks at the ticket before sending the same comment again (409 equivalent_write_in_progress).
	ErrEquivalentWriteInProgress = errors.New("tickets: an equivalent comment is being sent or was just sent to this ERP ticket")
)

// UncertainWriteError: the same comment was sent to this ticket before and the ERP's answer was lost (outcome unknown): it may already be there. It is NOT sent again (no blind
// retry): the person reconciles it by reading the ERP (.../ticket/followup/{attempt_id}/reconcile) and decides. The token stays valid.
type UncertainWriteError struct{ AttemptID uuid.UUID }

func (e *UncertainWriteError) Error() string {
	return "tickets: the same comment has an uncertain outcome in the ERP: reconcile it before sending again"
}

// ERPWriteCommand is the payload of a follow-up (comment with messages and files) as the person built it: the same fields as the follow-up route. The destination is the
// DEMAND (its ticket is resolved on the server, never named).
type ERPWriteCommand struct {
	TenantID       uuid.UUID
	ConversationID uuid.UUID
	ServiceCaseID  uuid.UUID
	Content        string
	Private        *bool
	MessageIDs     []uuid.UUID
	AttachmentIDs  []uuid.UUID
}

// WithSubjectEvidence resolves "include the subject's evidence" ON THE SERVER: the (non-private) messages the demand holds as evidence, oldest first, merged after the ones the
// person already selected (no duplicates). The client never names them, and the preview lists every one. The same doors as the write run first (tenant, ticket.update, the
// demand of THIS conversation); more than MaxFollowupMessages in all is refused (ErrFollowupInvalid), never silently cut.
func (s *ERPCentralService) WithSubjectEvidence(ctx context.Context, cmd ERPWriteCommand) (ERPWriteCommand, error) {
	tc, err := s.enter(ctx, cmd.TenantID, cmd.ConversationID)
	if err != nil {
		return cmd, err
	}
	if err := s.require(ctx, tc, PermissionTicketUpdate); err != nil {
		return cmd, err
	}
	inConv, err := s.store.CaseInConversation(ctx, cmd.TenantID, cmd.ConversationID, cmd.ServiceCaseID)
	if err != nil {
		return cmd, err
	}
	if !inConv {
		return cmd, ports.ErrCaseNotInConversation
	}
	ids, err := s.store.CaseEvidenceMessageIDs(ctx, cmd.TenantID, cmd.ServiceCaseID, MaxFollowupMessages)
	if err != nil {
		return cmd, err
	}
	merged := append([]uuid.UUID{}, cmd.MessageIDs...)
	seen := map[uuid.UUID]bool{}
	for _, id := range merged {
		seen[id] = true
	}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			merged = append(merged, id)
		}
	}
	if len(merged) > MaxFollowupMessages {
		return cmd, ErrFollowupInvalid
	}
	cmd.MessageIDs = merged
	return cmd, nil
}

// ERPPreviewFile is one file the write would attach.
type ERPPreviewFile struct {
	MessageID uuid.UUID
	Name      string
	MIME      string
	SizeBytes int64
}

// ERPPreview is what WILL be sent, and the token that confirms it.
type ERPPreview struct {
	Action            string
	CompanyID         string
	Provider          string
	ExternalTicketID  string
	TicketStatusCode  string
	TicketStatusLabel string
	ServiceCaseID     uuid.UUID
	LocalTicketID     uuid.UUID
	Content           string
	ContentChars      int
	Private           bool
	AuthorUserID      uuid.UUID
	AuthorName        string
	Messages          []ports.MessageBrief
	Files             []ERPPreviewFile
	TotalFileBytes    int64
	ConfirmationToken string
	ExpiresAt         time.Time
}

// erpWriteTarget: the ticket of the demand and the checked pieces of the payload.
type erpWriteTarget struct {
	tc       *tenancydomain.TenantContext
	company  string
	ticket   *ticketsdomain.Ticket
	provider string
	external string
	content  string
	private  bool
	files    []ports.NewFollowupFile
	messages []ports.MessageBrief
	hash     string
	request  string // the follow-up flow's own request hash (what its attempts are filed under)
}

func tokenHashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// erpPayloadHash fingerprints the effective write: the follow-up flow's own request hash (tenant, local ticket, provider, ERP ticket, visibility, normalized text, each file's
// message and content hash) plus the demand and the selected messages (as a set).
func erpPayloadHash(requestHash string, caseID uuid.UUID, messageIDs []uuid.UUID) string {
	ids := make([]string, 0, len(messageIDs))
	for _, id := range messageIDs {
		ids = append(ids, id.String())
	}
	sort.Strings(ids)
	sum := sha256.Sum256([]byte(strings.Join([]string{"erp-write/1", requestHash, caseID.String(), strings.Join(ids, ",")}, "\n")))
	return hex.EncodeToString(sum[:])
}

// target runs the checks BOTH the preview and the write make, in the caller's session: the doors, the demand of THIS conversation and its linked, active ticket, the company of
// the group, what the connector can do, the selection of messages and files (the follow-up flow's own checks) and the payload hash.
func (s *ERPCentralService) target(ctx context.Context, cmd ERPWriteCommand) (*erpWriteTarget, error) {
	tc, err := s.enter(ctx, cmd.TenantID, cmd.ConversationID)
	if err != nil {
		return nil, err
	}
	if err := s.require(ctx, tc, PermissionTicketUpdate); err != nil {
		return nil, err
	}
	if err := authorizeConversationActor(ctx, s.perms, s.conversation, cmd.ConversationID, tc.ActorID); err != nil {
		return nil, err
	}
	if cmd.ServiceCaseID == uuid.Nil || cmd.Private == nil || strings.TrimSpace(cmd.Content) == "" {
		return nil, ErrInvalidERPRequest
	}
	if len(cmd.AttachmentIDs) > MaxFollowupAttachments {
		return nil, ErrTooManyAttachments
	}
	if len(cmd.MessageIDs) > MaxFollowupMessages || !uniqueIDs(cmd.MessageIDs) || !uniqueIDs(cmd.AttachmentIDs) {
		return nil, ErrFollowupInvalid
	}
	content, err := connectors.ValidateTicketNote(cmd.Content)
	if err != nil {
		return nil, ErrNoteInvalid
	}
	inConv, err := s.store.CaseInConversation(ctx, cmd.TenantID, cmd.ConversationID, cmd.ServiceCaseID)
	if err != nil {
		return nil, err
	}
	if !inConv {
		return nil, ports.ErrCaseNotInConversation
	}
	ticket, err := s.store.TicketOfCase(ctx, cmd.TenantID, cmd.ServiceCaseID)
	if err != nil {
		return nil, err
	}
	if ticket == nil || ticket.ConversationID != cmd.ConversationID || !isActiveLocalStatus(ticket.Status) {
		return nil, ErrNoActiveTicket
	}
	hasProvider := ticket.Provider != nil && strings.TrimSpace(*ticket.Provider) != ""
	hasExternal := ticket.ExternalTicketID != nil && strings.TrimSpace(*ticket.ExternalTicketID) != ""
	if hasProvider != hasExternal {
		return nil, ErrInconsistentExternalLink
	}
	if !hasProvider {
		return nil, ErrTicketNotLinked
	}
	target, err := s.resolve(ctx, cmd.TenantID, cmd.ConversationID)
	if err != nil {
		return nil, err
	}
	if target.state != BrowseStateOK {
		return nil, &ports.ResolutionError{Code: ports.ResolutionNoConfiguration, Message: "the ERP is not configured for this company"}
	}
	if err := needCompany(target); err != nil {
		return nil, err
	}
	if target.rt.TicketingConnector.Name() != *ticket.Provider {
		return nil, ErrProviderMismatch
	}
	if _, ok := target.rt.TicketingConnector.(connectors.TicketNoter); !ok {
		return nil, ErrNoteNotSupported
	}
	var files []ports.NewFollowupFile
	if len(cmd.AttachmentIDs) > 0 {
		if _, ok := target.rt.TicketingConnector.(connectors.TicketAttachmentUploader); !ok || s.followup == nil {
			return nil, ErrAttachmentsNotSupported
		}
	}
	if s.followup != nil {
		media := s.followup.media
		inSel, err := media.MessagesInConversation(ctx, cmd.ConversationID, cmd.MessageIDs)
		if err != nil {
			return nil, err
		}
		if !inSel {
			return nil, ErrSelectionOutsideConversation
		}
		if files, err = s.followup.describeAttachments(ctx, cmd.ConversationID, cmd.AttachmentIDs); err != nil {
			return nil, err
		}
	}
	all := append(append([]uuid.UUID{}, cmd.MessageIDs...), cmd.AttachmentIDs...)
	briefs, ok, err := s.store.DescribeMessages(ctx, cmd.TenantID, cmd.ConversationID, dedupIDs(all), &cmd.ServiceCaseID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrSelectionOutsideConversation
	}
	req := followupRequestHash(cmd.TenantID, ticket.ID, *ticket.Provider, *ticket.ExternalTicketID, *cmd.Private, content, files)
	return &erpWriteTarget{tc: tc, company: target.company, ticket: ticket, provider: *ticket.Provider, external: *ticket.ExternalTicketID, content: content, private: *cmd.Private,
		files: files, messages: briefs, request: req, hash: erpPayloadHash(req, cmd.ServiceCaseID, cmd.MessageIDs)}, nil
}

func isActiveLocalStatus(st ticketsdomain.Status) bool {
	switch string(st) {
	case "open", "in_progress", "waiting":
		return true
	}
	return false
}

func dedupIDs(ids []uuid.UUID) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// PreviewWrite shows what WILL be sent to the ERP ticket of the demand and records the intent behind a one-time confirmation token. Nothing leaves OMNIRA.
func (s *ERPCentralService) PreviewWrite(ctx context.Context, cmd ERPWriteCommand) (*ERPPreview, error) {
	t, err := s.target(ctx, cmd)
	if err != nil {
		erpOps.Inc("preview_refused")
		return nil, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	token := "erpc_" + base64.RawURLEncoding.EncodeToString(raw)
	expires := s.now().UTC().Add(s.intentTTL)
	caseID := cmd.ServiceCaseID
	if _, err := s.store.CreateIntent(ctx, ports.NewWriteIntent{ConversationID: cmd.ConversationID, ActorUserID: t.tc.ActorID, Action: "followup", ServiceCaseID: &caseID,
		ExternalTicketID: t.external, PayloadHash: t.hash, TokenHash: tokenHashOf(token), ExpiresAt: expires}); err != nil {
		return nil, err
	}
	name, _ := s.store.DisplayName(ctx, t.tc.ActorID)
	p := &ERPPreview{Action: "followup", CompanyID: t.company, Provider: t.provider, ExternalTicketID: t.external, TicketStatusCode: derefOr(t.ticket.ExternalStatus, ""),
		TicketStatusLabel: derefOr(t.ticket.ExternalStatusLabel, ""), ServiceCaseID: cmd.ServiceCaseID, LocalTicketID: t.ticket.ID, Content: t.content,
		ContentChars: utf8.RuneCountInString(t.content), Private: t.private, AuthorUserID: t.tc.ActorID, AuthorName: name, Messages: t.messages, ConfirmationToken: token, ExpiresAt: expires}
	for _, f := range t.files {
		p.Files = append(p.Files, ERPPreviewFile{MessageID: f.SourceMessageID, Name: f.Name, MIME: f.MIME, SizeBytes: f.SizeBytes})
		p.TotalFileBytes += f.SizeBytes
	}
	erpOps.Inc("preview_ok")
	return p, nil
}

// ERPConfirmCommand: the payload of the write, the token of the preview and the idempotency key of the follow-up.
type ERPConfirmCommand struct {
	ERPWriteCommand
	Token          string
	IdempotencyKey string
}

// ERPConfirmation is what a confirmed write carries back: the hash of the token to give back if the write is refused before anything left.
type ERPConfirmation struct {
	TokenHash string
	Replay    bool
}

// ConfirmWrite checks the token against the payload and consumes it. It runs BEFORE the follow-up flow; when it returns no error the caller may hand the same payload to
// AddExternalTicketFollowup. Every refusal is a 409 with a stable code and nothing was sent.
func (s *ERPCentralService) ConfirmWrite(ctx context.Context, cmd ERPConfirmCommand) (*ERPConfirmation, error) {
	if strings.TrimSpace(cmd.Token) == "" {
		erpOps.Inc("confirm_refused")
		return nil, ErrConfirmationRequired
	}
	if !idempotencyKeyPattern.MatchString(cmd.IdempotencyKey) {
		erpOps.Inc("confirm_refused")
		return nil, ErrInvalidIdempotencyKey
	}
	t, err := s.target(ctx, cmd.ERPWriteCommand)
	if err != nil {
		erpOps.Inc("confirm_refused")
		return nil, err
	}
	// no blind retry: the same comment whose outcome is unknown may already be in the ERP; only the idempotent replay of its own key passes
	if id, key, found, err := s.store.UnresolvedFollowup(ctx, cmd.TenantID, t.ticket.ID, t.request); err != nil {
		return nil, err
	} else if found && key != cmd.IdempotencyKey {
		erpOps.Inc("confirm_refused")
		return nil, &UncertainWriteError{AttemptID: id}
	}
	caseID := cmd.ServiceCaseID
	hash := tokenHashOf(cmd.Token)
	// the EQUIVALENT operation (same ERP ticket, same payload) made with another preview's token: serialized here (the lock lasts until the confirmation commits, which happens
	// before the send starts) so two clicks of two previews never put the same comment in the ERP twice
	st, attempt, err := s.store.EquivalentWrite(ctx, cmd.TenantID, cmd.ConversationID, t.external, t.hash, hash, cmd.IdempotencyKey, s.now().UTC())
	if err != nil {
		return nil, err
	}
	switch st {
	case ports.EquivalentUncertain:
		erpOps.Inc("confirm_refused")
		return nil, &UncertainWriteError{AttemptID: attempt}
	case ports.EquivalentInProgress, ports.EquivalentRecentSuccess:
		erpOps.Inc("confirm_refused")
		return nil, ErrEquivalentWriteInProgress
	}
	outcome, err := s.store.ConsumeIntent(ctx, cmd.TenantID, cmd.ConversationID, t.tc.ActorID, hash, t.hash, t.external, &caseID, cmd.IdempotencyKey, s.now().UTC())
	if err != nil {
		return nil, err
	}
	switch outcome {
	case ports.IntentConsumed:
		s.record(ctx, t.tc, ActionERPWriteConfirmed, cmd.ConversationID, func(ev *auditdomain.AuditEvent) {
			ev.SetMetadata("service_case_id", caseID.String())
			ev.SetMetadata("external_ticket_id", t.external)
			ev.SetMetadata("message_count", itoa(len(cmd.MessageIDs)))
			ev.SetMetadata("attachment_count", itoa(len(t.files)))
			ev.SetMetadata("private", boolStr(t.private))
		})
		erpOps.Inc("confirm_ok")
		return &ERPConfirmation{TokenHash: hash}, nil
	case ports.IntentReplay:
		erpOps.Inc("confirm_replay")
		return &ERPConfirmation{TokenHash: hash, Replay: true}, nil
	}
	erpOps.Inc("confirm_refused")
	switch outcome {
	case ports.IntentExpired:
		return nil, ErrConfirmationExpired
	case ports.IntentUsed:
		return nil, ErrConfirmationUsed
	case ports.IntentMismatched:
		return nil, ErrConfirmationMismatch
	}
	return nil, ErrConfirmationInvalid
}

// ReleaseConfirmation gives the token back when the write was refused before anything left (a file the pipeline refused, a selection outside the conversation): the person
// fixes the payload and previews again or retries; a write that reached the ERP (or left an attempt) keeps the token consumed.
func (s *ERPCentralService) ReleaseConfirmation(ctx context.Context, tenantID, actor uuid.UUID, c *ERPConfirmation, idempotencyKey string) {
	if c == nil || c.Replay {
		return
	}
	if err := s.store.ReleaseIntent(ctx, tenantID, actor, c.TokenHash, idempotencyKey); err == nil {
		erpOps.Inc("confirm_released")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func boolStr(b bool) string { return strconv.FormatBool(b) }
