import type { Page } from '@playwright/test';

// A conversation row of the inbox list (ConversationListPanel): an <li> holding one button whose accessible name carries the
// initials, the assignment badge, the contact name, the time and the preview. The open conversation's header is an <h3> in
// ChatPane, so "row" and "header" stay distinct even when both show the same name.
export const conversationRow = (page: Page, name: string) =>
  page.getByRole('listitem').getByRole('button', { name: new RegExp(`\\b${name}\\b`) });

export const chatHeader = (page: Page, name: string) => page.getByRole('heading', { level: 3, name });

// A message in the open conversation's timeline (MessageBubble renders the body in a <p>); the list row repeats the last
// message as a <span> preview, so an unscoped getByText would match both.
export const timelineMessage = (page: Page, text: string) => page.locator('p').filter({ hasText: text });
