import { describe, expect, it } from 'vitest';
import { untrackedLabel } from '@/lib/untracked';

describe('untrackedLabel', () => {
  it('words each class Go sends', () => {
    expect(untrackedLabel('deleted')).toBe('Deleted (was in inventory)');
    expect(untrackedLabel('bill-only')).toBe('Seen only in the bill');
    expect(untrackedLabel('purchase')).toBe('Purchase (not a resource)');
  });

  it('a current resource (field absent) or an unknown value has no label', () => {
    expect(untrackedLabel(undefined)).toBeUndefined();
    expect(untrackedLabel('')).toBeUndefined();
    expect(untrackedLabel('archived')).toBeUndefined();
    expect(untrackedLabel('toString')).toBeUndefined();
  });
});
