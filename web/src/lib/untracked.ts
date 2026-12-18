// Spend not on a current resource. Go classifies (`model.ClassifyUntracked`) and
// sends `untracked` on tree resource nodes (handler.go treeJSON); this only words it.

// A Map, not an object literal: an object would answer "toString" from its prototype.
const LABELS = new Map([
  ['deleted', 'Deleted (was in inventory)'],
  ['bill-only', 'Seen only in the bill'],
  ['purchase', 'Purchase (not a resource)'],
]);

/** The words for a resource's `untracked` class; undefined for a current resource or an unknown value. */
export function untrackedLabel(untracked: string | undefined): string | undefined {
  return untracked === undefined ? undefined : LABELS.get(untracked);
}
