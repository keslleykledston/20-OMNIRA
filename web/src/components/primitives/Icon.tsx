import clsx from 'clsx'

// Single outline icon family for the Omnira shell.
// Inline SVG (the pattern already used in this repo) so no icon dependency is added.
export type IconName =
  | 'dashboard'
  | 'conversations'
  | 'tickets'
  | 'contacts'
  | 'channels'
  | 'reports'
  | 'supervisor'
  | 'search'
  | 'close'
  | 'more'
  | 'clock'
  | 'calendar'
  | 'chevron-down'
  | 'arrow-up'
  | 'arrow-down'
  | 'arrow-left'
  | 'check'
  | 'copy'
  | 'info'
  | 'plus'
  | 'settings'
  | 'whatsapp'
  | 'sparkles'
  | 'paperclip'
  | 'smile'
  | 'key'
  | 'building'
  | 'user-plus'
  | 'user-minus'
  | 'transfer'
  | 'check-circle'
  | 'pause'
  | 'play'
  | 'flag'
  | 'shield-alert'
  | 'shield-check'
  | 'users'
  | 'id-card'
  | 'plug'
  | 'reconcile'
  | 'logout'
  | 'edit'
  | 'trash'
  | 'layers'
  | 'star'
  | 'sun'
  | 'moon'
  | 'monitor'

