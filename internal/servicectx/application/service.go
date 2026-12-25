// Package application holds the use cases of Service Context & Operations (ADR-0049). Workspace, API and flows all call this one service: the rules
// live here, never in the frontend (ADR-09).
package application

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/conversationcontrol"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/servicectx/domain"
	"github.com/omnira/omnira/internal/servicectx/ports"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// Permissions (migration 000150).
const (
	PermRead         = "service.read"
	PermCreate       = "service.create"
	PermUpdate       = "service.update"
	PermClose        = "service.close"
	PermAssign       = "service.assign"
	PermLinkExternal = "service.link_external"
	PermGroupRead    = "group.read" // the key that lets someone read a WhatsApp group (and so decide anything about its attendance)
	// service.request_external stays a permission key in the database (roles hold it) but nothing checks it any more: asking the CRM to create
	// something is ticket.create on the tickets flow (K3G-CRM-INTEGRATION.md).
)

// Audit actions and resource types (plain strings: the shared audit domain file stays untouched).
const (
	ActionSessionOpened     = "service_session.opened"
	ActionSessionClassified = "service_session.classified"
	ActionSessionStatus     = "service_session.status_changed"
	ActionSessionClosed     = "service_session.closed"
	ActionSessionReopened   = "service_session.reopened"
	ResourceSession         = "service_session"
)

type Service struct {
	repo         ports.Repository
	authz        ports.Authorizer
	audit        ports.Auditor
	events       ports.Events
	links        ports.LinkCounter
	timeline     ports.TimelineRepository
	cases        ports.CaseRepository
	tasks        ports.TaskRepository
	ctxRepo      ports.ContextRepository
	catalog      ports.CatalogRepository
	ext          ports.ExternalRepository
	gateways     ports.GatewayResolver
	gatewayTO    time.Duration
	reopenWindow time.Duration
	metrics      Metrics
	announcer    ports.Announcer // optional: tells the customer the protocol opened / ended
}

// Metrics is the counter surface of the module (closed label sets only; never an id or a text). Optional.
type Metrics interface {
	Inc(name string, labels ...string)
}

type noMetrics struct{}

func (noMetrics) Inc(string, ...string) {}

// WithAnnouncer installs how the customer is told that the protocol opened or ended. nil (the default) tells nobody.
func (s *Service) WithAnnouncer(a ports.Announcer) *Service {
	s.announcer = a
	return s
}

// announceMode maps who is acting to how a customer notice may be queued (ok=false: this caller sends nothing, e.g. a flow or an integration).
func (c caller) announceMode() (mode ports.AnnounceMode, actor uuid.UUID, ok bool) {
	switch {
	case c.system && c.onBehalf != nil:
		return ports.AnnounceDelegatedSystem, *c.onBehalf, true
	case !c.system && c.tc.Source == tenancydomain.AccessSourceDirect && c.tc.ActorID != uuid.Nil:
		return ports.AnnounceMember, c.tc.ActorID, true
	case !c.system && c.tc.Source == tenancydomain.AccessSourceHubServe && c.tc.ActorID != uuid.Nil:
		return ports.AnnounceDelegatedServe, c.tc.ActorID, true
	}
	return "", uuid.Nil, false
}

// announce tells the customer about the session, inside a savepoint: the notice is a courtesy, so whatever goes wrong in it leaves the session as it was.
func (s *Service) announce(ctx context.Context, c caller, sess *domain.Session, closed bool) {
	if s.announcer == nil || sess == nil || sess.ConversationID == nil {
		return
	}
	mode, actor, ok := c.announceMode()
	if !ok {
		return
	}
	// a WhatsApp group is never told anything automatically (ADR-0062 decision 4): only a person writes to it, through the composer
	if f, err := s.repo.ReadConversation(ctx, *sess.ConversationID); err == nil && f.Kind == KindGroup {
		return
	}
	a := ports.Announcement{TenantID: sess.TenantID, ConversationID: *sess.ConversationID, SessionID: sess.ID, Protocol: sess.Protocol, Actor: actor, Mode: mode}
	err := s.repo.InSavepoint(ctx, func(ctx context.Context) (err error) {
		// a courtesy never takes the request down: a panic becomes an error, which rolls the savepoint back like any other failure
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("announcer panicked: %v", r)
			}
		}()
		if closed {
			return s.announcer.Closed(ctx, a)
		}
		return s.announcer.Opened(ctx, a)
	})
	if err != nil {
		log.Printf("service-context: telling the customer about protocol %s (closed=%v) failed: %v", sess.Protocol, closed, err) // ids only: no name, no text
	}
}

func NewService(repo ports.Repository, authz ports.Authorizer, audit ports.Auditor) *Service {
	return &Service{repo: repo, authz: authz, audit: audit, events: ports.NopEvents{}, reopenWindow: domain.DefaultReopenWindow, metrics: noMetrics{}, gateways: ports.NotConfigured{}, gatewayTO: 15 * time.Second}
}

func (s *Service) WithEvents(e ports.Events) *Service {
	if e != nil {
		s.events = e
	}
	return s
}

func (s *Service) WithLinkCounter(l ports.LinkCounter) *Service { s.links = l; return s }

// WithCatalog gives the flow engine's facade the company's catalogs (a flow names a category by its code).
func (s *Service) WithCatalog(c ports.CatalogRepository) *Service { s.catalog = c; return s }

func (s *Service) WithReopenWindow(d time.Duration) *Service {
	if d > 0 {
		s.reopenWindow = d
	}
	return s
}

func (s *Service) WithMetrics(m Metrics) *Service {
	if m != nil {
		s.metrics = m
	}
	return s
}

// KindGroup is conversations.conversation_kind of a WhatsApp group's conversation (ADR-0062, migration 000212).
const KindGroup = "group"

