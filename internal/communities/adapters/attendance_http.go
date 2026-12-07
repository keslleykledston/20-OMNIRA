package adapters

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	contactsadapters "github.com/omnira/omnira/internal/contacts/adapters"
	contactsapp "github.com/omnira/omnira/internal/contacts/application"
	conversationdomain "github.com/omnira/omnira/internal/conversations/domain"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	ticketdomain "github.com/omnira/omnira/internal/tickets/domain"
)

// OpenAttendanceFromGroup is ADR-0061 Decision 2 (the owner's explicit choice, 2026-12-07): a group NEVER
// gets a queue, assignment or SLA on its own (ADR-0015) — the only way one starts is this handler, fired by
// an agent's own explicit click, naming a real person (never synthesized from the group's JID). It reuses
// the EXISTING conversation/ticket/routing machinery verbatim (inboxadapters.PostgresInboundStore,
// contacts' phone upsert) — no new attendance/SLA table, no bespoke routing logic.
type openAttendanceRequest struct {
	// Exactly one of ContactID (an existing contact) or PhoneE164 (resolved/created by phone, same upsert
	// the WhatsApp webhook itself uses) identifies who is being attended.
	ContactID   *string `json:"contact_id"`
	PhoneE164   *string `json:"phone_e164"`
	DisplayName string  `json:"display_name"`
	// Subject is required and makes the ticket "real" (never the empty-subject placeholder the inbound
	// webhook creates for plumbing) — ticketdomain.Ticket.IsPlaceholder().
	Subject string `json:"subject"`
}

type openAttendanceResponse struct {
	ConversationID      uuid.UUID `json:"conversation_id"`
	ConversationCreated bool      `json:"conversation_created"`
	TicketID            uuid.UUID `json:"ticket_id"`
	TicketCreated       bool      `json:"ticket_created"`
}

