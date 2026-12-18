// The block to focus once the view for the new focus mounts (after a zoom in or out). Module
// scope because the icicle remounts per focus (`key`), so its refs and state start
// over. Written only from event handlers, read from a ref callback.
let pendingFocus: string | null = null;

export function requestFocus(id: string): void {
  pendingFocus = id;
}

/** Drops an unconsumed request: the zoom landed where no layout was drawn to take it. */
export function clearFocusRequest(): void {
  pendingFocus = null;
}

/**
 * True once: for the block whose absolute id was requested, or for the first block (`ids[0]`) when
 * the requested block is not drawn in this layout (grouped or too small), so focus never drops to
 * the page.
 */
export function takeFocus(id: string, ids: readonly string[]): boolean {
  if (pendingFocus === null) return false;
  if (pendingFocus !== id && (id !== ids[0] || ids.includes(pendingFocus))) return false;
  pendingFocus = null;
  return true;
}