// mayOpenOn says whether this caller may hold a service session on the conversation. A conversation with a customer (a contact): anyone the module
// already lets in. A WhatsApp group's conversation (no contact, ADR-0062 "Demandas no grupo"): only a person, acting as themself (a direct member) or,
// since G4, attending the company through a Hub grant (the database lets the delegate see the group only with group.read through the hub and inside the
// contract's queue scope); a flow, the system (the Hub's claim hook included) or an external application never opens or keeps one there.
// An internal (staff) conversation: nobody.
func (c caller) mayOpenOn(f *ports.ConversationFacts) bool {
	switch {
	case f.Kind == "internal":
		return false
	case f.Kind == KindGroup:
		return !c.system && (c.tc.Source == tenancydomain.AccessSourceDirect || c.tc.Source == tenancydomain.AccessSourceHubServe) && c.tc.ActorID != uuid.Nil
	default:
		return f.ContactID != nil
	}
}

// caller is who is acting: a person (authorized by permission) or the system (a flow, or the finalization that was already authorized by its own rules).
type caller struct {
	tc     *tenancydomain.TenantContext
	system bool
	// onBehalf names the person a system session acts for (a Hub agent finalizing through the Hub's write path); nil otherwise.
	onBehalf *uuid.UUID
	// kind overrides the actor kind of the events a system session writes (an inbound ERP update is "integration", a flow is "flow").
	kind string
}

func (c caller) actorID() *uuid.UUID {
	if c.onBehalf != nil {
		return c.onBehalf
	}
	if c.system || c.tc.ActorID == uuid.Nil {
		return nil
	}
	id := c.tc.ActorID
	return &id
}

func (c caller) actorKind() string {
	if c.kind != "" && c.actorID() == nil {
		return c.kind
	}
	if c.actorID() == nil {
		return domain.ActorSystem
	}
	return domain.ActorUser
}

func (s *Service) who(ctx context.Context) (caller, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return caller{}, errors.New("servicectx: tenant context required")
	}
	if tc.Source == tenancydomain.AccessSourceSystem {
		c := caller{tc: tc, system: true}
		if ctx.Value(flowActorKey{}) != nil { // the flow engine's facade (flow.go) marks the context; a system session of anything else keeps its own kind
			c.kind = domain.ActorFlow
		}
		return c, nil
	}
	if tc.ActorID == uuid.Nil {
		return caller{}, errors.New("servicectx: authenticated tenant context required")
	}
	return caller{tc: tc}, nil
}

// allow asks for the key of the operation. The system session is the flows and the finalization hook: they are authorized by their own rules.
func (s *Service) allow(ctx context.Context, c caller, perm string) error {
	if c.system {
		return nil
	}
	ok, err := s.authz.Has(ctx, c.tc.ActorID, perm)
	if err != nil {
		return err
	}
	if !ok {
		return domain.ErrForbidden
	}
	// Every write also needs to READ the module: its tables are read by service.read, and the row guards of a write look at the rows it touches. A role with a
	// write key and no service.read could only fail halfway through, so it is refused up front (risk R-6).
	if perm != PermRead && perm != PermManageCatalog {
		if ok, err = s.authz.Has(ctx, c.tc.ActorID, PermRead); err != nil {
			return err
		} else if !ok {
			return domain.ErrForbidden
		}
	}
	return nil
}

// OpenResult says whether the call created the session or returned one that already stood. Replay is true only when an Idempotency-Key was recognised (the same
// request again); returning the conversation's active session to a request that did not repeat anything is not a replay.
type OpenResult struct {
	Session *domain.Session
	Created bool
	Replay  bool
}

// replay recognises an Idempotency-Key: it serializes the requests that carry the key, and returns the receipt an earlier request with the SAME fingerprint left
// (nil when the key is new). The same key with another request is refused.
func (s *Service) replay(ctx context.Context, scope, key, hash string) (*ports.Receipt, error) {
	if key == "" {
		return nil, nil
	}
	if err := s.repo.LockScopedIdempotency(ctx, scope, key); err != nil {
		return nil, err
	}
	rec, err := s.repo.ReceiptFor(ctx, scope, key)
	if err != nil || rec == nil {
		return nil, err
	}
	if rec.RequestHash != hash {
		return nil, domain.ErrIdempotencyMismatch
	}
	return rec, nil
}

// remember leaves the receipt of a request that carried a key, whatever its answer was.
func (s *Service) remember(ctx context.Context, scope, key, hash string, id uuid.UUID) error {
	if key == "" {
		return nil
	}
	return s.repo.SaveReceipt(ctx, scope, key, hash, id)
}

// Open starts a session, or returns the one already standing for the request: the same Idempotency-Key with the same request, or the conversation's
// active session. The conversation row is locked first (the order everywhere: conversation, then session, then counter).
func (s *Service) Open(ctx context.Context, raw domain.OpenInput) (OpenResult, error) {
	c, err := s.who(ctx)
	if err != nil {
		return OpenResult{}, err
	}
	in, err := raw.Normalize()
	if err != nil {
		return OpenResult{}, err
	}
	if err := s.allow(ctx, c, PermCreate); err != nil {
		return OpenResult{}, err
	}
	return s.open(ctx, c, in)
}

