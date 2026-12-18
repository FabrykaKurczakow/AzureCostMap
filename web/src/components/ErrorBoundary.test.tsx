import { act, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ErrorBoundary } from '@/components/ErrorBoundary';
import { renderApp, stubFetch } from '@/test/renderApp';
import TREE from '@/test/fixtures/tree.json';
import TREND from '@/test/fixtures/trend.json';

// The Overview view is swapped for one that throws on demand.
const crash = vi.hoisted(() => ({ on: false }));
vi.mock('@/views/overview/OverviewView', () => ({
  OverviewView: (): React.JSX.Element => {
    if (crash.on) throw new Error('overview exploded');
    return <p>overview ok</p>;
  },
}));

function Thrower(): React.JSX.Element {
  throw new Error('boom');
}

/** The explorer's default view has drawn (the Explore tab's first visit). */
const icicle = (): Promise<HTMLElement> => screen.findByRole('group', { name: /^Icicle of/ });

let consoleError: ReturnType<typeof vi.spyOn>;
beforeEach(() => {
  crash.on = false;
  // React also reports caught errors on console.error; keep the test output clean.
  consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined);
  stubFetch((url) => (url.startsWith('/api/trend') ? TREND : TREE));
});
afterEach(() => {
  vi.restoreAllMocks();
});

describe('ErrorBoundary', () => {
  it('shows the fallback with a Reload button and logs the error and component stack', () => {
    render(
      <ErrorBoundary>
        <Thrower />
      </ErrorBoundary>,
    );
    expect(screen.getByRole('alert')).toHaveTextContent('Something went wrong in this view');
    expect(screen.getByRole('button', { name: 'Reload' })).toBeInTheDocument();
    expect(consoleError).toHaveBeenCalledWith(
      'Render error in view:',
      expect.objectContaining({ message: 'boom' }),
      expect.stringContaining('Thrower'),
    );
  });

  it('moves focus to the fallback, so it does not fall to <body>', () => {
    render(
      <ErrorBoundary>
        <Thrower />
      </ErrorBoundary>,
    );
    const alert = screen.getByRole('alert');
    expect(alert).toHaveAttribute('tabindex', '-1');
    expect(document.activeElement).toBe(alert);
  });

  it('renders its children when nothing throws', () => {
    render(
      <ErrorBoundary>
        <p>fine</p>
      </ErrorBoundary>,
    );
    expect(screen.getByText('fine')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).toBeNull();
  });
});

describe('ErrorBoundary in the app shell', () => {
  it('a view crash keeps the header and tabs usable; switching tab clears the fallback', async () => {
    crash.on = true;
    renderApp('#/overview');
    expect(await screen.findByRole('alert')).toHaveTextContent('Something went wrong in this view');
    expect(screen.getByRole('heading', { name: 'AzureCostMap' })).toBeInTheDocument();
    crash.on = false;
    await userEvent.click(screen.getByRole('tab', { name: 'Explore' }));
    await waitFor(() => expect(screen.queryByRole('alert')).toBeNull());
    expect(await icicle()).toBeInTheDocument();
    await userEvent.click(screen.getByRole('tab', { name: 'Overview' }));
    expect(await screen.findByText('overview ok')).toBeInTheDocument();
  });

  it('a view that keeps crashing does not take the next tab down; returning shows the fallback again', async () => {
    crash.on = true;
    renderApp('#/overview');
    expect(await screen.findByRole('alert')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('tab', { name: 'Explore' }));
    expect(await icicle()).toBeInTheDocument();
    expect(screen.queryByRole('alert')).toBeNull();
    await userEvent.click(screen.getByRole('tab', { name: 'Overview' }));
    expect(await screen.findByRole('alert')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('tab', { name: 'Explore' }));
    expect(await icicle()).toBeInTheDocument();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('a hash change inside the crashed tab (e.g. Back) also resets the boundary', async () => {
    crash.on = true;
    renderApp('#/overview');
    expect(await screen.findByRole('alert')).toBeInTheDocument();
    crash.on = false;
    act(() => {
      window.location.hash = '#/overview/again';
      window.dispatchEvent(new HashChangeEvent('hashchange'));
    });
    expect(await screen.findByText('overview ok')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('a crash in a hidden, visited panel replaces every panel; a tab switch recovers', async () => {
    renderApp('#/overview');
    await screen.findByText('overview ok');
    crash.on = true;
    // Leaving Overview re-renders its (now hidden) view, which throws.
    await userEvent.click(screen.getByRole('tab', { name: 'Explore' }));
    expect(await screen.findByRole('alert')).toBeInTheDocument();
    expect(screen.queryByRole('group', { name: /^Icicle of/ })).toBeNull();
    crash.on = false;
    await userEvent.click(screen.getByRole('tab', { name: 'Overview' }));
    expect(await screen.findByText('overview ok')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('without an error, a tab round trip keeps a panel’s state (no remount)', async () => {
    renderApp('#/explore/list/2026-11');
    await screen.findByText(/^Root total/);
    await userEvent.click(screen.getByRole('button', { name: 'Expand all' }));
    const expanded = screen.getAllByRole('button', { expanded: true }).length;
    expect(expanded).toBeGreaterThan(1);
    await userEvent.click(screen.getByRole('tab', { name: 'Overview' }));
    await screen.findByText('overview ok');
    await userEvent.click(screen.getByRole('tab', { name: 'Explore' }));
    expect(screen.getAllByRole('button', { expanded: true })).toHaveLength(expanded);
  });
});
