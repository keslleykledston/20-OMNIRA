package application

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// Reconciliation by READING the CRM ("Conferir no CRM", automatic part). The uncertain results of a follow-up are checked without sending anything: the CRM's
// timeline is read (GET, one attempt) and what it shows is compared with what OMNIRA recorded. It NEVER sends, never repeats a send, and it NEVER confirms by
// resemblance (owner decision): a reading only produces a VERDICT, and only PROVEN changes a state.
//
//   - proven: an external identifier OMNIRA already holds reappears in the timeline. For a follow-up that is the id the CRM returned to us (an attempt with an
//     id is the one whose files are read: its entry is found by that id); for a file, the attachment id the upload answer returned (a file listed under that same
//     id, in the follow-up's entry, with no other eventId). Only then does a file become confirmed. Today an uncertain file normally holds no id (its upload
//     answer was lost), so a file is usually only a probable match;
//   - probable_match: an item that LOOKS like ours: a file with the same generated name in the follow-up's entry (the CRM lists an id of its own for it), or, for a
//     follow-up WITHOUT an id, exactly one entry whose fingerprint (tenant, ticket, visibility, text, files) recomputed from the entry's own content and isPrivate
//     equals the attempt's, within the time window. Name, size and time may indicate a match; they do not prove identity. The candidate (its id, date, size) is
//     recorded and the attempt / file stays PENDING RECONCILIATION (uncertain): nothing is adopted, nothing is confirmed, nothing is sent. A PERSON confirms the
//     candidate explicitly (ReconcileFollowup, decision "candidate"), or says it is not there;
//   - not_found: nothing that fits. A hint only (if the CRM rewrites the text the fingerprint never fits): nothing changes, nothing is rejected, nothing is sent;
//   - ambiguous: more than one fit, a fit in a list that is cut, a repeated name;
//   - unreadable: the read failed, the shape is unknown, the list is cut or an entry could not be compared, so an absence proves nothing.
const (
	// the clock of the CRM and ours are not the same: an entry older than the attempt by more than this cannot be the attempt's
	timelineClockSkew = 5 * time.Minute
)

// ReadResult is the verdict of one reading (the stored one: ticketsdomain.ReadVerdict).
type ReadResult = ticketsdomain.ReadVerdict

const (
	ReadProven        = ticketsdomain.ReadProven        // an identifier OMNIRA holds reappeared: the only verdict that changes a state
	ReadProbableMatch = ticketsdomain.ReadProbableMatch // something that looks like ours, not proven: waits for a person
	ReadNotFound      = ticketsdomain.ReadNotFound      // nothing that was uncertain is in the CRM (a hint)
	ReadAmbiguous     = ticketsdomain.ReadAmbiguous     // more than one fit, or a fit in a cut list
	ReadUnreadable    = ticketsdomain.ReadUnreadable    // the read failed or could not be interpreted: nothing was concluded
)

// Reasons (stable codes, never the provider's words).
const (
	ReasonNotSupported      = "NOT_SUPPORTED"
	ReasonTruncated         = "TRUNCATED"
	ReasonInconclusive      = "INCONCLUSIVE" // entries that could not be compared exist, so an absence proves nothing
	ReasonNotInTimeline     = "FOLLOWUP_NOT_IN_TIMELINE"
	ReasonAttachmentsHidden = "ATTACHMENTS_NOT_LISTED"
	ReasonSeveralCandidates = "SEVERAL_CANDIDATES"
	ReasonContentUnverified = "CONTENT_NOT_VERIFIED_VERBATIM" // a "not found" only means "no entry with this exact text"
	ReasonNameMatch         = "NAME_MATCH"                    // probable: only the generated file name fits
	ReasonNameMatchNoID     = "NAME_MATCH_NO_ID"              // probable: the name fits but the CRM lists no id of its own for the file
	ReasonContentMatch      = "CONTENT_FINGERPRINT_MATCH"     // probable: text + visibility + window fit (no id held to prove it)
	ReasonIDNotListed       = "HELD_ATTACHMENT_ID_NOT_LISTED" // the attachment id OMNIRA holds is not in the entry
	ReasonIDProven          = "HELD_ID_LISTED"                // proven by the identifier OMNIRA holds
)