// open is Open after the caller was identified, the input normalized and the key service.create proven.
func (s *Service) open(ctx context.Context, c caller, in domain.OpenInput) (OpenResult, error) {
	hash := in.Hash()
	rec, err := s.replay(ctx, ports.ScopeSessionOpen, in.IdempotencyKey, hash)
	if err != nil {
		return OpenResult{}, err
	}
	if rec != nil && rec.SessionID != nil {
		prev, err := s.repo.GetSession(ctx, *rec.SessionID)
		if err != nil {
			return OpenResult{}, err
		}
		return OpenResult{Session: prev, Replay: true}, nil
	}
	var facts *ports.ConversationFacts
	if in.ConversationID != nil {
		if facts, err = s.repo.LockConversation(ctx, *in.ConversationID); err != nil {
			return OpenResult{}, err
		}
		if !c.mayOpenOn(facts) {
			return OpenResult{}, domain.ErrNotACustomerChat
		}
		if facts.Status == "closed" {
			return OpenResult{}, domain.ErrConversationClosed
		}
		active, err := s.repo.ActiveByConversation(ctx, *in.ConversationID)
		if err != nil {
			return OpenResult{}, err
		}
		if active != nil {
			// the key still leaves its receipt: a retry after this session closed must get THIS answer, not open another
			if err := s.remember(ctx, ports.ScopeSessionOpen, in.IdempotencyKey, hash, active.ID); err != nil {
				return OpenResult{}, err
			}
			return OpenResult{Session: active}, nil
		}
	}
	var sess *domain.Session
	err = s.repo.InSavepoint(ctx, func(ctx context.Context) (e error) {
		sess, e = s.create(ctx, c, in, facts, hash)
		return e
	})
	if errors.Is(err, domain.ErrAlreadyActive) && in.ConversationID != nil {
		// two people opened an attendance on the conversation at the same instant (a Hub delegate cannot lock the conversation): the one that committed first
		// stands, the number this call took went back with the savepoint, and this call answers with the winner
		active, aerr := s.repo.ActiveByConversation(ctx, *in.ConversationID)
		if aerr != nil {
			return OpenResult{}, aerr
		}
		if active != nil {
			if err := s.remember(ctx, ports.ScopeSessionOpen, in.IdempotencyKey, hash, active.ID); err != nil {
				return OpenResult{}, err
			}
			return OpenResult{Session: active}, nil
		}
		return OpenResult{}, domain.ErrConflict // an earlier session of the conversation ends after this one would start: try again
	}
	if err != nil {
		return OpenResult{}, err
	}
	if err := s.remember(ctx, ports.ScopeSessionOpen, in.IdempotencyKey, hash, sess.ID); err != nil {
		return OpenResult{}, err
	}
	s.announce(ctx, c, sess, false)
	return OpenResult{Session: sess, Created: true}, nil
}

// create validates the references, takes the protocol and inserts. The conversation (when any) is already locked by the caller.
func (s *Service) create(ctx context.Context, c caller, in domain.OpenInput, facts *ports.ConversationFacts, hash string) (*domain.Session, error) {
	if facts != nil && in.OriginChannel == "other" && facts.Channel != "" {
		if ch := channelToken(facts.Channel); ch != "" {
			in.OriginChannel = ch
		}
	}
	contact := in.ContactID
	if facts != nil {
		contact = facts.ContactID
	}
	// a group's attendance belongs to the customer account an administrator linked the group to (wa_groups.account_id), unless the person named
	// one: valid by the group's own foreign key, never taken from the request
	customer := in.CustomerID
	if facts != nil && facts.Kind == KindGroup && facts.GroupAccountID != nil {
		// the link an administrator set is the authority (Codex MEDIUM): a request may repeat it, never replace it. A group with no link
		// takes a named customer like a private conversation does.
		if customer != nil && *customer != *facts.GroupAccountID {
			return nil, domain.Invalid("customer_id is not the company linked to this group")
		}
		customer = facts.GroupAccountID
	}
	// a private conversation whose contact belongs to exactly ONE company is identified with it; with several the attendant chooses (the panel asks),
	// with none the session stays without a company until someone picks one. Group conversations never get here (their company is the group's link).
	if customer == nil && contact != nil && s.timeline != nil && !(facts != nil && facts.Kind == KindGroup) {
		if linked, err := s.timeline.LinkedCustomers(ctx, *contact); err == nil && len(linked) == 1 {
			id := linked[0].ID
			customer = &id
		}
	}
	var err error
	if facts == nil { // a contact that comes from the conversation row is valid by its foreign key; only one the caller names has to be proven to exist
		if err = s.mustExist(ctx, contact, s.repo.ContactExists, "contact_id"); err != nil {
			return nil, err
		}
	}
	if err := s.mustExist(ctx, in.CustomerID, s.repo.CustomerExists, "customer_id"); err != nil {
		return nil, err
	}
	outside := false
	if in.CustomerID != nil { // the same rule as Patch: explicit, visible to the caller, and for a group's session never another company than the group's
		if outside, err = s.customerAllowed(ctx, c, contact, facts, *in.CustomerID); err != nil {
			return nil, err
		}
	}
	if err := s.mustExist(ctx, in.QueueID, s.repo.QueueExists, "queue_id"); err != nil {
		return nil, err
	}
	if err := s.mustExist(ctx, in.CategoryID, s.repo.ActiveCategoryExists, "category_id"); err != nil {
		return nil, err
	}
	prefix, seq, err := s.repo.NextProtocol(ctx, "session")
	if err != nil {
		return nil, err
	}
	now, err := s.repo.Now(ctx)
	if err != nil {
		return nil, err
	}
	sess := &domain.Session{
		ID: uuid.New(), TenantID: c.tc.TenantID, Protocol: domain.FormatProtocol(prefix, seq), ProtocolSequence: seq,
		ConversationID: in.ConversationID, ContactID: contact, CustomerID: customer, QueueID: in.QueueID, CategoryID: in.CategoryID,
		Status: domain.SessionOpen, OriginChannel: in.OriginChannel, OpenedSource: in.Source, OpenedBy: c.actorID(), OpenedAt: now,
		Version: 1, CreatedAt: now, UpdatedAt: now,
	}
	if in.ExternalProtocol != "" {
		ep := in.ExternalProtocol
		sess.ExternalProtocol = &ep
	}
	if err := s.repo.InsertSession(ctx, sess); err != nil {
		return nil, err
	}
	if err := s.repo.OpenEpisode(ctx, sess.ID, sess.OpenedAt); err != nil {
		return nil, err
	}
	opened := map[string]any{"source": in.Source, "channel": sess.OriginChannel, "has_conversation": sess.ConversationID != nil}
	audit := map[string]any{"source": in.Source, "protocol": sess.Protocol}
	if outside { // a company the caller named that the contact is not linked to (ids only, no PII)
		opened["outside_contact_links"], audit["outside_contact_links"] = true, true
		audit["customer_id_to"] = in.CustomerID.String()
	}
	if err := s.emit(ctx, c, domain.EvSessionOpened, sess, now, opened, ""); err != nil {
		return nil, err
	}
	s.record(ctx, c, ActionSessionOpened, ResourceSession, sess.ID, audit)
	s.metrics.Inc("service_sessions_opened_total", in.Source)
	return sess, nil
}

