import { useEffect, useRef } from 'react';
import { RealtimeEvent } from '../types/api';
import { API_BASE } from '../lib/config';
import { authHeaders, handleUnauthorized } from '../lib/session';
import { ACTING_HEADER, getActingHub } from '../lib/acting';
import { getTenantId } from '../lib/session';

interface UseRealtimeEventsOptions {
  tenantId: string;
  conversationId?: string;
  onEvent: (event: RealtimeEvent) => void;
  onError?: (error: Error) => void;
  /** Called after the stream is re-established following a drop: events may have been missed, refetch. */
  onReconnect?: () => void;
  /**
   * The operation's own acting value ("member" or "hub:<id>"), sent as is (Workspace operations panel, W4). Absent: the tab's acting hub is
   * declared for the tab's tenant only, as before.
   */
  acting?: string;
}

const MAX_BACKOFF_MS = 15000;

/**
 * M05.2 realtime (SSE) subscription.
 * Uses fetch streaming instead of EventSource because EventSource cannot send the
 * Authorization header (putting the JWT in the URL would leak it into logs). Reconnects
 * with exponential backoff and does not resubscribe when callback identities change.
 */
export function useRealtimeEvents({ tenantId, conversationId, onEvent, onError, onReconnect, acting }: UseRealtimeEventsOptions) {
  const onEventRef = useRef(onEvent);
  const onErrorRef = useRef(onError);
  const onReconnectRef = useRef(onReconnect);
  useEffect(() => {
    onEventRef.current = onEvent;
    onErrorRef.current = onError;
    onReconnectRef.current = onReconnect;
  });

  useEffect(() => {
    if (!tenantId) return;
    // Attending through a Hub (ADR-0040 phase 05) the stream declares the same acting context as every other request for the instance; the server admits it
    // in a short transaction, only tells about conversations the contract lets this person see, and ends it within seconds if the access is withdrawn
    // (the reconnect then gets a 404 and the screen shows the notice). The screens keep a slow poll as a net for a dropped stream.
    // An explicit acting value (an operation of the Workspace panel) is sent whatever the tab acts in, "member" included, so a stream of one
    // operation never borrows the tab's acting hub.
    const hub = getActingHub();
    const declaresActing = acting ? acting.startsWith('hub:') : !!hub && tenantId === getTenantId();
    const actingHeaders: Record<string, string> = acting ? { [ACTING_HEADER]: acting } : declaresActing ? { [ACTING_HEADER]: `hub:${hub}` } : {};
    const url = conversationId
      ? `${API_BASE}/tenants/${tenantId}/inbox/conversations/${conversationId}/events`
      : `${API_BASE}/tenants/${tenantId}/inbox/events`;
    const controller = new AbortController();
    let stopped = false;

    const run = async () => {
      let attempt = 0;
      let dropped = false;
      while (!stopped) {
        try {
          const res = await fetch(url, {
            headers: { ...authHeaders(), ...actingHeaders, Accept: 'text/event-stream' },
            signal: controller.signal,
          });
          if (res.status === 401) {
            handleUnauthorized();
            return;
          }
          // Attending through a Hub: 404/403 means the access was withdrawn (the server answers both the same way); retrying only produces refused requests.
          // The screens' own access check (/me/access, every 15 s) drives re-entry and the notice.
          // An operation of the Workspace panel stops too: its list (poll) shows the error and /me/operations drops it.
          if ((declaresActing || !!acting) && (res.status === 404 || res.status === 403)) return;
          if (!res.ok || !res.body) throw new Error(`SSE connection failed (HTTP ${res.status})`);
          attempt = 0;
          if (dropped) onReconnectRef.current?.();
          dropped = true; // any later exit of this loop iteration is a drop
          await readEvents(res.body, (data) => {
            if (stopped) return; // a frame read after the subscription ended (operation switched, screen left) is never delivered
            try {
              const parsed = JSON.parse(data);
              if (parsed && parsed.error) throw new Error(String(parsed.error));
              onEventRef.current(parsed as RealtimeEvent);
            } catch (error) {
              onErrorRef.current?.(new Error(`Failed to handle event: ${data}`));
            }
          });
        } catch (error) {
          if (stopped) return;
          onErrorRef.current?.(error as Error);
        }
        if (stopped) return;
        await sleep(Math.min(1000 * 2 ** attempt, MAX_BACKOFF_MS), controller.signal);
        attempt += 1;
      }
    };
    void run();

    return () => {
      stopped = true;
      controller.abort();
    };
  }, [tenantId, conversationId, acting]);
}

// Minimal SSE parser: events are separated by a blank line; "data:" lines are joined; ":" lines are comments.
export async function readEvents(body: ReadableStream<Uint8Array>, onData: (data: string, event: string) => void): Promise<void> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';
  for (;;) {
    const { done, value } = await reader.read();
    if (done) return;
    buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, '\n');
    let boundary: number;
    while ((boundary = buffer.indexOf('\n\n')) >= 0) {
      const frame = buffer.slice(0, boundary);
      buffer = buffer.slice(boundary + 2);
      const data = frame
        .split('\n')
        .filter((line) => line.startsWith('data:'))
        .map((line) => line.slice(5).replace(/^ /, ''))
        .join('\n');
      // the optional "event:" line names the frame ('message' when absent); callers that do not care keep ignoring the second argument
      const event = frame.split('\n').find((line) => line.startsWith('event:'))?.slice(6).trim() || 'message';
      if (data) onData(data, event);
    }
  }
}

function sleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const timer = setTimeout(resolve, ms);
    signal.addEventListener('abort', () => {
      clearTimeout(timer);
      resolve();
    }, { once: true });
  });
}
