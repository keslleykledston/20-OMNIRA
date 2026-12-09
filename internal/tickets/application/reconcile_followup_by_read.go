package application

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// Reconciliation by READING the CRM ("Conferir no CRM", automatic part). The uncertain results of a follow-up are settled without sending anything: the CRM's
// timeline is read (GET, one attempt) and what it shows is compared with what OMNIRA recorded. It NEVER sends, never repeats a send, and anything it cannot
// prove (the read failed, the shape is unknown, the list is cut, two entries fit) is left exactly as it was for a person to decide (ReconcileFollowup).
//
// What can be proven, and what cannot:
//   - a follow-up WITH an id (some files uncertain): the entry whose id (or eventId) is that id is found, and its attachments are looked at. A file listed there
//     with the CRM's attachment id is CONFIRMED (the CRM itself ties it to our follow-up); the match is by the generated file name, which is an inference
//     (Match "name", shown as "provável"). A file not listed, in an entry that does list its attachments and a list that is not cut, is NOT FOUND: it goes to
//     rejected (NOT_FOUND_IN_CRM), which only ever allows an explicit "send this file again" to the same follow-up;
//   - a follow-up WITHOUT an id (its answer was lost): OMNIRA does not keep the text, only a fingerprint of (tenant, ticket, visibility, text, files). An entry is a
//     candidate only if the same fingerprint recomputed from the entry's own content and isPrivate is equal to the attempt's. EXACTLY one candidate (and a list
//     that is not cut, and no entry that could not be compared) adopts its id and confirms the attempt; none is NOT FOUND (a hint only: if the CRM rewrites the
//     text the fingerprint never fits, so the person still confirms before sending again); two or more is AMBIGUOUS. An id already held by another attempt of the
//     same ticket is never a candidate.
const (
	// the clock of the CRM and ours are not the same: an entry older than the attempt by more than this cannot be the attempt's
	timelineClockSkew = 5 * time.Minute

	// FileNotFoundInCRM is the failure code of a file whose absence was read from the CRM.
	FileNotFoundInCRM = "NOT_FOUND_IN_CRM"
)

// ReadResult is the verdict of one reading.
type ReadResult string

const (
	ReadConfirmed  ReadResult = "confirmed"  // everything that was uncertain was found
	ReadNotFound   ReadResult = "not_found"  // nothing that was uncertain is in the CRM
	ReadPartial    ReadResult = "partial"    // some found, some not
	ReadAmbiguous  ReadResult = "ambiguous"  // the CRM shows more than one fit, or a fit that is only probable
	ReadUnreadable ReadResult = "unreadable" // the read failed or could not be interpreted: nothing was concluded
)

// Reasons (stable codes, never the provider's words).
const (
	ReasonNotSupported      = "NOT_SUPPORTED"
	ReasonTruncated         = "TRUNCATED"
	ReasonInconclusive      = "INCONCLUSIVE" // entries that could not be compared exist, so an absence proves nothing
	ReasonNotInTimeline     = "FOLLOWUP_NOT_IN_TIMELINE"
	ReasonAttachmentsHidden = "ATTACHMENTS_NOT_LISTED"
	ReasonSeveralCandidates = "SEVERAL_CANDIDATES"
	ReasonIDHeldByAnother   = "ID_HELD_BY_ANOTHER_ATTEMPT"
	ReasonContentUnverified = "CONTENT_NOT_VERIFIED_VERBATIM" // a "not found" only means "no entry with this exact text"
)

// FileRead is the reading of one uncertain file.
type FileRead struct {
	FileID uuid.UUID
	// Result: "confirmed" | "probable" (found by name, not settled) | "not_found" | "ambiguous" | "unknown"
	Result string
	// Match: "name" when the only evidence is the generated file name (an inference).
	Match string
}

// ReadReport is what the reading concluded; it is returned beside the attempt's own state.
type ReadReport struct {
	Scope      ResolveScope
	Result     ReadResult
	Reason     string
	Truncated  bool
	Candidates int
	Files      []FileRead
}