func (h *Handler) OpenAttendanceFromGroup(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, "conversation.claim")
	if !ok {
		return
	}
	groupID, ok := pathUUID(w, r, "group_id")
	if !ok {
		return
	}
	var req openAttendanceRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	req.Subject = strings.TrimSpace(req.Subject)
	if req.Subject == "" || len(req.Subject) > 200 || strings.ContainsAny(req.Subject, "\n\r") {
		http.Error(w, "subject is required (1-200 characters, one line)", http.StatusBadRequest)
		return
	}
	if (req.ContactID == nil) == (req.PhoneE164 == nil) {
		http.Error(w, "exactly one of contact_id or phone_e164 is required", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)

	var connectionID uuid.UUID
	var groupAccountID *uuid.UUID
	if err := q.QueryRow(ctx, `SELECT channel_connection_id, account_id FROM wa_groups WHERE tenant_id=$1 AND id=$2`,
		tc.TenantID, groupID).Scan(&connectionID, &groupAccountID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "group not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to read group", http.StatusInternalServerError)
		return
	}

	// Who is being attended: an existing Contact, or found-or-created by phone (identical upsert the
	// WhatsApp webhook itself uses) — NEVER synthesized from the group's own JID (ADR-0015's whole point:
	// a group has no single owner, often no real phone behind author_jid at all).
	var contactID uuid.UUID
	if req.ContactID != nil {
		id, err := uuid.Parse(*req.ContactID)
		if err != nil {
			http.Error(w, "invalid contact_id", http.StatusBadRequest)
			return
		}
		var exists bool
		if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM contacts WHERE tenant_id=$1 AND id=$2)`, tc.TenantID, id).Scan(&exists); err != nil {
			http.Error(w, "failed to read contact", http.StatusInternalServerError)
			return
		}
		if !exists {
			http.Error(w, "contact not found", http.StatusNotFound)
			return
		}
		contactID = id
	} else {
		contactSvc := contactsapp.NewService(contactsadapters.NewPostgresContactRepository(h.pool))
		contact, err := contactSvc.UpsertByPhone(ctx, *req.PhoneE164, req.DisplayName)
		if err != nil {
			http.Error(w, "invalid phone_e164: "+err.Error(), http.StatusBadRequest)
			return
		}
		contactID = contact.ID
	}

	store := inboxadapters.NewPostgresInboundStore(h.pool).WithEngineRouting(h.routingEngineEnabled)

	conv, err := store.FindOpen(ctx, contactID, connectionID)
	if err != nil {
		http.Error(w, "failed to look up conversation", http.StatusInternalServerError)
		return
	}
	convCreated := false
	if conv == nil {
		conv, err = conversationdomain.NewConversation(tc.TenantID, contactID, &connectionID)
		if err != nil {
			http.Error(w, "failed to build conversation: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := store.Store(ctx, conv); err != nil {
			http.Error(w, "failed to open conversation", http.StatusInternalServerError)
			return
		}
		convCreated = true
	}

	ticket, err := store.FindOpenByConversation(ctx, conv.ID)
	if err != nil {
		http.Error(w, "failed to look up ticket", http.StatusInternalServerError)
		return
	}
	ticketCreated := false
	if ticket == nil || ticket.IsPlaceholder() {
		// A placeholder ticket (empty subject, from the inbound path) is upgraded in place, not duplicated:
		// "one active ticket per conversation" (ticketdomain) must stay true.
		if ticket == nil {
			ticket, err = ticketdomain.NewTicket(tc.TenantID, conv.ID, req.Subject)
			if err != nil {
				http.Error(w, "failed to build ticket: "+err.Error(), http.StatusBadRequest)
				return
			}
			if err := store.StoreTicket(ctx, ticket); err != nil {
				http.Error(w, "failed to open ticket", http.StatusInternalServerError)
				return
			}
			ticketCreated = true
		} else {
			if _, err := q.Exec(ctx, `UPDATE tickets SET subject=$3, updated_at=now() WHERE tenant_id=$1 AND id=$2`,
				tc.TenantID, ticket.ID, req.Subject); err != nil {
				http.Error(w, "failed to set ticket subject", http.StatusInternalServerError)
				return
			}
		}
	}

	// SLA/fila começam a contar AQUI, no clique humano — nunca antes (ADR-0061 Decisão 2). RouteNew é
	// idempotente (só atua enquanto queue_id for NULL), então chamar de novo numa conversa já roteada é
	// inofensivo.
	if err := store.RouteNew(ctx, conv.ID); err != nil {
		http.Error(w, "failed to route the new attendance", http.StatusInternalServerError)
		return
	}

	// Vincula a NOVA conversa à mesma comunidade principal do grupo de origem, se houver uma sem
	// ambiguidade — organizacional apenas, nunca condição para o atendimento já criado acima. Silenciosamente
	// ignorado se o grupo não tiver comunidade principal, ou se o vínculo já existir (clique duplicado).
	var primaryCommunityID uuid.UUID
	err = q.QueryRow(ctx, `
		SELECT community_id FROM community_item_links
		WHERE tenant_id=$1 AND group_id=$2 AND classification='primary' AND status='active'`,
		tc.TenantID, groupID).Scan(&primaryCommunityID)
	if err == nil {
		if linkErr := attempt(ctx, q, func() error {
			_, execErr := q.Exec(ctx, `
				INSERT INTO community_item_links (id, tenant_id, community_id, conversation_id, classification, origin, created_by)
				VALUES ($1,$2,$3,$4,'secondary','manual',$5)`,
				uuid.New(), tc.TenantID, primaryCommunityID, conv.ID, tc.ActorID)
			return execErr
		}); linkErr != nil && pgCode(linkErr) != "23505" { // 23505: a repeat click already linked it (idempotent, expected)
			log.Printf("communities: attendance %s opened but not linked to community %s: %v", conv.ID, primaryCommunityID, linkErr)
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "failed to read group's community", http.StatusInternalServerError)
		return
	}

	h.record(r, tc, auditdomain.ResourceConversation, conv.ID, auditdomain.ActionAttendanceOpenedFromGroup,
		map[string]any{"group_id": groupID, "contact_id": contactID, "subject": req.Subject})
	writeJSON(w, http.StatusOK, openAttendanceResponse{
		ConversationID: conv.ID, ConversationCreated: convCreated, TicketID: ticket.ID, TicketCreated: ticketCreated,
	})
}
