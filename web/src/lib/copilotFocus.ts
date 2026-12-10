// CP.09: "Analisar com o Copiloto" on a file of the conversation. The bubble does not know whether a Copilot panel is open for this attendance; it asks, and the panel (if any) answers
// by setting `handled`. Nothing here sends anything: the panel only puts the message in focus and the agent writes/sends the question. The server decides every request.
export const COPILOT_FOCUS_EVENT = 'omnira:copilot-focus';
export const MAX_FOCUS_MESSAGES = 3; // same bound as the server (application.MaxFocusMessages)

export interface CopilotFocusDetail {
  conversationId: string;
  messageId: string;
  handled: boolean;
}

/** Returns true when a Copilot panel of that attendance took the message into focus. */
export function requestCopilotFocus(conversationId: string, messageId: string): boolean {
  const detail: CopilotFocusDetail = { conversationId, messageId, handled: false };
  window.dispatchEvent(new CustomEvent<CopilotFocusDetail>(COPILOT_FOCUS_EVENT, { detail }));
  return detail.handled;
}
