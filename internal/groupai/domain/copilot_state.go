package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// StateSnapshot is what a suggestion stands on, read from the database: the state of each subject (occurrence) and of each cited message (the subjects it is tied to and the state
// of the reply obligations that start at it). A suggestion records the hash of this state AS THE MODEL SAW IT; before anything is applied, and when a late answer arrives, the
// state is read again: any difference means a person (or another run) decided meanwhile, and the suggestion becomes `superseded` instead of overwriting that decision.
type StateSnapshot struct {
	Cases    map[uuid.UUID]string
	Messages map[uuid.UUID]string
}

// CaseState is the part of a subject that a decision of a person changes: its state, its reopenings and how many messages are tied to it.
func CaseState(status string, reopenCount, evidence int) string {
	return status + "|" + strconv.Itoa(reopenCount) + "|" + strconv.Itoa(evidence)
}

// MessageState is the part of a message that a decision of a person changes: the subjects it is tied to and the state of its reply obligations.
func MessageState(caseLinks, obligationStates []string) string {
	a := append([]string(nil), caseLinks...)
	b := append([]string(nil), obligationStates...)
	sort.Strings(a)
	sort.Strings(b)
	return "links=" + strings.Join(a, ",") + ";obl=" + strings.Join(b, ",")
}

// messagePart extracts one part of a message's state: "links" (the subjects it is tied to) or "obl" (its reply obligations).
func messagePart(state, part string) string {
	links, obl, _ := strings.Cut(state, ";obl=")
	if part == "obl" {
		return obl
	}
	return strings.TrimPrefix(links, "links=")
}

// HashFor is the state hash of a suggestion against a snapshot: its kind, its subject's state and, for each cited message, ONLY the part of its state the suggestion is about (a
// suggestion to tie a message to a subject stands on the subjects it is tied to; one to mark a reply obligation, on its obligations; accepting one of them must not retire the other).
// A target missing from the snapshot hashes as "gone", so a vanished subject also changes the hash.
func (s StateSnapshot) HashFor(sg Suggestion) string {
	part := "obl"
	switch sg.Kind {
	case KindAssignMessage, KindNewSubject:
		part = "links"
	}
	var b strings.Builder
	b.WriteString(string(sg.Kind))
	b.WriteString("\n")
	if sg.CaseID != nil && sg.Kind != KindNewSubject {
		st, ok := s.Cases[*sg.CaseID]
		if !ok {
			st = "gone"
		}
		b.WriteString("case:" + sg.CaseID.String() + "=" + st + "\n")
	}
	ids := make([]string, len(sg.Evidence))
	for i, id := range sg.Evidence {
		ids[i] = id.String()
	}
	sort.Strings(ids)
	for _, id := range ids {
		u, _ := uuid.Parse(id)
		st, ok := s.Messages[u]
		if !ok {
			b.WriteString("msg:" + id + "=gone\n")
			continue
		}
		b.WriteString("msg:" + id + "=" + messagePart(st, part) + "\n")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}
