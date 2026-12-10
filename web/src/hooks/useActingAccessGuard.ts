import { useQueryClient } from '@tanstack/react-query';
import { dropCopilotStateOfHub } from '../lib/accessRevocation';
import { useHubEvents } from './useHubEvents';

/**
 * The workspace of an instance entered as a Hub agent (acting) has no Hub inbox of its own to carry the change signal: this listens to the same stream so a revoked grant closes the
 * Copilot in seconds instead of at the next 60 s look. `enabled` is true only while acting.
 */
export function useActingAccessGuard(hubId: string | null | undefined, enabled: boolean) {
  const qc = useQueryClient();
  useHubEvents(
    hubId ?? '',
    () => {
      void qc.invalidateQueries({ queryKey: ['copilot-delegated-admission'] });
    },
    enabled && !!hubId,
    () => void dropCopilotStateOfHub(qc, hubId ?? ''),
  );
}