// FileRead is the reading of one uncertain file.
type FileRead struct {
	FileID uuid.UUID
	// Result is a ReadResult: proven | probable_match | not_found | ambiguous | unreadable
	Result ReadResult
	Reason string
	// Match: "name" when the only evidence is the generated file name (an inference, never a proof).
	Match string
	// CandidateID: the CRM's attachment id of the probable match ("" when it lists none).
	CandidateID string
}

// ReadCandidate is the CRM item that looks like the uncertain follow-up: ids, a date and a size, never the text.
type ReadCandidate struct {
	ID    string
	At    *time.Time
	Chars int
}

// ReadReport is what the reading concluded; it is returned beside the attempt's own state.
type ReadReport struct {
	Scope      ResolveScope
	Result     ReadResult
	Reason     string
	Truncated  bool
	Candidates int
	// Candidate: set for a probable match of a follow-up without an id.
	Candidate *ReadCandidate
	Files     []FileRead
}

// ReconcileByReadCommand: the attempt only; what to look for is read from the attempt itself.
type ReconcileByReadCommand struct {
	TenantID       uuid.UUID
	ConversationID uuid.UUID
	ActorUserID    uuid.UUID
	AttemptID      uuid.UUID
	// ServiceCaseID (optional): the demand whose ticket is meant (a group has one per demand); nil = the conversation's active ticket.
	ServiceCaseID *uuid.UUID
}

// ReconcileFollowupByRead reads the CRM ticket's timeline and settles what it can prove. See the comment of the file. The same door as every follow-up action
// (ticket.update + the conversation's holder or conversation.manage), the same ticket (the conversation's own, never one named by the caller).
func (s *AddExternalTicketFollowupService) ReconcileFollowupByRead(ctx context.Context, cmd ReconcileByReadCommand) (*FollowupResult, error) {
	rc, err := s.prepareRead(ctx, cmd)
	if err != nil {
		return nil, err
	}
	tl, why := s.readTimeline(ctx, rc)
	return s.applyRead(ctx, cmd, rc, tl, why)
}

// readCall is what the preparation of a reading leaves for the CRM read: the proven target and the attempt as the first session saw it.
type readCall struct {
	target    *followupTarget
	attempt   *ticketsdomain.ExternalNoteAttempt
	scope     ResolveScope
	uncertain []ticketsdomain.FollowupFile
}

// prepareRead is everything a reading asks before the CRM is read: the door, the target, the attempt (locked) and what is uncertain in it.
func (s *AddExternalTicketFollowupService) prepareRead(ctx context.Context, cmd ReconcileByReadCommand) (*readCall, error) {
	if cmd.TenantID == uuid.Nil || cmd.ConversationID == uuid.Nil || cmd.ActorUserID == uuid.Nil || cmd.AttemptID == uuid.Nil {
		return nil, ErrInvalidFollowupCommand
	}
	if err := s.authorizeActor(ctx, cmd.TenantID, cmd.ConversationID, cmd.ActorUserID); err != nil {
		return nil, err
	}
	t, err := s.resolveTarget(ctx, cmd.TenantID, cmd.ConversationID, cmd.ServiceCaseID)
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

	rc := &readCall{target: t, attempt: attempt}
	switch {
	case attempt.State == ticketsdomain.AttemptOutcomeUnknown && attempt.FollowupID == nil && attempt.ManualResolution == nil:
		rc.scope = ResolveFollowup
	case attempt.State == ticketsdomain.AttemptConfirmedSuccess && attempt.FollowupID != nil:
		rc.scope = ResolveFiles
		all, err := s.files.List(ctx, attempt.ID)
		if err != nil {
			return nil, err
		}
		for _, f := range all {
			if f.State == ticketsdomain.FileUncertain {
				rc.uncertain = append(rc.uncertain, f)
			}
		}
		if len(rc.uncertain) == 0 {
			return nil, ErrNothingToResolve
		}
	default:
		return nil, ErrNothingToResolve
	}
	return rc, nil
}

