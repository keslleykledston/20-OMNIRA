import { describe, expect, it } from 'vitest';
import {
  isGroupSessionProblem,
  isSessionlessGroup,
  lastReadableMessageId,
  nextViewForKey,
  sessionCaps,
  tabCounts,
  unreadBadge,
  unreadLabel,
  viewParam,
} from '../lib/inboxModel';
import type { InboxCounts, MessageItem } from '../types/api';

const COUNTS: InboxCounts = {
  unit: 'distinct_conversations',
  scope: 'caller_visible_open_conversations',
  features: { unread: true, reply_obligations: true },
  views: {
    all: { unread_conversations: 4, open_reply_obligation_groups: 2 },
    group: { unread_conversations: 3, open_reply_obligation_groups: 2 },
    private: { unread_conversations: 1, open_reply_obligation_groups: 0 },
  },
};

describe('group operations model', () => {
  it('sends the view only while the server says the tabs exist', () => {
    expect(viewParam('group', true)).toBe('group');
    expect(viewParam('group', false)).toBeUndefined();
  });

  it('formats the unread badge: nothing for zero, 99+ when capped', () => {
    expect(unreadBadge(0)).toBeNull();
    expect(unreadBadge(undefined)).toBeNull();
    expect(unreadBadge(7)).toBe('7');
    expect(unreadBadge(99, true)).toBe('99+');
    expect(unreadBadge(99, false)).toBe('99');
    expect(unreadLabel(1)).toBe('1 mensagem não lida');
    expect(unreadLabel(5)).toBe('5 mensagens não lidas');
    expect(unreadLabel(99, true)).toBe('Mais de 99 mensagens não lidas');
  });

  it('reads the tab counters from the server, never from the rows', () => {
    expect(tabCounts(COUNTS, 'group')).toEqual({ unread: 3, pending: 2 });
    expect(tabCounts(COUNTS, 'private')).toEqual({ unread: 1, pending: null });
    expect(tabCounts(undefined, 'all')).toEqual({ unread: null, pending: null });
    expect(tabCounts({ ...COUNTS, features: { unread: false, reply_obligations: false } }, 'group')).toEqual({ unread: null, pending: null });
  });

  it('moves between tabs with the arrow keys, Home and End', () => {
    expect(nextViewForKey('all', 'ArrowRight')).toBe('private');
    expect(nextViewForKey('group', 'ArrowRight')).toBe('all');
    expect(nextViewForKey('all', 'ArrowLeft')).toBe('group');
    expect(nextViewForKey('private', 'Home')).toBe('all');
    expect(nextViewForKey('private', 'End')).toBe('group');
    expect(nextViewForKey('private', 'Enter')).toBeNull();
  });

  it('falls back to the current behaviour when capabilities are absent', () => {
    expect(sessionCaps(undefined)).toEqual({ canClaim: true, canTransfer: true, canFinalize: true, sessionLifecycle: true, canTriage: false, erpEnabled: true });
    expect(sessionCaps(null).sessionLifecycle).toBe(true);
    expect(isSessionlessGroup({ conversation_kind: 'group' })).toBe(false);
  });

  it('follows the capabilities the server sends', () => {
    const caps = sessionCaps({ can_claim: false, can_transfer: false, can_finalize: false, session_lifecycle: false, can_triage: true, erp_enabled: false });
    expect(caps).toEqual({ canClaim: false, canTransfer: false, canFinalize: false, sessionLifecycle: false, canTriage: true, erpEnabled: false });
    expect(isSessionlessGroup({ conversation_kind: 'group', capabilities: { can_claim: false, can_transfer: false, can_finalize: false, session_lifecycle: false, can_triage: false, erp_enabled: true } })).toBe(true);
    // an individual conversation is never sessionless
    expect(isSessionlessGroup({ conversation_kind: 'customer_service', capabilities: { can_claim: true, can_transfer: true, can_finalize: true, session_lifecycle: false, can_triage: false, erp_enabled: true } })).toBe(false);
  });

  it('recognizes the group session problem (409) only', () => {
    expect(isGroupSessionProblem({ response: { status: 409, data: { code: 'group_session_operation_not_allowed' } } })).toBe(true);
    expect(isGroupSessionProblem({ response: { status: 409, data: 'already assigned' } })).toBe(false);
    expect(isGroupSessionProblem({ response: { status: 403, data: { code: 'group_session_operation_not_allowed' } } })).toBe(false);
    expect(isGroupSessionProblem(null)).toBe(false);
  });

  it('marks as read the newest message actually shown, skipping the ones still being sent', () => {
    const m = (id: string, status: MessageItem['status']): MessageItem => ({ id, conversation_id: 'c', body: '', direction: 'inbound', status, created_at: '2026-12-01T10:00:00Z' });
    expect(lastReadableMessageId([m('a', 'received'), m('b', 'received'), m('c', 'queued')])).toBe('b');
    expect(lastReadableMessageId([])).toBeNull();
  });
});
