import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { TreeRow } from '@/components/TreeRow';

describe('TreeRow', () => {
  it('a title override replaces the label tooltip of that row only', () => {
    render(
      <TreeRow
        node={{ name: 'Sub A', amount: 3, children: [{ name: 'rg', amount: 3 }] }}
        currency="EUR"
        depth={0}
        expanded={new Set(['Sub A'])}
        onToggle={() => undefined}
        title="00000000-0000-0000-0000-000000000001"
      />,
    );
    expect(screen.getByText('Sub A')).toHaveAttribute(
      'title',
      '00000000-0000-0000-0000-000000000001',
    );
    expect(screen.getByText('rg')).toHaveAttribute('title', 'rg');
  });

  it('an untracked resource carries its label as a chip; a current one has none', () => {
    render(
      <TreeRow
        node={{
          name: 'T',
          amount: 3,
          children: [
            { name: 'gone', level: 'resource', id: '/x/gone', amount: 2, untracked: 'bill-only' },
            { name: 'live', level: 'resource', id: '/x/live', amount: 1 },
          ],
        }}
        currency="EUR"
        depth={0}
        expanded={new Set(['T'])}
        onToggle={() => undefined}
      />,
    );
    const chips = [...document.querySelectorAll('.lvl')].map((e) => e.textContent);
    expect(chips).toEqual(['Seen only in the bill']);
    expect(screen.getByText('Seen only in the bill').closest('.name')).toHaveTextContent('gone');
  });

  it('no Explore link without exploreHref (the Optimization rollup)', () => {
    render(
      <TreeRow
        node={{ name: 'Sub A', amount: 3, children: [{ name: 'rg', amount: 3 }] }}
        currency="EUR"
        depth={0}
        expanded={new Set(['Sub A'])}
        onToggle={() => undefined}
      />,
    );
    expect(screen.queryByRole('link')).toBeNull();
  });

  it('amounts are formatted in the currency it is given, children included', () => {
    render(
      <TreeRow
        node={{ name: 'Sub A', amount: 1234.5, children: [{ name: 'rg', amount: 1234.5 }] }}
        currency="PLN"
        depth={0}
        expanded={new Set(['Sub A'])}
        onToggle={() => undefined}
      />,
    );
    const amounts = [...document.querySelectorAll('.amount')].map((e) => e.textContent);
    expect(amounts).toEqual(['PLN 1,234.50', 'PLN 1,234.50']);
  });

  it('the path passed down is the explorer key per level (id, else name)', () => {
    const paths: string[][] = [];
    render(
      <TreeRow
        node={{
          name: 'T',
          amount: 3,
          children: [{ name: 'env', amount: 3, children: [{ name: 'r', id: '/x/r', amount: 3 }] }],
        }}
        currency="EUR"
        depth={0}
        expanded={new Set(['T', 'T\u001fenv'])}
        onToggle={() => undefined}
        exploreHref={(p) => {
          paths.push(p);
          return '#/explore';
        }}
      />,
    );
    expect(paths).toEqual([[], ['env'], ['env', '/x/r']]);
  });
});
