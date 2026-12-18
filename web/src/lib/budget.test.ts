import { describe, expect, it } from 'vitest';
import { budgetStatus } from '@/lib/budget';

describe('budgetStatus', () => {
  it('under the suggestion: on track for €X of €Y', () => {
    expect(budgetStatus(9300, 9900, 'EUR')).toBe('on track for €9,300.00 of €9,900.00');
  });

  it('exactly the suggestion is on track', () => {
    expect(budgetStatus(550, 550, 'EUR')).toBe('on track for €550.00 of €550.00');
  });

  it('over the suggestion: over by €Z', () => {
    expect(budgetStatus(1300, 1100, 'EUR')).toBe('over by €200.00');
  });

  it('over by less than a cent is on track, never "over by €0.00"', () => {
    expect(budgetStatus(100.004, 100, 'EUR')).toBe('on track for €100.00 of €100.00');
  });

  it('JPY compares whole yen: under one yen over is on track, never "over by ¥0"', () => {
    expect(budgetStatus(1000.4, 1000, 'JPY')).toBe('on track for JP¥1,000 of JP¥1,000');
    expect(budgetStatus(1250, 1000, 'JPY')).toBe('over by JP¥250');
  });

  it('formats in the billing currency it is given', () => {
    expect(budgetStatus(90, 100, 'USD')).toBe('on track for US$90.00 of US$100.00');
  });

  it('no estimate: an em dash, not zero', () => {
    expect(budgetStatus(undefined, 100, 'EUR')).toBe('—');
  });

  it('a zero estimate is a value', () => {
    expect(budgetStatus(0, 0, 'EUR')).toBe('on track for €0.00 of €0.00');
  });
});