func (s *Service) mustExist(ctx context.Context, id *uuid.UUID, check func(context.Context, uuid.UUID) (bool, error), field string) error {
	if id == nil {
		return nil
	}
	ok, err := check(ctx, *id)
	if err != nil {
		return err
	}
	if !ok {
		return domain.Invalid("%s does not exist", field)
	}
	return nil
}

// channelToken turns a provider name into the closed token shape of origin_channel; anything odd becomes "".
func channelToken(p string) string {
	out := make([]rune, 0, len(p))
	for _, r := range p {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			out = append(out, r)
		case r >= 'A' && r <= 'Z':
			out = append(out, r+32)
		case r == '-' || r == ' ' || r == '.':
			out = append(out, '_')
		}
	}
	if len(out) == 0 || len(out) > 40 {
		return ""
	}
	return string(out)
}

// record writes the audit row. A system session acting on behalf of a person (a Hub agent finalizing through the Hub's write path) has no actor of its own, so the
// person is named in the metadata: the trail never loses who did it.
func (s *Service) record(ctx context.Context, c caller, action, resource string, id uuid.UUID, meta map[string]any) {
	if meta == nil {
		meta = map[string]any{}
	}
	if c.onBehalf != nil {
		meta["acting_user_id"] = c.onBehalf.String()
	}
	s.audit.Record(ctx, action, resource, id, meta)
}

// emit records the event on the timeline in the same transaction as the change.
func (s *Service) emit(ctx context.Context, c caller, typ string, sess *domain.Session, at time.Time, payload map[string]any, note string) error {
	if payload == nil {
		payload = map[string]any{}
	}
	payload["protocol"] = sess.Protocol
	ev := domain.ContextEvent{
		ID: uuid.New(), TenantID: sess.TenantID, EventType: typ, EntityType: "service_session", EntityID: sess.ID,
		SessionID: &sess.ID, ConversationID: sess.ConversationID, ContactID: sess.ContactID, CustomerID: sess.CustomerID,
		ActorType: c.actorKind(), ActorID: c.actorID(), SourceSystem: "omnira", OccurredAt: at, RecordedAt: at,
		SchemaVersion: domain.SchemaVersion, Payload: payload, Note: note,
	}
	if tid, err := uuid.Parse(c.tc.CorrelationID); err == nil {
		ev.CorrelationID = &tid
	}
	return s.events.Record(ctx, ev)
}

