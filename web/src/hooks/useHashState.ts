import { useSyncExternalStore } from 'react';
import { formatHash, parseHash } from '@/lib/hash';
import type { Route } from '@/lib/hash';

function subscribe(onChange: () => void): () => void {
  window.addEventListener('hashchange', onChange);
  return () => window.removeEventListener('hashchange', onChange);
}

function getHash(): string {
  return window.location.hash;
}

/** The raw hash right now, for an async handler checking the user has not moved on. */
export function currentHash(): string {
  return getHash();
}

/** Sets a ready-made hash (e.g. from `exploreHash`); it pushes a history entry. */
export function goToHash(hash: string): void {
  window.location.hash = hash;
}

/** Sets the hash; it pushes a history entry, so back/forward restore it. */
export function navigate(route: Route): void {
  goToHash(formatHash(route));
}

/** The parsed URL hash, the single source of navigation state. */
export function useHashState(): [Route, (route: Route) => void] {
  const hash = useSyncExternalStore(subscribe, getHash);
  return [parseHash(hash), navigate];
}
