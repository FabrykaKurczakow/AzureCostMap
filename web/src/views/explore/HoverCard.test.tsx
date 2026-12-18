import { render } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { HoverCard } from '@/views/explore/HoverCard';

describe('HoverCard', () => {
  it('shows the untracked label under the name; none without a note', () => {
    const props = {
      name: 'gone',
      amount: 6,
      currency: 'EUR',
      pct: null,
      left: 0,
      top: 0,
      keyboard: false,
    };
    const { container, rerender } = render(
      <HoverCard {...props} note="Deleted (was in inventory)" />,
    );
    expect(container.textContent).toBe('goneDeleted (was in inventory)€6.00');
    rerender(<HoverCard {...props} />);
    expect(container.textContent).toBe('gone€6.00');
    rerender(<HoverCard {...props} currency="USD" />);
    expect(container.textContent).toBe('goneUS$6.00');
  });
});
