import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { toGeneric } from '@/lib/treeAdapter';
import { DetailPanel } from '@/views/explore/DetailPanel';

describe('DetailPanel', () => {
  it('an untracked resource shows an Inventory row; a current one none', () => {
    const gone = toGeneric({
      name: 'gone',
      level: 'resource',
      id: '/x/gone',
      amount: 6,
      type: 'microsoft.compute/disks',
      untracked: 'deleted',
      original_type: 'microsoft.compute/disks',
    });
    const { unmount } = render(<DetailPanel node={gone} currency="EUR" />);
    expect(screen.getByText('Inventory').nextElementSibling).toHaveTextContent(
      'Deleted (was in inventory)',
    );
    unmount();
    render(
      <DetailPanel
        node={toGeneric({ name: 'live', level: 'resource', amount: 1 })}
        currency="EUR"
      />,
    );
    expect(screen.queryByText('Inventory')).toBeNull();
  });

  it('the amount row is in the tree’s billing currency', () => {
    render(
      <DetailPanel
        node={toGeneric({ name: 'vm', level: 'resource', amount: 1234.5 })}
        currency="JPY"
      />,
    );
    expect(screen.getByText('Amount').nextElementSibling).toHaveTextContent('JP¥1,235');
  });
});