const paths: Record<IconName, string> = {
  sun: 'M12 16a4 4 0 1 0 0-8 4 4 0 0 0 0 8ZM12 2v2m0 16v2M4.9 4.9l1.4 1.4m11.4 11.4 1.4 1.4M2 12h2m16 0h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4',
  moon: 'M20.5 14.5A8.5 8.5 0 0 1 9.5 3.5a8.5 8.5 0 1 0 11 11Z',
  monitor: 'M4 4h16a1 1 0 0 1 1 1v11a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1Zm8 13v4m-4 0h8',
  'shield-check': 'M12 3 4 7v5c0 4.4 3.4 8.4 8 9 4.6-.6 8-4.6 8-9V7l-8-4Zm-3.5 9 2.5 2.5 4.5-5',
  users: 'M17 20v-1a4 4 0 0 0-3-3.9M3 20v-1a4 4 0 0 1 4-4h3a4 4 0 0 1 4 4v1M12.5 7.5a3.5 3.5 0 1 1-7 0 3.5 3.5 0 0 1 7 0ZM16 4.2a3.5 3.5 0 0 1 0 6.6',
  'id-card': 'M16 10h2m-2 4h2M6.2 15a3 3 0 0 1 5.6 0M7 11a2 2 0 1 0 4 0 2 2 0 0 0-4 0ZM4 5h16a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2Z',
  plug: 'M12 22v-5M9 8V2m6 6V2m3 6v5a4 4 0 0 1-4 4h-4a4 4 0 0 1-4-4V8Z',
  reconcile: 'M8 3 4 7l4 4M4 7h16m-4 14 4-4-4-4m4 4H4',
  'user-plus': 'M16 19v-1a4 4 0 0 0-4-4H7a4 4 0 0 0-4 4v1M9.5 11a3 3 0 1 0 0-6 3 3 0 0 0 0 6ZM19 8v6m3-3h-6',
  'user-minus': 'M16 19v-1a4 4 0 0 0-4-4H7a4 4 0 0 0-4 4v1M9.5 11a3 3 0 1 0 0-6 3 3 0 0 0 0 6ZM22 11h-6',
  transfer: 'M7 7h13m0 0-3-3m3 3-3 3M17 17H4m0 0 3-3m-3 3 3 3',
  'check-circle': 'm8.5 12 2.5 2.5 4.5-5M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0Z',
  pause: 'M9 5v14m6-14v14',
  play: 'M7 4.5v15l12.5-7.5Z',
  flag: 'M5 21V4m0 0h11l-2 4 2 4H5',
  'shield-alert': 'M12 3 4 7v5c0 4.4 3.4 8.4 8 9 4.6-.6 8-4.6 8-9V7l-8-4Zm0 6v4m0 3h.01',
  building: 'M6 22V4a2 2 0 0 1 2-2h8a2 2 0 0 1 2 2v18Zm-2 0h16M10 6h4m-4 4h4m-4 4h4m-4 4h4',
  key: 'M15.5 7.5 19 4m2-2-2 2m0 0 2 2-3.5 3.5-2-2m-2.1 2.1a5 5 0 1 1-7.07 7.07 5 5 0 0 1 7.07-7.07Zm0 0L15.5 7.5',
  paperclip: 'm21.4 11-9.2 9.2a6 6 0 0 1-8.5-8.5l8.6-8.6a4 4 0 1 1 5.7 5.7l-8.6 8.5a2 2 0 0 1-2.8-2.8l8.5-8.5',
  smile: 'M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0ZM8 14s1.5 2 4 2 4-2 4-2M9 9h.01M15 9h.01',
  dashboard: 'M4 13h6V4H4v9Zm0 7h6v-5H4v5Zm10 0h6v-9h-6v9Zm0-16v5h6V4h-6Z',
  conversations: 'M21 12a8 8 0 0 1-11.6 7.1L4 20l1-4.4A8 8 0 1 1 21 12Z',
  tickets: 'M4 8V6a2 2 0 0 1 2-2h12a2 2 0 0 1 2 2v2a2 2 0 0 0 0 4v2a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2v-2a2 2 0 0 0 0-4Z',
  contacts: 'M16 19v-1a4 4 0 0 0-4-4H7a4 4 0 0 0-4 4v1M12 7a3 3 0 1 1-6 0 3 3 0 0 1 6 0Zm9 12v-1a4 4 0 0 0-3-3.9M16 4.1a4 4 0 0 1 0 7.8',
  channels: 'M7 8h10M7 12h6M21 12a9 9 0 0 1-13.1 8L3 21l1-4.9A9 9 0 1 1 21 12Z',
  reports: 'M4 20V10m5 10V4m5 16v-7m5 7V7',
  supervisor: 'M12 3 4 7v5c0 4.4 3.4 8.4 8 9 4.6-.6 8-4.6 8-9V7l-8-4Zm0 6v4m0 3h.01',
  search: 'M21 21l-4.3-4.3M17 11a6 6 0 1 1-12 0 6 6 0 0 1 12 0Z',
  close: 'M6 6l12 12M18 6 6 18',
  more: 'M5 12h.01M12 12h.01M19 12h.01',
  clock: 'M12 7v5l3 2m6-2a9 9 0 1 1-18 0 9 9 0 0 1 18 0Z',
  calendar: 'M8 3v4m8-4v4M4 9h16M5 5h14a1 1 0 0 1 1 1v13a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1Z',
  'chevron-down': 'm6 9 6 6 6-6',
  'arrow-up': 'M12 19V5m0 0-6 6m6-6 6 6',
  'arrow-down': 'M12 5v14m0 0 6-6m-6 6-6-6',
  'arrow-left': 'M19 12H5m0 0 6-6m-6 6 6 6',
  check: 'm5 13 4 4L19 7',
  copy: 'M8 8V5a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1h-3M5 8h10a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V9a1 1 0 0 1 1-1Z',
  settings: 'M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6Zm8-3a7.97 7.97 0 0 0-.2-1.8l2.1-1.6-2-3.4-2.5 1a8 8 0 0 0-3.1-1.8L14 2h-4l-.3 2.4a8 8 0 0 0-3.1 1.8l-2.5-1-2 3.4 2.1 1.6A7.97 7.97 0 0 0 4 12c0 .6.07 1.2.2 1.8l-2.1 1.6 2 3.4 2.5-1a8 8 0 0 0 3.1 1.8L10 22h4l.3-2.4a8 8 0 0 0 3.1-1.8l2.5 1 2-3.4-2.1-1.6c.13-.6.2-1.2.2-1.8Z',
  info: 'M12 16v-4m0-4h.01M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0Z',
  plus: 'M12 5v14M5 12h14',
  whatsapp: 'M21 11.5a8.5 8.5 0 0 1-12.3 7.6L4 20.5l1.5-4.6A8.5 8.5 0 1 1 21 11.5Zm-12 -2.2c0 3.2 2.6 5.8 5.8 5.8.6 0 1-.4 1-.9v-.9c0-.4-.3-.7-.7-.7-.3 0-.6.1-.9.2l-1.3-1.3c.1-.3.2-.6.2-.9 0-.4-.3-.7-.7-.7h-.9c-.5 0-.9.4-.9 1Z',
  sparkles: 'M12 3v4m0 10v4M5 12h4m6 0h4M7 7l2 2M15 15l2 2M17 7l-2 2M9 15l-2 2',
  logout: 'M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9',
  edit: 'M11 4H4a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7M18.5 2.5a2.1 2.1 0 0 1 3 3L12 15l-4 1 1-4Z',
  trash: 'M4 7h16M10 11v6M14 11v6M6 7l1 13a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-13M9 7V4a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v3',
  layers: 'M12 2 2 7l10 5 10-5-10-5ZM2 17l10 5 10-5M2 12l10 5 10-5',
  star: 'm12 3 2.6 5.6 6.1.8-4.4 4.3 1 6.1L12 17l-5.3 2.8 1-6.1-4.4-4.3 6.1-.8Z',
}

interface IconProps {
  name: IconName
  size?: number
  className?: string
}

export function Icon({ name, size = 20, className }: IconProps) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={1.75}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
      className={clsx('flex-shrink-0', className)}
    >
      <path d={paths[name]} />
    </svg>
  )
}