// ReconcileByReadCommand: the attempt only; what to look for is read from the attempt itself.
type ReconcileByReadCommand struct {
	TenantID       uuid.UUID
	ConversationID uuid.UUID
	ActorUserID    uuid.UUID
	AttemptID      uuid.UUID
}

// ReconcileFollowupByRead reads the CRM ticket's timeline and settles what it can prove. See the comment of the file. The same door as every follow-up action
// (ticket.update + the conversation's holder or conversation.manage), the same ticket (the conversation's own, never one named by the caller).
func (s *AddExternalTicketFollowupService) ReconcileFollowupByRead(ctx context.Context, cmd ReconcileByReadCommand) (*FollowupResult, error) {
	if cmd.TenantID == uuid.Nil || cmd.ConversationID == uuid.Nil || cmd.ActorUserID == uuid.Nil || cmd.AttemptID == uuid.Nil {
		return nil, ErrInvalidFollowupCommand
	}
	if err := s.authorizeActor(ctx, cmd.TenantID, cmd.ConversationID, cmd.ActorUserID); err != nil {
		return nil, err
	}
	t, err := s.resolveTarget(ctx, cmd.TenantID, cmd.ConversationID)
	if err != nil {
		return nil, err
	}
	if err := s.files.Lock(ctx, cmd.AttemptID); err != nil {
		return nil, err
	}
	attempt, err := s.attemptOf(ctx, cmd.ConversationID, cmd.AttemptID)
	if err != nil {
		return nil, err
	}
	if attempt.LocalTicketID != t.ticket.ID || attempt.ExternalTicketID != t.external || attempt.Provider != t.provider {
		return nil, ErrAttemptOtherTicket
	}

	var scope ResolveScope
	var uncertain []ticketsdomain.FollowupFile
	switch {
	case attempt.State == ticketsdomain.AttemptOutcomeUnknown && attempt.FollowupID == nil && attempt.ManualResolution == nil:
		scope = ResolveFollowup
	case attempt.State == ticketsdomain.AttemptConfirmedSuccess && attempt.FollowupID != nil:
		scope = ResolveFiles
		all, err := s.files.List(ctx, attempt.ID)
		if err != nil {
			return nil, err
		}
		for _, f := range all {
			if f.State == ticketsdomain.FileUncertain {
				uncertain = append(uncertain, f)
			}
		}
		if len(uncertain) == 0 {
			return nil, ErrNothingToResolve
		}
	default:
		return nil, ErrNothingToResolve
	}

	report := &ReadReport{Scope: scope, Result: ReadUnreadable}
	reader, ok := t.rt.TicketingConnector.(connectors.TicketTimelineReader)
	switch {
	case !ok:
		report.Reason = ReasonNotSupported
	default:
		tl, rerr := reader.GetTicketTimeline(ctx, attempt.ExternalTicketID)
		if rerr != nil {
			report.Reason = string(connectors.TicketingErrorCodeOf(rerr))
		} else if scope == ResolveFollowup {
			if err := s.settleFollowupByRead(ctx, cmd.TenantID, attempt, tl, report); err != nil {
				return nil, err
			}
		} else if err := s.settleFilesByRead(ctx, attempt, uncertain, tl, report); err != nil {
			return nil, err
		}
	}

	fresh, err := s.attemptOf(ctx, cmd.ConversationID, cmd.AttemptID)
	if err != nil {
		return nil, err
	}
	if err := s.auditReadChecked(ctx, cmd, fresh, report); err != nil {
		return nil, err
	}
	res, err := s.view(ctx, outcomeOfAttempt(fresh), fresh)
	if err != nil {
		return nil, err
	}
	res.Read = report
	return res, nil
}

