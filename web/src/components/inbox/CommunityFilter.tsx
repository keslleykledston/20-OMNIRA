import type { InboxCommunitiesSummary } from '../../types/api';

interface Props {
  /** The server's summary (distinct groups). The numbers are shown as they come: never summed or recomputed here. */
  summary: InboxCommunitiesSummary;
  /** '' = every community, 'none' = the groups in no community, otherwise a community id. */
  value: string;
  onChange: (value: string) => void;
}

/** Compact "Comunidade" filter of the Grupos tab (F8). The list does the filtering (`community_id`); this only picks the value. Names are third-party text: rendered literally. */
export default function CommunityFilter({ summary, value, onChange }: Props) {
  return (
    <label className="flex min-w-0 items-center gap-2 text-xs text-text-secondary">
      <span className="flex-shrink-0">Comunidade</span>
      <select
        aria-label="Comunidade"
        value={value}
        onChange={(e) => onChange(e.target.value)}
        className="h-8 min-w-0 flex-1 truncate rounded-control border border-transparent bg-surface-muted px-2 text-xs font-medium text-text-primary focus:outline-none focus:ring-2 focus:ring-accent-primary"
      >
        <option value="">Todas ({summary.total_groups})</option>
        {summary.communities.map((c) => (
          <option key={c.community_id ?? c.name} value={c.community_id ?? ''}>
            {c.name || 'Sem nome'} ({c.groups})
          </option>
        ))}
        <option value="none">Sem comunidade ({summary.without_community.groups})</option>
      </select>
    </label>
  );
}