// lockedSession reads the session with the lock, taking the conversation lock FIRST so the order is the same as in Open and Finalize (no deadlock).
func (s *Service) lockedSession(ctx context.Context, id uuid.UUID) (*domain.Session, *ports.ConversationFacts, error) {
	peek, err := s.repo.GetSession(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	var facts *ports.ConversationFacts
	if peek.ConversationID != nil {
		if facts, err = s.repo.LockConversation(ctx, *peek.ConversationID); err != nil {
			return nil, nil, err
		}
	}
	sess, err := s.repo.LockSession(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return sess, facts, nil
}

func checkVersion(sess *domain.Session, expected int) error {
	if expected <= 0 {
		return domain.ErrPreconditionNeeded
	}
	if sess.Version != expected {
		return domain.ErrConflict
	}
	return nil
}

// Get returns a session and, when it belongs to a conversation, who holds that conversation now (the responsible person is the conversation's, not copied).
func (s *Service) Get(ctx context.Context, id uuid.UUID) (*domain.Session, *uuid.UUID, error) {
	c, err := s.who(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := s.allow(ctx, c, PermRead); err != nil {
		return nil, nil, err
	}
	sess, err := s.repo.GetSession(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return s.withAssignee(ctx, sess)
}

func (s *Service) withAssignee(ctx context.Context, sess *domain.Session) (*domain.Session, *uuid.UUID, error) {
	if sess.ConversationID == nil {
		return sess, nil, nil
	}
	f, err := s.repo.ReadConversation(ctx, *sess.ConversationID)
	if errors.Is(err, domain.ErrNotFound) {
		return sess, nil, nil // the conversation is not visible to this caller: the session still is
	}
	if err != nil {
		return nil, nil, err
	}
	return sess, f.AssignedTo, nil
}

// ForConversation returns the active session of a conversation, or the latest one when none is active (nil when it never had one).
func (s *Service) ForConversation(ctx context.Context, conversationID uuid.UUID) (*domain.Session, *uuid.UUID, error) {
	c, err := s.who(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := s.allow(ctx, c, PermRead); err != nil {
		return nil, nil, err
	}
	if _, err := s.repo.ReadConversation(ctx, conversationID); err != nil {
		return nil, nil, err
	}
	sess, err := s.repo.ActiveByConversation(ctx, conversationID)
	if err != nil {
		return nil, nil, err
	}
	if sess == nil {
		if sess, err = s.repo.LatestByConversation(ctx, conversationID); err != nil {
			return nil, nil, err
		}
	}
	if sess == nil {
		return nil, nil, nil
	}
	return s.withAssignee(ctx, sess)
}

func (s *Service) List(ctx context.Context, f ports.SessionFilter) ([]domain.Session, string, error) {
	c, err := s.who(ctx)
	if err != nil {
		return nil, "", err
	}
	if err := s.allow(ctx, c, PermRead); err != nil {
		return nil, "", err
	}
	if f.Status != "" && !f.Status.Valid() {
		return nil, "", domain.Invalid("status")
	}
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 50
	}
	return s.repo.ListSessions(ctx, f)
}

// Messages lists the messages that belong to the session (those of its conversation inside its interval), by reference.
func (s *Service) Messages(ctx context.Context, id uuid.UUID, cursor string, limit int) ([]ports.MessageRef, string, error) {
	c, err := s.who(ctx)
	if err != nil {
		return nil, "", err
	}
	if err := s.allow(ctx, c, PermRead); err != nil {
		return nil, "", err
	}
	sess, err := s.repo.GetSession(ctx, id)
	if err != nil {
		return nil, "", err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	return s.repo.SessionMessages(ctx, sess, cursor, limit)
}

// Patch classifies a session: who the customer is, which department, which category. Only an active session can be edited.
//
// Which company may be chosen (owner decisions, P0 "empresa do atendimento"; the second one on 2026-12):
//   - a WhatsApp group's session: the company linked to the group (wa_groups.account_id) and no other; a group with no company accepts any company the
//     caller can see. The choice lives on the SESSION only, the group's own link is never touched;
//   - any other session: any company the caller is authorized for (visible under their effective tenant context: RLS, and for a Hub agent only the
//     instance of the grant). The contact's linked companies are the ones the panel offers first, but a company outside them is accepted when the agent
//     names it explicitly; the event and the audit then carry outside_contact_links=true. The contact's links never change;
//   - the participant who wrote, or the phone, never decide the company: only the contact row and the group row do;
//   - changing the company of a group's session needs the effective authority over the group itself (group.read, and the group row readable by the
//     caller): when the caller cannot read the row the company is unknown, and the change is refused (never read as "no restriction").
//
// Changing the company rewrites nothing else: cases, tasks and tickets keep the company they were opened with, and the contact's and the group's own
// links stay as they are. The event and the audit row carry the company before and after (ids only).
func (s *Service) Patch(ctx context.Context, id uuid.UUID, in domain.PatchInput, expectedVersion int) (*domain.Session, error) {
	c, err := s.who(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.allow(ctx, c, PermUpdate); err != nil {
		return nil, err
	}
	if in.Empty() {
		return nil, domain.Invalid("nothing to change")
	}
	if in.ClearCustomer && in.CustomerID != nil {
		return nil, domain.Invalid("customer_id and clear_customer cannot go together")
	}
	sess, facts, err := s.lockedSession(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := checkVersion(sess, expectedVersion); err != nil {
		return nil, err
	}
	if !sess.Status.Active() {
		return nil, domain.ErrInvalidTransition
	}
	if err := s.mustExist(ctx, in.CustomerID, s.repo.CustomerExists, "customer_id"); err != nil {
		return nil, err
	}
	outside := false
	if in.CustomerID != nil {
		if outside, err = s.customerAllowed(ctx, c, sess.ContactID, facts, *in.CustomerID); err != nil {
			return nil, err
		}
	}
	if in.ClearCustomer {
		if err := s.groupAuthority(ctx, c, facts); err != nil {
			return nil, err
		}
		if facts != nil && facts.Kind == KindGroup && facts.GroupAccountID != nil {
			return nil, domain.Invalid("the company of this group's attendance is the one linked to the group")
		}
	}
	if err := s.mustExist(ctx, in.QueueID, s.repo.QueueExists, "queue_id"); err != nil {
		return nil, err
	}
	if err := s.mustExist(ctx, in.CategoryID, s.repo.ActiveCategoryExists, "category_id"); err != nil {
		return nil, err
	}
	changed := map[string]any{}
	auditMeta := map[string]any{}
	switch {
	case in.CustomerID != nil && !sameID(sess.CustomerID, in.CustomerID):
		changed["customer_id_from"], auditMeta["customer_id_from"] = idString(sess.CustomerID), idString(sess.CustomerID)
		sess.CustomerID = in.CustomerID
		changed["customer_id"], auditMeta["customer_id_to"] = in.CustomerID.String(), in.CustomerID.String()
		if outside {
			changed["outside_contact_links"], auditMeta["outside_contact_links"] = true, true
		}
	case in.ClearCustomer && sess.CustomerID != nil:
		changed["customer_id_from"], auditMeta["customer_id_from"] = idString(sess.CustomerID), idString(sess.CustomerID)
		sess.CustomerID = nil
		changed["customer_id"], auditMeta["customer_id_to"] = nil, nil
	}
	if in.QueueID != nil && !sameID(sess.QueueID, in.QueueID) {
		sess.QueueID = in.QueueID
		changed["queue_id"] = in.QueueID.String()
	}
	if in.CategoryID != nil && !sameID(sess.CategoryID, in.CategoryID) {
		sess.CategoryID = in.CategoryID
		changed["category_id"] = in.CategoryID.String()
	}
	if len(changed) == 0 {
		return sess, nil // everything asked is already so: no new version, no history
	}
	if err := s.repo.UpdateSession(ctx, sess, expectedVersion); err != nil {
		return nil, err
	}
	at, err := s.repo.Now(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.emit(ctx, c, domain.EvSessionClassified, sess, at, changed, ""); err != nil {
		return nil, err
	}
	auditMeta["fields"] = len(changed)
	s.record(ctx, c, ActionSessionClassified, ResourceSession, sess.ID, auditMeta)
	return sess, nil
}

func sameID(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func idString(id *uuid.UUID) any {
	if id == nil {
		return nil
	}
	return id.String()
}

// groupAuthority is the authority over the RESOURCE for anything that decides which company a group's attendance is about: the caller must be able to
// read the group (group.read, effective: the member's role, or the Hub grant AND the contract's ceiling) and the wa_groups row itself under their
// context. Whoever cannot read it does not know the group's company, so nothing is decided for them: refused, never "no restriction". Not a group: nothing
// to prove here (the session itself was read under RLS).
func (s *Service) groupAuthority(ctx context.Context, c caller, facts *ports.ConversationFacts) error {
	if facts == nil || facts.Kind != KindGroup {
		return nil
	}
	if facts.GroupID == nil || !facts.GroupReadable {
		return domain.ErrForbidden
	}
	if c.system {
		return nil
	}
	ok, err := s.authz.Has(ctx, c.tc.ActorID, PermGroupRead)
	if err != nil {
		return err
	}
	if !ok {
		return domain.ErrForbidden
	}
	return nil
}

// customerAllowed applies the rule documented on Patch. The existence of the company under RLS (the caller's effective visibility) was already proven by
// the caller of this function. It says whether the company is outside the contact's own links (allowed, explicit, audited with that flag).
func (s *Service) customerAllowed(ctx context.Context, c caller, contact *uuid.UUID, facts *ports.ConversationFacts, customer uuid.UUID) (outside bool, err error) {
	if facts != nil && facts.Kind == KindGroup {
		if err := s.groupAuthority(ctx, c, facts); err != nil {
			return false, err
		}
		if facts.GroupAccountID != nil && *facts.GroupAccountID != customer {
			return false, domain.Invalid("customer_id is not the company linked to this group")
		}
		return false, nil
	}
	if contact == nil || s.timeline == nil {
		return false, nil
	}
	linked, err := s.timeline.LinkedCustomers(ctx, *contact)
	if err != nil {
		return false, err
	}
	if len(linked) == 0 {
		return false, nil
	}
	for _, l := range linked {
		if l.ID == customer {
			return false, nil
		}
	}
	return true, nil
}

// SetStatus moves an active session between open, in progress and waiting. Closing and reopening have their own operations (they ask for other keys).
func (s *Service) SetStatus(ctx context.Context, id uuid.UUID, to domain.SessionStatus, expectedVersion int) (*domain.Session, error) {
	c, err := s.who(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.allow(ctx, c, PermUpdate); err != nil {
		return nil, err
	}
	if to != domain.SessionInProgress && to != domain.SessionWaiting {
		return nil, domain.Invalid("status must be in_progress or waiting; use close, abandon or reopen")
	}
	sess, _, err := s.lockedSession(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := checkVersion(sess, expectedVersion); err != nil {
		return nil, err
	}
	if !sess.Status.Active() || !domain.CanTransition(sess.Status, to) {
		return nil, domain.ErrInvalidTransition
	}
	from := sess.Status
	sess.Status = to
	if err := s.repo.UpdateSession(ctx, sess, expectedVersion); err != nil {
		return nil, err
	}
	at, err := s.repo.Now(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.emit(ctx, c, domain.EvSessionStatus, sess, at, map[string]any{"from": string(from), "to": string(to)}, ""); err != nil {
		return nil, err
	}
	s.record(ctx, c, ActionSessionStatus, ResourceSession, sess.ID, map[string]any{"from": string(from), "to": string(to)})
	return sess, nil
}

// Close ends an active session with a result. The result is the PRIMARY classification; tasks, cases and service orders are links, not results.
func (s *Service) Close(ctx context.Context, id uuid.UUID, raw domain.CloseInput, expectedVersion int) (*domain.Session, error) {
	c, err := s.who(ctx)
	if err != nil {
		return nil, err
	}
	in, err := raw.Normalize()
	if err != nil {
		return nil, err
	}
	if err := s.allow(ctx, c, PermClose); err != nil {
		return nil, err
	}
	sess, _, err := s.lockedSession(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := checkVersion(sess, expectedVersion); err != nil {
		return nil, err
	}
	closed, err := s.finish(ctx, c, sess, in, domain.SourceOperator, expectedVersion)
	if err != nil {
		return nil, err
	}
	s.announce(ctx, c, closed, true)
	return closed, nil
}

// finish writes the closing of an already locked, version-checked session.
func (s *Service) finish(ctx context.Context, c caller, sess *domain.Session, in domain.CloseInput, source string, expectedVersion int) (*domain.Session, error) {
	if !sess.Status.Active() {
		return nil, domain.ErrInvalidTransition
	}
	canonical, err := s.repo.ResolveResult(ctx, in.ResolutionCode)
	if err != nil {
		return nil, err
	}
	to := domain.SessionClosed
	if in.Abandon {
		to = domain.SessionAbandoned
		if canonical != domain.ResAbandoned {
			return nil, domain.Invalid("an abandoned session has the result 'abandoned'")
		}
	} else if canonical == domain.ResAbandoned {
		return nil, domain.Invalid("use abandon to end a session as abandoned")
	}
	at, err := s.repo.Now(ctx)
	if err != nil {
		return nil, err
	}
	if sess.FirstResponseAt == nil {
		if sess.FirstResponseAt, err = s.repo.FirstHumanReplyAt(ctx, sess); err != nil {
			return nil, err
		}
	}
	from := sess.Status
	code := in.ResolutionCode
	sess.Status, sess.ResolutionCode, sess.ResolutionCanonical, sess.ResolutionNote = to, &code, &canonical, in.Note
	sess.ClosedAt, sess.ClosedBy = &at, c.actorID()
	src := source
	sess.ClosedSource = &src
	if err := s.repo.UpdateSession(ctx, sess, expectedVersion); err != nil {
		return nil, err
	}
	if err := s.repo.EndEpisode(ctx, sess.ID, at); err != nil {
		return nil, err
	}
	payload := map[string]any{"from": string(from), "to": string(to), "result": canonical, "source": source, "has_first_response": sess.FirstResponseAt != nil}
	if code != canonical {
		payload["result_code"] = code
	}
	if err := s.emit(ctx, c, domain.EvSessionClosed, sess, at, payload, ""); err != nil {
		return nil, err
	}
	s.record(ctx, c, ActionSessionClosed, ResourceSession, sess.ID, map[string]any{"result": canonical, "to": string(to), "source": source})
	s.metrics.Inc("service_sessions_closed_total", canonical)
	return sess, nil
}

// Reopen puts a closed or abandoned session back in progress. It is a narrow exception to "closed is final" and only holds when ALL of these do:
// the conversation is still open (ADR-0020: a closed conversation is final), it is the conversation's latest session, no other one is active, and the
// window since closing has not passed. The protocol is kept; the earlier result stays in the history event.
func (s *Service) Reopen(ctx context.Context, id uuid.UUID, raw domain.ReopenInput, expectedVersion int) (*domain.Session, error) {
	c, err := s.who(ctx)
	if err != nil {
		return nil, err
	}
	in, err := raw.Normalize()
	if err != nil {
		return nil, err
	}
	if err := s.allow(ctx, c, PermClose); err != nil {
		return nil, err
	}
	sess, facts, err := s.lockedSession(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := checkVersion(sess, expectedVersion); err != nil {
		return nil, err
	}
	if !sess.Status.Ended() {
		return nil, domain.ErrInvalidTransition
	}
	if facts != nil {
		if facts.Status != "open" {
			return nil, domain.ErrReopenNotAllowed
		}
		active, err := s.repo.ActiveByConversation(ctx, *sess.ConversationID)
		if err != nil {
			return nil, err
		}
		if active != nil {
			return nil, domain.ErrReopenNotAllowed
		}
		later, err := s.repo.HasLaterSession(ctx, sess)
		if err != nil {
			return nil, err
		}
		if later {
			return nil, domain.ErrReopenNotAllowed
		}
	}
	at, err := s.repo.Now(ctx)
	if err != nil {
		return nil, err
	}
	if sess.ClosedAt != nil && at.Sub(*sess.ClosedAt) > s.reopenWindow {
		return nil, domain.ErrReopenNotAllowed
	}
	prev := ""
	if sess.ResolutionCanonical != nil {
		prev = *sess.ResolutionCanonical
	}
	sess.Status = domain.SessionInProgress
	sess.ResolutionCode, sess.ResolutionCanonical, sess.ResolutionNote = nil, nil, ""
	sess.ClosedAt, sess.ClosedBy, sess.ClosedSource = nil, nil, nil
	sess.ReopenCount++
	reason := in.Reason
	sess.LastReopenReason = &reason
	if err := s.repo.UpdateSession(ctx, sess, expectedVersion); err != nil {
		return nil, err
	}
	if err := s.repo.OpenEpisode(ctx, sess.ID, at); err != nil {
		return nil, err
	}
	if err := s.emit(ctx, c, domain.EvSessionReopened, sess, at, map[string]any{"previous_result": prev, "reopen_count": sess.ReopenCount}, in.Reason); err != nil {
		return nil, err
	}
	s.record(ctx, c, ActionSessionReopened, ResourceSession, sess.ID, map[string]any{"reopen_count": sess.ReopenCount})
	s.metrics.Inc("service_sessions_reopened_total")
	return sess, nil
}

// groupSessionRefused applies the group lifecycle policy (group-operations F1) to the two places that open a protocol BY ITSELF (on claim, on finalize): with the
// company's switch ON a group never gets one that way. It reads in the session the caller already holds and costs nothing for a private conversation. A refusal is not an
// error for the caller (the optional module simply does nothing); a failure to read is.
func (s *Service) groupSessionRefused(ctx context.Context, c caller, conversationID uuid.UUID) (bool, error) {
	q := platformdb.QuerierFromContext(ctx, nil)
	if q == nil {
		return false, nil
	}
	err := conversationcontrol.Enforce(ctx, q, c.tc.TenantID, conversationID, conversationcontrol.OpOpenSession)
	if errors.Is(err, conversationcontrol.ErrGroupSessionOperation) {
		return true, nil
	}
	return false, err
}

// OpenOnClaim is the hook of "assuming" a conversation (OMNIRA_SERVICE_AUTO_OPEN_ON_CLAIM_ENABLED): the person who took the conversation gets its protocol without
// a click. It returns the session (nil when the person may not open one, which is not an error: taking a conversation never depends on this module), and says
// whether it created it. A session that already stands is returned as it is. In a member's context the person needs service.create; in a system session (the Hub
// write path, which already proved the delegated key) the person is named as the one acting.
func (s *Service) OpenOnClaim(ctx context.Context, conversationID, actor uuid.UUID) (*domain.Session, bool, error) {
	c, err := s.who(ctx)
	if err != nil {
		return nil, false, err
	}
	if c.system && actor != uuid.Nil {
		c.onBehalf = &actor
	}
	if refused, err := s.groupSessionRefused(ctx, c, conversationID); err != nil {
		return nil, false, err
	} else if refused {
		return nil, false, nil // a group has no protocol of its own on claim (the claim is refused earlier; this covers a hook called directly)
	}
	in, err := domain.OpenInput{ConversationID: &conversationID, Source: domain.SourceOperator}.Normalize()
	if err != nil {
		return nil, false, err
	}
	if err := s.allow(ctx, c, PermCreate); err != nil {
		if errors.Is(err, domain.ErrForbidden) {
			log.Printf("service-context: no protocol on claim of conversation %s: the person lacks service.create here", conversationID)
			return nil, false, nil
		}
		return nil, false, err
	}
	res, err := s.open(ctx, c, in)
	if errors.Is(err, domain.ErrConversationClosed) || errors.Is(err, domain.ErrNotACustomerChat) {
		log.Printf("service-context: no protocol on claim of conversation %s: %v", conversationID, err)
		return nil, false, nil // nothing to attend: not a customer chat, or already ended
	}
	if err != nil {
		return nil, false, err
	}
	return res.Session, res.Created, nil
}

// EnsureForFinalize gives an attendance that is being finalized its protocol BEFORE the customer is told about it: an attendance nobody assumed has none yet, and the
// protocol is not optional (every attendance is traceable). It opens nothing when the conversation already has a protocol (active, or one the operator closed by hand), is
// not a customer chat or has no contact, and it never announces (the caller does, once). CloseForFinalize then closes the protocol this opened. Needs no permission: finalizing was
// authorized by its own rules. Returns whether it created one.
func (s *Service) EnsureForFinalize(ctx context.Context, conversationID uuid.UUID, actor uuid.UUID, source string) (bool, error) {
	c, err := s.who(ctx)
	if err != nil {
		return false, err
	}
	if actor != uuid.Nil {
		c.onBehalf = &actor
	}
	facts, err := s.repo.LockConversation(ctx, conversationID)
	if err != nil {
		return false, err
	}
	if refused, err := s.groupSessionRefused(ctx, c, conversationID); err != nil {
		return false, err
	} else if refused {
		return false, nil // a group does not get a protocol just because its attendance is being finalized
	}
	if facts.ContactID == nil || facts.Kind == "internal" {
		return false, nil
	}
	if prev, err := s.repo.LatestByConversation(ctx, conversationID); err != nil {
		return false, err
	} else if prev != nil {
		return false, nil
	}
	in := domain.OpenInput{ConversationID: &conversationID, Source: source, OriginChannel: "other"}
	if in, err = in.Normalize(); err != nil {
		return false, err
	}
	if _, err = s.create(ctx, c, in, facts, ""); err != nil {
		return false, err
	}
	return true, nil
}

// CloseForFinalize is called by the attendance finalization (ADR-0020), in ITS transaction and after it locked the conversation: the session of the
// conversation is closed with the result the person chose or, without a choice, the one that matches the finalization, or created and closed in one go when the attendance never had one (an
// informational attendance gets its protocol when it ends); a conversation whose session the operator already closed gets nothing more. It does not ask for permissions: finalizing was authorized by its own rules. Idempotent.
func (s *Service) CloseForFinalize(ctx context.Context, conversationID uuid.UUID, reason string, source string, actor uuid.UUID, chosen string) error {
	c, err := s.who(ctx)
	if err != nil {
		return err
	}
	if actor != uuid.Nil {
		c.onBehalf = &actor
	}
	facts, err := s.repo.LockConversation(ctx, conversationID)
	if err != nil {
		return err
	}
	// a group's attendance is finalized only by a person (attendance.Finalize, or a Hub agent holding it since G4; system and external paths refuse it), so the group gets the same
	// protocol rule as a private conversation; the notice is never sent to a group (announce, and attendance.Finalize skips it)
	if facts.Kind == "internal" || (facts.ContactID == nil && facts.Kind != KindGroup) {
		return nil
	}
	sess, err := s.repo.ActiveByConversation(ctx, conversationID)
	if err != nil {
		return err
	}
	if sess == nil {
		// The attendance already had its protocol and the operator closed it by hand before finalizing: that protocol is the record of this
		// attendance, so finalizing opens no second (empty, instantly closed) one that would only burn a number.
		if prev, err := s.repo.LatestByConversation(ctx, conversationID); err != nil {
			return err
		} else if prev != nil {
			return nil
		}
		in := domain.OpenInput{ConversationID: &conversationID, Source: source, OriginChannel: "other"}
		if in, err = in.Normalize(); err != nil {
			return err
		}
		if sess, err = s.create(ctx, c, in, facts, ""); err != nil {
			return err
		}
	} else if sess, err = s.repo.LockSession(ctx, sess.ID); err != nil {
		return err
	}
	to, code := domain.ResolutionFromFinalize(reason)
	if s.links != nil {
		o, cs, ts, err := s.links.CountLinks(ctx, sess.ID)
		if err != nil {
			return err
		}
		code = domain.RefineResolution(code, o, cs, ts)
	}
	// The result the person chose for the protocol wins over the automatic one, unless the attendance is ending as abandoned (that result is fixed) or the code is not
	// one this company can use: an unusable choice never keeps the attendance from ending, the automatic result stands.
	if chosen != "" && to != domain.SessionAbandoned {
		if canonical, rerr := s.repo.ResolveResult(ctx, chosen); rerr == nil && canonical != domain.ResAbandoned {
			code = chosen
		}
	}
	_, err = s.finish(ctx, c, sess, domain.CloseInput{ResolutionCode: code, Abandon: to == domain.SessionAbandoned}, source, sess.Version)
	return err
}