// contentVariants: the texts the CRM's entry could be the sent one in. The sent text was trimmed (ValidateTicketNote); line breaks are the only thing normalised.
func contentVariants(content string) []string {
	c := strings.TrimSpace(content)
	lf := strings.ReplaceAll(c, "\r\n", "\n")
	crlf := strings.ReplaceAll(lf, "\n", "\r\n")
	out := []string{c}
	for _, v := range []string{lf, crlf} {
		dup := false
		for _, o := range out {
			dup = dup || o == v
		}
		if !dup {
			out = append(out, v)
		}
	}
	return out
}

// settleFollowupByRead: the follow-up has no id. Finds the entries that are THIS attempt's text (see the comment of the file) and decides.
func (s *AddExternalTicketFollowupService) settleFollowupByRead(ctx context.Context, tenantID uuid.UUID, a *ticketsdomain.ExternalNoteAttempt, tl *connectors.TicketTimeline, rep *ReadReport) error {
	rep.Truncated = tl.Truncated
	known, err := s.files.KnownFollowupIDs(ctx, a.Provider, a.ExternalTicketID)
	if err != nil {
		return err
	}
	isKnown := map[string]bool{}
	for _, k := range known {
		isKnown[k] = true
	}
	var recorded []ports.NewFollowupFile
	if a.AttachmentCount > 0 {
		files, err := s.files.List(ctx, a.ID)
		if err != nil {
			return err
		}
		for _, f := range files {
			recorded = append(recorded, ports.NewFollowupFile{SourceMessageID: f.SourceMessageID, SHA256: f.SHA256})
		}
	}

	var candidates []string // the id each candidate would be adopted under
	incomparable := tl.Skipped
	for _, it := range tl.Items {
		id := it.ID
		if id == "" {
			id = it.EventID
		}
		if isKnown[it.ID] || isKnown[it.EventID] {
			continue // already some attempt's own follow-up
		}
		if !it.Date.IsZero() && it.Date.Before(a.CreatedAt.Add(-timelineClockSkew)) {
			continue // older than the attempt
		}
		if !it.HasContent || it.Private == nil || utf8.RuneCountInString(it.Content) > connectors.K3GNoteMaxRunes*2 {
			incomparable++
			continue
		}
		matched := false
		for _, v := range contentVariants(it.Content) {
			if followupRequestHash(tenantID, a.LocalTicketID, a.Provider, a.ExternalTicketID, *it.Private, v, recorded) == a.RequestHash ||
				noteRequestHash(tenantID, a.LocalTicketID, a.Provider, a.ExternalTicketID, *it.Private, v) == a.RequestHash {
				matched = true
				break
			}
		}
		if matched {
			candidates = append(candidates, id)
		}
	}
	rep.Candidates = len(candidates)

	switch {
	case len(candidates) == 1 && !tl.Truncated:
		if _, err := s.files.AdoptFollowupID(ctx, a.ID, candidates[0]); err != nil {
			if errors.Is(err, ports.ErrFollowupIDNotAdoptable) {
				rep.Result, rep.Reason = ReadAmbiguous, ReasonIDHeldByAnother
				return nil
			}
			return err
		}
		rep.Result = ReadConfirmed
	case len(candidates) == 1: // one fit, but the list is cut: another identical entry may be beyond it
		rep.Result, rep.Reason = ReadAmbiguous, ReasonTruncated
	case len(candidates) >= 2:
		rep.Result, rep.Reason = ReadAmbiguous, ReasonSeveralCandidates
	case tl.Truncated:
		rep.Result, rep.Reason = ReadUnreadable, ReasonTruncated
	case incomparable > 0:
		rep.Result, rep.Reason = ReadUnreadable, ReasonInconclusive
	default:
		rep.Result, rep.Reason = ReadNotFound, ReasonContentUnverified
	}
	return nil
}

