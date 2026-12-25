package adapters

// HoldSubscriptionsForTest blocks every Subscribe (and notify) of the nudge until the returned function is called: a test uses it to make a change commit in the gap
// between a stream's admission and the moment its nudge subscription exists, deterministically.
func (a *AccessSignals) HoldSubscriptionsForTest() (release func()) {
	a.mu.Lock()
	return a.mu.Unlock
}

// InboxGroupOpsRowsSQLForTest exposes the per-row query of the Hub list for the EXPLAIN check (group-operations F8/B2).
const InboxGroupOpsRowsSQLForTest = inboxGroupOpsRowsSQL
