import { getJSON } from '@/services/apiClient';
import type { UtilisationEnvelope } from '@/types/api';

export const reservationService = {
  utilisation: (): Promise<UtilisationEnvelope> =>
    getJSON<UtilisationEnvelope>('/api/reservations/utilisation'),
};