// settleFilesByRead: the follow-up has an id. Finds its entry and looks at its attachments.
func (s *AddExternalTicketFollowupService) settleFilesByRead(ctx context.Context, a *ticketsdomain.ExternalNoteAttempt, uncertain []ticketsdomain.FollowupFile, tl *connectors.TicketTimeline, rep *ReadReport) error {
	rep.Truncated = tl.Truncated
	fid := *a.FollowupID
	var entries []connectors.TimelineItem
	for _, it := range tl.Items {
		if it.ID == fid || it.EventID == fid {
			entries = append(entries, it)
		}
	}
	rep.Candidates = len(entries)
	switch {
	case len(entries) == 0:
		rep.Result, rep.Reason = ReadUnreadable, ReasonNotInTimeline
		return nil
	case len(entries) > 1:
		rep.Result, rep.Reason = ReadAmbiguous, ReasonSeveralCandidates
		return nil
	case !entries[0].AttachmentsListed:
		rep.Result, rep.Reason = ReadUnreadable, ReasonAttachmentsHidden
		return nil
	}
	entry := entries[0]

	var updates []ports.FileReadResult
	var settledConfirmed, notFound, undecided int
	for _, f := range uncertain {
		var named []connectors.TimelineAttachment
		for _, att := range entry.Attachments {
			if att.Name == f.Name {
				named = append(named, att)
			}
		}
		fr := FileRead{FileID: f.ID}
		switch {
		case len(named) > 1:
			fr.Result = "ambiguous"
			undecided++
		case len(named) == 1 && named[0].ID != "" && len(named[0].ID) <= 128:
			// the CRM itself ties a file of this name, with its own id, to OUR follow-up; the name is the only link (an inference)
			fr.Result, fr.Match = "confirmed", "name"
			updates = append(updates, ports.FileReadResult{FileID: f.ID, To: ticketsdomain.FileConfirmed, ExternalAttachmentID: named[0].ID})
			settledConfirmed++
		case len(named) == 1: // listed but with no id of its own to keep: not trusted as a confirmation
			fr.Result, fr.Match = "probable", "name"
			undecided++
		case tl.Truncated:
			fr.Result = "unknown" // the list is cut: an absence proves nothing
			undecided++
		default:
			fr.Result = "not_found"
			updates = append(updates, ports.FileReadResult{FileID: f.ID, To: ticketsdomain.FileRejected, FailureCode: FileNotFoundInCRM})
			notFound++
		}
		rep.Files = append(rep.Files, fr)
	}
	if len(updates) > 0 {
		if _, err := s.files.ReconcileFiles(ctx, a.ID, updates); err != nil {
			return err
		}
	}
	switch {
	case undecided > 0:
		rep.Result = ReadAmbiguous
		if tl.Truncated {
			rep.Reason = ReasonTruncated
		}
	case notFound == 0:
		rep.Result = ReadConfirmed
	case settledConfirmed == 0:
		rep.Result = ReadNotFound
	default:
		rep.Result = ReadPartial
	}
	return nil
}

// auditReadChecked: ids, counts and the verdict; never the text, a file name or what the CRM answered.
func (s *AddExternalTicketFollowupService) auditReadChecked(ctx context.Context, cmd ReconcileByReadCommand, a *ticketsdomain.ExternalNoteAttempt, rep *ReadReport) error {
	return s.store(ctx, cmd.TenantID, cmd.ActorUserID, auditdomain.ActionTicketFollowupReadChecked, a.ID, func(ev *auditdomain.AuditEvent) {
		ev.SetMetadata("conversation_id", cmd.ConversationID.String())
		ev.SetMetadata("external_ticket_id", a.ExternalTicketID)
		ev.SetMetadata("scope", string(rep.Scope))
		ev.SetMetadata("result", string(rep.Result))
		ev.SetMetadata("reason", rep.Reason)
		ev.SetMetadata("truncated", rep.Truncated)
		ev.SetMetadata("candidates", rep.Candidates)
		if a.FollowupID != nil {
			ev.SetMetadata("followup_id", *a.FollowupID)
		}
		counts := map[string]int{}
		for _, f := range rep.Files {
			counts[f.Result]++
		}
		ev.SetMetadata("files", counts)
	})
}