// readTimeline reads the CRM (one GET, never repeated). why is the stable reason when there is no timeline to compare with.
func (s *AddExternalTicketFollowupService) readTimeline(ctx context.Context, rc *readCall) (*connectors.TicketTimeline, string) {
	reader, ok := rc.target.rt.TicketingConnector.(connectors.TicketTimelineReader)
	if !ok {
		return nil, ReasonNotSupported
	}
	tl, err := reader.GetTicketTimeline(ctx, rc.attempt.ExternalTicketID)
	if err != nil {
		return nil, string(connectors.TicketingErrorCodeOf(err))
	}
	return tl, ""
}

// applyRead compares what the reading found with what OMNIRA recorded, records the verdict and the audit, and answers. It touches the database only.
func (s *AddExternalTicketFollowupService) applyRead(ctx context.Context, cmd ReconcileByReadCommand, rc *readCall, tl *connectors.TicketTimeline, why string) (*FollowupResult, error) {
	attempt, scope, uncertain := rc.attempt, rc.scope, rc.uncertain
	report := &ReadReport{Scope: scope, Result: ReadUnreadable}
	switch {
	case tl == nil:
		report.Reason = why
	case scope == ResolveFollowup:
		if err := s.settleFollowupByRead(ctx, cmd.TenantID, attempt, tl, report); err != nil {
			return nil, err
		}
	default:
		if err := s.settleFilesByRead(ctx, attempt, uncertain, tl, report); err != nil {
			return nil, err
		}
	}

	if err := s.recordReads(ctx, cmd.ActorUserID, attempt, uncertain, report); err != nil {
		return nil, err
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

// recordReads keeps the verdict of this reading (and the candidate), so the screen still says "pending reconciliation" after a reload and so a person's
// confirmation can only be of the very candidate that was shown. Ids, a date and sizes only.
func (s *AddExternalTicketFollowupService) recordReads(ctx context.Context, actor uuid.UUID, a *ticketsdomain.ExternalNoteAttempt, uncertain []ticketsdomain.FollowupFile, rep *ReadReport) error {
	var reads []ports.NewFollowupRead
	if rep.Scope == ResolveFollowup {
		r := ports.NewFollowupRead{Verdict: rep.Result, Reason: rep.Reason}
		if rep.Candidate != nil && rep.Result == ReadProbableMatch {
			chars := rep.Candidate.Chars
			r.CandidateID, r.CandidateAt, r.CandidateChars = rep.Candidate.ID, rep.Candidate.At, &chars
		}
		reads = append(reads, r)
	} else {
		byFile := map[uuid.UUID]FileRead{}
		for _, f := range rep.Files {
			byFile[f.FileID] = f
		}
		for _, f := range uncertain {
			fr, ok := byFile[f.ID]
			if !ok { // the entry itself could not be read: every file shares the verdict
				fr = FileRead{FileID: f.ID, Result: rep.Result, Reason: rep.Reason}
			}
			r := ports.NewFollowupRead{FileID: f.ID, Verdict: fr.Result, Reason: fr.Reason}
			if fr.Result == ReadProbableMatch {
				r.CandidateID = fr.CandidateID
			}
			reads = append(reads, r)
		}
	}
	return s.files.RecordReads(ctx, a.ID, actor, reads)
}

// settleFollowupByRead: the follow-up has no id, so nothing can PROVE an entry is ours. Finds the entries that fit this attempt's fingerprint (see the comment
// of the file); at most one PROBABLE candidate is reported, never adopted.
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

	type candidate struct {
		id    string
		at    time.Time
		chars int
	}
	var candidates []candidate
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
			candidates = append(candidates, candidate{id: id, at: it.Date, chars: utf8.RuneCountInString(strings.TrimSpace(it.Content))})
		}
	}
	rep.Candidates = len(candidates)

	switch {
	case len(candidates) == 1 && !tl.Truncated:
		// the fingerprint fits exactly one entry: PROBABLE. The attempt holds no id the CRM returned, so nothing here is proof: it waits for a person.
		c := &ReadCandidate{ID: candidates[0].id, Chars: candidates[0].chars}
		if !candidates[0].at.IsZero() {
			at := candidates[0].at
			c.At = &at
		}
		rep.Result, rep.Reason, rep.Candidate = ReadProbableMatch, ReasonContentMatch, c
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

// settleFilesByRead: the follow-up has an id (the one the CRM returned to us), so its entry is found by identifier. A file is PROVEN only by the attachment id
// OMNIRA already holds; by name it is only a PROBABLE match, and what is not there stays uncertain (nothing is rejected: that is a person's decision).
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
	// an attachment the CRM says belongs to ANOTHER follow-up is not this entry's
	var listed []connectors.TimelineAttachment
	for _, att := range entry.Attachments {
		if att.EventID == "" || att.EventID == fid {
			listed = append(listed, att)
		}
	}

	var proven []ports.FileReadResult
	counts := map[ReadResult]int{}
	for _, f := range uncertain {
		fr := FileRead{FileID: f.ID}
		switch {
		case f.ExternalAttachmentID != nil && *f.ExternalAttachmentID != "":
			// OMNIRA holds the CRM's own id for this file: the CRM listing the same id under this follow-up is PROOF
			found := false
			for _, att := range listed {
				found = found || att.ID == *f.ExternalAttachmentID
			}
			switch {
			case found:
				fr.Result, fr.Reason = ReadProven, ReasonIDProven
				proven = append(proven, ports.FileReadResult{FileID: f.ID, To: ticketsdomain.FileConfirmed, ExternalAttachmentID: *f.ExternalAttachmentID})
			case tl.Truncated:
				fr.Result, fr.Reason = ReadUnreadable, ReasonTruncated
			default:
				fr.Result, fr.Reason = ReadNotFound, ReasonIDNotListed
			}
		default:
			var named []connectors.TimelineAttachment
			for _, att := range listed {
				if att.Name == f.Name {
					named = append(named, att)
				}
			}
			switch {
			case len(named) > 1:
				fr.Result, fr.Reason = ReadAmbiguous, ReasonSeveralCandidates
			case len(named) == 1 && named[0].ID != "" && len(named[0].ID) <= 128:
				// a file of this name, with an id of the CRM's own, sits in OUR follow-up. The name is the only link (an inference): probable, for a person to confirm
				fr.Result, fr.Reason, fr.Match, fr.CandidateID = ReadProbableMatch, ReasonNameMatch, "name", named[0].ID
			case len(named) == 1: // listed but with no id of its own to keep
				fr.Result, fr.Reason, fr.Match = ReadProbableMatch, ReasonNameMatchNoID, "name"
			case tl.Truncated: // the list is cut: an absence proves nothing
				fr.Result, fr.Reason = ReadUnreadable, ReasonTruncated
			default:
				fr.Result, fr.Reason = ReadNotFound, ReasonContentUnverified
			}
		}
		counts[fr.Result]++
		rep.Files = append(rep.Files, fr)
	}
	if len(proven) > 0 {
		if _, err := s.files.ReconcileFiles(ctx, a.ID, proven); err != nil {
			return err
		}
	}
	// the overall verdict is the weakest thing left unproven (proven only when every file is)
	switch {
	case counts[ReadProven] == len(uncertain):
		rep.Result = ReadProven
	case counts[ReadAmbiguous] > 0:
		rep.Result = ReadAmbiguous
	case counts[ReadProbableMatch] > 0:
		rep.Result = ReadProbableMatch
	case counts[ReadUnreadable] > 0:
		rep.Result = ReadUnreadable
	default:
		rep.Result = ReadNotFound
	}
	if tl.Truncated && rep.Result != ReadProven {
		rep.Reason = ReasonTruncated
	}
	return nil
}

// auditReadChecked: ids, counts, the verdict and the reason; never the text, a file name or what the CRM answered. (The CRM's own ids of a candidate are ids.)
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
		if rep.Candidate != nil {
			ev.SetMetadata("candidate_id", rep.Candidate.ID)
			ev.SetMetadata("candidate_chars", rep.Candidate.Chars)
		}
		counts := map[string]int{}
		var cands []string
		for _, f := range rep.Files {
			counts[string(f.Result)]++
			if f.CandidateID != "" {
				cands = append(cands, f.CandidateID)
			}
		}
		ev.SetMetadata("files", counts)
		if len(cands) > 0 {
			ev.SetMetadata("candidate_attachment_ids", cands)
		}
	})
}
