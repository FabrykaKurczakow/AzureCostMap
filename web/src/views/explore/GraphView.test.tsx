import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { exploreHash } from '@/lib/exploreHash';
import { fmtMoney } from '@/lib/format';
import { byAmount } from '@/lib/graph';
import { costPathOf, resolveFocus, toGeneric } from '@/lib/treeAdapter';
import { MAX_D, MIN_D, nodeDiameter, shareStep } from '@/lib/graphCanvas';
import { notSynced } from '@/test/notSynced';
import { renderApp, stubFetch } from '@/test/renderApp';
import type { FakeResponse } from '@/test/renderApp';
import type { CanvasNode } from '@/lib/graphCanvas';
import type { GraphNode, GraphResponse, GraphRest, TreeNode } from '@/types/api';
import type { Node as FlowNode } from '@xyflow/react';
import RG from '@/test/fixtures/graph/graph-rg-of-vm.json';
import SUB from '@/test/fixtures/graph/graph-subscription.json';
import TENANT from '@/test/fixtures/graph/graph-tenant.json';
import VM from '@/test/fixtures/graph/graph-vm.json';
import TREE from '@/test/fixtures/graph/tree.json';
import TREND from '@/test/fixtures/trend.json';

// Against the joined graph fixtures (tenant → the <img> subscription → its RG (served at limit=1:
// the VM listed, its three disks cut into rest) → the VM).
const XSS = '<img src=x onerror=alert(1)>';
/** The fixtures' billing currency. */
const money = (v: number | null | undefined): string => fmtMoney(v ?? undefined, 'EUR');
const HOODS: Record<string, unknown> = {
  '': TENANT,
  [SUB.focus.id]: SUB,
  [RG.focus.id]: RG,
  [VM.focus.id]: VM,
};

// A pass-through React Flow: it records the nodes it is given and the pans GraphView asks for,
// and can hold `onInit` back until a test releases it.
const rf = vi.hoisted(() => ({
  nodes: [] as FlowNode<{ c: CanvasNode }>[],
  setCenter: vi.fn(),
  /** React Flow instances initialised so far, and per pan the instance (1-based) it went to. */
  inits: 0,
  panFrom: [] as number[],
  ready: false,
  hold: false,
  held: null as (() => void) | null,
}));
vi.mock('@xyflow/react', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@xyflow/react')>();
  const Real = actual.ReactFlow;
  const spied = (props: React.ComponentProps<typeof Real>): React.JSX.Element => {
    rf.nodes = (props.nodes ?? []) as typeof rf.nodes;
    const onInit = props.onInit;
    return (
      <Real
        {...props}
        onInit={(inst) => {
          let n = 0;
          const flow = {
            ...inst,
            setCenter: (...a: Parameters<typeof inst.setCenter>) => {
              rf.setCenter(...a);
              rf.panFrom.push(n);
              return inst.setCenter(...a);
            },
          };
          const go = (): void => {
            n = ++rf.inits;
            rf.ready = true;
            onInit?.(flow);
          };
          if (rf.hold) rf.held = go;
          else go();
        }}
      />
    );
  };
  return { ...actual, ReactFlow: spied };
});

/** Where GraphView centres a drawn node: the middle of its dot (nodeOrigin [0, 0.5]). */
function centreOf(name: string): [number, number] {
  const c = rf.nodes.find((n) => n.data.c.node?.name === name)?.data.c;
  if (!c) throw new Error(`not drawn: ${name}`);
  return [c.x + c.diameter / 2, c.y];
}
const lastPan = (): unknown[] | undefined => rf.setCenter.mock.lastCall?.slice(0, 2);

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-12-06T12:00:00Z'));
  rf.setCenter.mockClear();
  rf.inits = 0;
  rf.panFrom = [];
  rf.ready = false;
  rf.hold = false;
  rf.held = null;
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

function graphNode(url: string): string | undefined {
  if (!url.startsWith('/api/graph')) return undefined;
  return new URLSearchParams(url.slice(url.indexOf('?') + 1)).get('node') ?? '';
}

/** Trend + the fixtures by `node=` (the `limit` the RG fixture was served at is ignored). */
function respond(over: (node: string) => FakeResponse | undefined = () => undefined) {
  return (url: string): FakeResponse => {
    if (url.startsWith('/api/trend')) return TREND;
    const node = graphNode(url);
    if (node === undefined) return { status: 500, body: '{"error":"unexpected"}' };
    return over(node) ?? HOODS[node] ?? { status: 404, body: '{"error":"node not found"}' };
  };
}

function panel(): HTMLElement {
  const el = document.getElementById('panel-explore');
  if (!el) throw new Error('no explore panel');
  return el;
}
const live = (): HTMLElement => within(panel()).getByRole('status');
/** The transient region: expand, collapse, reveal, zoom and refusal notes. */
const announce = (): HTMLElement => within(panel()).getByTestId('explore-announce');
const heading = (): HTMLElement =>
  within(within(panel()).getByRole('complementary', { name: 'Details' })).getByRole('heading', {
    level: 2,
  });

function escapeRe(s: string): RegExp {
  return new RegExp(`^${s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')},`);
}
const item = (name: string): HTMLElement => screen.getByRole('treeitem', { name: escapeRe(name) });
const findItem = (name: string): Promise<HTMLElement> =>
  screen.findByRole('treeitem', { name: escapeRe(name) });
const TENANT_NAME = TENANT.focus.name;
const RG_NAME = RG.focus.name;

async function openGraph(over?: (node: string) => FakeResponse | undefined) {
  const fetch = stubFetch(respond(over));
  renderApp('#/explore/graph/2026-11');
  const tenant = await findItem(TENANT_NAME);
  return { fetch, tenant };
}

const graphUrls = (fetch: ReturnType<typeof stubFetch>): (string | undefined)[] =>
  fetch.mock.calls.map((c) => graphNode(String(c[0]))).filter((n) => n !== undefined);

describe('node graph outline', () => {
  it('lists the root neighbourhood: tenant expanded, subscriptions with EUR and kind', async () => {
    const { tenant, fetch } = await openGraph();
    expect(tenant).toHaveAttribute('aria-expanded', 'true');
    expect(tenant).toHaveAttribute('aria-level', '1');
    expect(screen.getByRole('tree', { name: 'Containment' })).toBeInTheDocument();
    const sub = item(XSS);
    expect(sub).toHaveAccessibleName(
      `${XSS}, ${money(SUB.focus.amount)}, subscription, 14 children`,
    );
    expect(sub).toHaveAttribute('aria-level', '2');
    expect(sub).toHaveAttribute('aria-expanded', 'false');
    expect(screen.getAllByRole('treeitem')).toHaveLength(1 + TENANT.nodes.length);
    // Untrusted name: literal text, never markup.
    expect(document.querySelector('img')).toBeNull();
    expect(graphUrls(fetch)).toEqual(['']);
    expect(heading()).toHaveTextContent(TENANT_NAME);
  });

  it('the tenant item EUR is the /api/tree root of the month', async () => {
    const { tenant } = await openGraph();
    expect(Math.abs(TENANT.focus.amount - TREE.amount)).toBeLessThan(0.01);
    expect(tenant).toHaveAccessibleName(new RegExp(`, ${money(TREE.amount).replace('.', '\\.')},`));
  });

  it('breadcrumb: the static "Containment" label, then the tenant down to the focus, with €', async () => {
    const { tenant } = await openGraph();
    const nav = within(panel()).getByRole('navigation', { name: 'Breadcrumb' });
    expect(
      within(nav)
        .getAllByRole('listitem')
        .map((l) => l.textContent),
    ).toEqual(['Containment', `${TENANT_NAME}${money(TENANT.focus.amount)}`]);
    // At the tenant, the tenant is the current crumb (not a link).
    expect(within(nav).queryByRole('link')).toBeNull();
    expect(within(nav).getByText(TENANT_NAME).closest('[aria-current="page"]')).not.toBeNull();
    expect(within(panel()).getByText('Esc · select parent')).toBeInTheDocument();
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    await findItem(RG_NAME);
    expect(breadcrumb()).toEqual(['Containment', TENANT_NAME, XSS]);
    expect(within(nav).getAllByRole('listitem')[2]).toHaveTextContent(
      `/${XSS}${money(SUB.focus.amount)}`,
    );
    expect(within(nav).getByRole('link', { name: TENANT_NAME })).toHaveAttribute(
      'href',
      '#/explore/graph/2026-11',
    );
  });

  it('arrow moves select (panel) and never touch the hash; Enter pushes one entry', async () => {
    const { tenant } = await openGraph();
    act(() => tenant.focus());
    const before = window.history.length;
    const hash = window.location.hash;
    await userEvent.keyboard('{ArrowDown}{ArrowDown}{ArrowDown}{ArrowUp}{ArrowUp}');
    expect(window.history.length).toBe(before);
    expect(window.location.hash).toBe(hash);
    expect(item(XSS)).toHaveFocus();
    expect(item(XSS)).toHaveAttribute('tabindex', '0');
    expect(tenant).toHaveAttribute('tabindex', '-1');
    expect(heading()).toHaveTextContent(XSS);

    await userEvent.keyboard('{Enter}');
    expect(window.location.hash).toBe(
      exploreHash({ view: 'graph', month: '2026-11', path: [SUB.focus.id] }),
    );
    expect(window.history.length).toBe(before + 1);
    expect(await findItem(RG_NAME)).toHaveAttribute('aria-level', '3');
    expect(announce()).toHaveTextContent(`${XSS} expanded, 14 children`);
    expect(item(XSS)).toHaveFocus();
  });

  it('→ expands then moves to the first child; ← moves to the parent then collapses', async () => {
    const { tenant } = await openGraph();
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}{ArrowRight}');
    const rg = await findItem(RG_NAME);
    expect(item(XSS)).toHaveAttribute('aria-expanded', 'true');
    expect(item(XSS)).toHaveFocus();
    await userEvent.keyboard('{ArrowRight}');
    expect(screen.getAllByRole('treeitem')[2]).toHaveFocus();
    await userEvent.keyboard('{ArrowLeft}');
    expect(item(XSS)).toHaveFocus();
    await userEvent.keyboard('{ArrowLeft}');
    expect(item(XSS)).toHaveAttribute('aria-expanded', 'false');
    expect(rg).not.toBeInTheDocument();
    expect(announce()).toHaveTextContent(`${XSS} collapsed`);
    await userEvent.keyboard('{ArrowLeft}');
    expect(tenant).toHaveFocus();
  });

  it('Home and End jump to the first and last item', async () => {
    const { tenant } = await openGraph();
    act(() => tenant.focus());
    await userEvent.keyboard('{End}');
    expect(screen.getAllByRole('treeitem').at(-1)).toHaveFocus();
    await userEvent.keyboard('{Home}');
    expect(tenant).toHaveFocus();
  });

  it('Space toggles like Enter', async () => {
    const { tenant } = await openGraph();
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}[Space]');
    expect(await findItem(RG_NAME)).toBeInTheDocument();
    await userEvent.keyboard('[Space]');
    expect(item(XSS)).toHaveAttribute('aria-expanded', 'false');
  });

  it('both live regions survive entering the graph; an expand never re-announces the title', async () => {
    stubFetch(respond());
    renderApp('#/explore/icicle/2026-11');
    const region = await within(panel()).findByRole('status');
    const transient = announce();
    await userEvent.click(within(panel()).getByRole('radio', { name: 'Graph' }));
    const tenant = await findItem(TENANT_NAME);
    expect(within(panel()).getAllByRole('status')).toHaveLength(1);
    expect(live()).toBe(region);
    expect(announce()).toBe(transient);
    expect(region).toHaveTextContent('Explore · Graph · 2026-11');
    const title = region.textContent;
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    await waitFor(() => expect(transient).toHaveTextContent(`${XSS} expanded, 14 children`));
    // The status line is untouched by the expand, so the title is not re-read.
    expect(region.textContent).toBe(title);
    expect(transient).not.toHaveTextContent('Explore');
    expect(transient).toHaveAttribute('aria-live', 'polite');
    expect(transient).toHaveClass('sr-only');
  });

  it('Esc collapses an expanded item, otherwise sets the parent hash', async () => {
    const { tenant } = await openGraph();
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    await findItem(RG_NAME);
    await userEvent.keyboard('{Escape}');
    expect(item(XSS)).toHaveAttribute('aria-expanded', 'false');
    expect(window.location.hash).toBe(
      exploreHash({ view: 'graph', month: '2026-11', path: [SUB.focus.id] }),
    );
    await userEvent.keyboard('{Escape}');
    expect(window.location.hash).toBe('#/explore/graph/2026-11');
    expect(tenant).toHaveFocus();
    expect(heading()).toHaveTextContent(TENANT_NAME);
  });

  it('a VM (a root) lists its reach; the RG shows rest and the disks cut into it', async () => {
    const { tenant } = await openGraph();
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    act(() => item(RG_NAME).focus());
    await userEvent.keyboard('{Enter}');
    const vm = await findItem(VM.focus.name);
    // Own € and the figure from the wire, not "3 attached disks".
    expect(vm).toHaveAccessibleName(
      `${VM.focus.name}, ${money(VM.focus.amount)} own, ${money(VM.focus.attachments.with_attachments_amount)} with attachments, resource`,
    );
    const rest = screen.getByRole('treeitem', { name: /^\+\d+ more · €[\d,.]+, not listed/ });
    expect(rest).not.toHaveAttribute('aria-expanded');
    expect(within(rest).getByRole('link', { name: 'Open 2026-11 in List' })).toHaveAttribute(
      'href',
      '#/explore/list/2026-11',
    );
    // The three disks are in the RG's rest: shown outside it, as stubs "in <rg>".
    expect(
      screen.getByRole('treeitem', { name: /^os-app-01, .*, in RG-App$/ }),
    ).toBeInTheDocument();

    act(() => vm.focus());
    await userEvent.keyboard('{Enter}');
    const os = await screen.findByRole('treeitem', {
      // In the RG's rest, so not listed anywhere: it also reads "in <rg>".
      name: `os-app-01, ${money(9.85)}, attached disk, OS disk · ReadWrite, in RG-App`,
    });
    expect(os).toHaveAttribute('aria-level', '5');
    expect(os).not.toHaveAttribute('aria-expanded');
    expect(
      screen.getByRole('treeitem', {
        name: `nic-app-01, ${money(0)}, network interface, in RG-App`,
      }),
    ).toHaveAttribute('aria-level', '5');
    const details = within(panel()).getByRole('complementary', { name: 'Details' });
    expect(
      await within(details).findByRole('region', { name: 'Cost with attachments' }),
    ).toBeInTheDocument();
    expect(details).toHaveTextContent('data-app-01');
    expect(details).toHaveTextContent('LUN 0 · caching None');
    expect(details).toHaveTextContent('Typemicrosoft.compute/virtualmachines');
    expect(details).toHaveTextContent('SKUStandard_D2s_v5');
    expect(details).toHaveTextContent('ParentRG-App');
    expect(details).toHaveTextContent('Selected · resource');
    expect(details).toHaveTextContent(`${VM.focus.name}${money(VM.focus.amount)}`);

    act(() => rest.focus());
    expect(heading()).toHaveTextContent(/^\+\d+ more · €/);
    await userEvent.keyboard('{Enter}');
    expect(window.location.hash).toBe('#/explore/list/2026-11');
  });

  it('an expansion in flight reads "loading…"; a failure reads "failed — retry" and retries', async () => {
    let fail = true;
    let answer: (r: Response) => void = () => undefined;
    const ok = respond();
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string) =>
        graphNode(url) === SUB.focus.id && fail
          ? new Promise<Response>((resolve) => (answer = resolve))
          : Promise.resolve(new Response(JSON.stringify(ok(url)))),
      ),
    );
    renderApp('#/explore/graph/2026-11');
    const tenant = await findItem(TENANT_NAME);
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    expect(item(XSS)).toHaveAccessibleName(/— loading…$/);
    act(() => answer(new Response('{"error":"node not found"}', { status: 404 })));
    await waitFor(() => expect(item(XSS)).toHaveAccessibleName(/— failed — retry$/));
    // The rest of the outline stays.
    expect(screen.getAllByRole('treeitem')).toHaveLength(1 + TENANT.nodes.length);
    fail = false;
    await userEvent.keyboard('{Enter}');
    expect(await findItem(RG_NAME)).toBeInTheDocument();
    expect(item(XSS)).toHaveAttribute('aria-expanded', 'true');
  });

  it('focus moves to the nearest remaining ancestor when its item is removed', async () => {
    const { tenant } = await openGraph();
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    const rg = await findItem(RG_NAME);
    act(() => rg.focus());
    // A collapse that does not move focus (as a canvas click does).
    fireEvent.click(item(XSS));
    expect(rg).not.toBeInTheDocument();
    expect(item(XSS)).toHaveFocus();
    expect(heading()).toHaveTextContent(XSS);
  });
});

// The React Flow canvas, mirroring the outline (jsdom mocks in src/test/setup.ts).
const canvasEl = (): HTMLElement => screen.getByRole('group', { name: 'Graph canvas' });
const findNode = (name: string): Promise<HTMLElement> =>
  within(canvasEl()).findByRole('group', { name: escapeRe(name) });
const queryNode = (name: string): HTMLElement | null =>
  within(canvasEl()).queryByRole('group', { name: escapeRe(name) });
const dot = (node: HTMLElement): HTMLElement => {
  const el = node.querySelector<HTMLElement>('.gnode-dot');
  if (!el) throw new Error('no dot');
  return el;
};
const LONG = TENANT.nodes.reduce((a, b) => (b.name.length > a.name.length ? b : a));

describe('node graph canvas', () => {
  it('draws the root neighbourhood: size and colour from EUR and share of parent', async () => {
    await openGraph();
    const tenant = await findNode(TENANT_NAME);
    expect(tenant).toHaveAccessibleName(`${TENANT_NAME}, ${money(TENANT.focus.amount)}`);
    expect(dot(tenant)).toHaveClass('amber-5');
    expect(dot(tenant).style.width).toBe(`${MAX_D}px`);
    const sub = await findNode(XSS);
    expect(dot(sub)).toHaveClass(`amber-${shareStep(SUB.focus.amount, TENANT.focus.amount)}`);
    expect(parseFloat(dot(sub).style.width)).toBeCloseTo(
      nodeDiameter(SUB.focus.amount, TENANT.focus.amount),
    );
    // €0: the hatched neutral step, still drawn at the 10 px minimum, EUR as text.
    const zero = TENANT.nodes.find((n) => n.amount <= 0);
    expect(zero).toBeDefined();
    const z = await findNode(zero?.name ?? '');
    expect(dot(z)).toHaveClass('zero');
    expect(dot(z).style.width).toBe(`${MIN_D}px`);
    expect(z).toHaveTextContent(money(0));
    // Untrusted name: literal text on the node, never markup.
    expect(within(sub).getByText(XSS).tagName).toBe('BDI');
    expect(document.querySelector('img')).toBeNull();
    expect(
      within(panel()).getByText('Colour = share of parent cost · size = √cost'),
    ).toBeInTheDocument();
    // Nodes are not focusable (the outline is the only keyboard path); attribution stays.
    expect(tenant).not.toHaveAttribute('tabindex');
    expect(sub).not.toHaveAttribute('tabindex');
    expect(
      within(canvasEl()).getByRole('link', { name: 'React Flow attribution' }),
    ).toBeInTheDocument();
  });

  it('the long unicode name keeps its full accessible name in the outline and on the node', async () => {
    await openGraph();
    const node = await findNode(LONG.name);
    expect(node).toHaveAccessibleName(`${LONG.name}, ${money(LONG.amount)}`);
    expect(within(node).getByText(LONG.name).tagName).toBe('BDI');
    const outline = item(LONG.name);
    expect(outline).toHaveAccessibleName(escapeRe(LONG.name));
    expect(within(outline).getByText(LONG.name).tagName).toBe('BDI');
  });

  it('a canvas click selects and expands in both; the outline expanding draws on the canvas', async () => {
    const { tenant } = await openGraph();
    const before = window.history.length;
    // Canvas clicks use fireEvent: user-event's mousedown has `view: null`, which d3-zoom's
    // pan handler dereferences in jsdom (a real browser always sets it).
    fireEvent.click(await findNode(XSS));
    expect(item(XSS)).toHaveAttribute('aria-expanded', 'true');
    // The selection settles once the hash push's `hashchange` is delivered.
    await waitFor(() => expect(heading()).toHaveTextContent(XSS));
    expect(window.location.hash).toBe(
      exploreHash({ view: 'graph', month: '2026-11', path: [SUB.focus.id] }),
    );
    expect(window.history.length).toBe(before + 1);
    expect(await findItem(RG_NAME)).toBeInTheDocument();
    expect(await findNode(RG_NAME)).toBeInTheDocument();
    expect(announce()).toHaveTextContent(`${XSS} expanded, 14 children`);

    // Outline → canvas: Enter on the RG item draws its VM.
    act(() => item(RG_NAME).focus());
    await userEvent.keyboard('{Enter}');
    expect(await findNode(VM.focus.name)).toBeInTheDocument();
    // Selecting in the outline marks the node on the canvas.
    expect((await findNode(RG_NAME)).querySelector('.gnode')).toHaveClass('selected');

    // A second click collapses both.
    fireEvent.click(await findNode(XSS));
    expect(item(XSS)).toHaveAttribute('aria-expanded', 'false');
    await waitFor(() => expect(queryNode(RG_NAME)).toBeNull());
    expect(tenant).toBeInTheDocument();
  });

  it('rest is a pill that never expands; its action is the Cost link; stubs read "in <parent>"', async () => {
    const { tenant } = await openGraph();
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    act(() => item(RG_NAME).focus());
    await userEvent.keyboard('{Enter}');
    await findItem(VM.focus.name);
    const pill = await within(canvasEl()).findByRole('group', {
      name: /^\+\d+ more · €[\d,.]+, not listed in the graph$/,
    });
    expect(pill).toHaveTextContent(/items not listed in the graph/);
    const link = within(pill).getByRole('link', { name: 'Open 2026-11 in List' });
    expect(link).toHaveAttribute('href', '#/explore/list/2026-11');
    expect(link).toHaveAttribute('tabindex', '-1');
    const hash = window.location.hash;
    const count = screen.getAllByRole('treeitem').length;
    fireEvent.click(within(pill).getByText(/^\+\d+ more/));
    expect(window.location.hash).toBe(hash);
    expect(screen.getAllByRole('treeitem')).toHaveLength(count);
    expect(heading()).toHaveTextContent(/^\+\d+ more · €/);

    // The disks cut into the RG's rest: dashed, "in RG-App".
    const stub = await within(canvasEl()).findByRole('group', {
      name: /^os-app-01, .*, in RG-App$/,
    });
    expect(dot(stub)).toHaveClass('stub');
    expect(stub).toHaveTextContent('in RG-App');
  });

  it('ATTACHES_DISK edges are drawn only for an expanded VM, labelled LUN / OS disk', async () => {
    const { tenant } = await openGraph();
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    act(() => item(RG_NAME).focus());
    await userEvent.keyboard('{Enter}');
    await findNode(VM.focus.name);
    expect(within(canvasEl()).queryByRole('img', { name: /OS disk/ })).toBeNull();
    fireEvent.click(await findNode(VM.focus.name));
    // The tidy layout re-centres the VM on its disks once they load: a moved node is a new React
    // Flow object, re-measured, and its edges mount again meanwhile. Wait for the settled edges.
    await waitFor(() => {
      expect(
        within(canvasEl()).getByRole('img', { name: 'OS disk · ReadWrite' }),
      ).toBeInTheDocument();
      expect(within(canvasEl()).getByRole('img', { name: 'LUN 0 · None' })).toBeInTheDocument();
    });
    // The disks the RG holds in its rest sit in the VM's column: each edge is a left arc with its
    // label at its own apex, so no two labels share a spot (at least 11 px apart vertically).
    const arcLabels = (): { text: string | null; x: number; y: number }[] =>
      [...canvasEl().querySelectorAll('.arc-label')].map((l) => ({
        text: l.textContent,
        x: Number(l.getAttribute('x')),
        y: Number(l.getAttribute('y')),
      }));
    await waitFor(() =>
      expect(arcLabels().map((l) => l.text)).toEqual(
        expect.arrayContaining(['OS disk · ReadWrite', 'LUN 0 · None']),
      ),
    );
    const labels = arcLabels();
    // Clamped arcs share an x; every pair stays apart by y.
    for (const a of labels)
      for (const b of labels) if (a !== b) expect(Math.abs(a.y - b.y)).toBeGreaterThanOrEqual(11);
  });

  it('an expansion in flight shows a spinner ring; a failure a "failed — retry" chip', async () => {
    let answer: (r: Response) => void = () => undefined;
    const ok = respond();
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string) =>
        graphNode(url) === SUB.focus.id
          ? new Promise<Response>((resolve) => (answer = resolve))
          : Promise.resolve(new Response(JSON.stringify(ok(url)))),
      ),
    );
    renderApp('#/explore/graph/2026-11');
    await findItem(TENANT_NAME);
    fireEvent.click(await findNode(XSS));
    await waitFor(() => expect(dot(canvasNodeNow(XSS))).toHaveClass('loading'));
    act(() => answer(new Response('{"error":"node not found"}', { status: 404 })));
    await waitFor(() => expect(canvasNodeNow(XSS)).toHaveTextContent('failed — retry'));
    expect(dot(canvasNodeNow(XSS))).not.toHaveClass('loading');
    // The rest of the graph stays.
    expect(queryNode(TENANT_NAME)).not.toBeNull();
  });

  it('a canvas collapse hands outline focus to the nearest remaining ancestor', async () => {
    const { tenant } = await openGraph();
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    const rg = await findItem(RG_NAME);
    act(() => rg.focus());
    fireEvent.click(await findNode(XSS));
    expect(rg).not.toBeInTheDocument();
    expect(item(XSS)).toHaveFocus();
  });
});

function canvasNodeNow(name: string): HTMLElement {
  const n = queryNode(name);
  if (!n) throw new Error(`no node ${name}`);
  return n;
}

// Top 10 + chip, collapse siblings, the 400-node budget. The subscription fixture lists
// 14 children (12 RGs + 2 synthetic owners, no rest): it opens as the top 10 + "11–14 · 4 more
// loaded · €X · show".
const CHIP = /^11–14 · 4 more loaded · €[\d,.]+ · show$/;
const chipItem = (): HTMLElement => screen.getByRole('treeitem', { name: CHIP });
const rgItems = (): HTMLElement[] =>
  screen.getAllByRole('treeitem').filter((i) => i.getAttribute('aria-level') === '3');
const budget = (): HTMLElement => within(panel()).getByText(/^\d+ \/ 400 nodes$/);

async function openSub(over?: (node: string) => FakeResponse | undefined) {
  const opened = await openGraph(over);
  act(() => opened.tenant.focus());
  await userEvent.keyboard('{ArrowDown}{Enter}');
  return opened;
}

/**
 * The subscription response with `n` listed RGs, cloned from the fixture's (placeholders).
 * For budget tests only: `focus.amount` is not adjusted, so it does not conserve.
 */
function bigSub(n: number) {
  const nodes = Array.from({ length: n }, (_, i) => {
    const src = SUB.nodes[i % SUB.nodes.length] ?? SUB.nodes[0];
    return { ...src, id: `${src?.id ?? ''}-c${i}`, name: `${src?.name ?? ''}-c${i}` };
  });
  return { ...SUB, nodes, edges: [] };
}

describe('node graph top 10, collapse siblings, budget', () => {
  it('an expansion shows the top 10, then the chip; Enter reveals the rest without a fetch', async () => {
    const { fetch } = await openSub();
    await findItem(RG_NAME);
    expect(rgItems()).toHaveLength(10 + 1);
    const chip = chipItem();
    expect(chip).not.toHaveAttribute('aria-expanded');
    expect(rgItems().at(-1)).toBe(chip);
    expect(budget()).toHaveTextContent(`${1 + 6 + 10 + 1} / 400 nodes`);
    // The same chip on the canvas.
    expect(await within(canvasEl()).findByRole('group', { name: CHIP })).toBeInTheDocument();
    // The label backplate relies on the edge layer coming before the node layer.
    const edgesEl = canvasEl().querySelector('.react-flow__edges');
    const nodesEl = canvasEl().querySelector('.react-flow__nodes');
    expect(nodesEl && edgesEl?.compareDocumentPosition(nodesEl)).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING,
    );
    const calls = graphUrls(fetch).length;
    const hash = window.location.hash;

    act(() => chip.focus());
    expect(heading()).toHaveTextContent(CHIP);
    await userEvent.keyboard('{Enter}');
    expect(rgItems()).toHaveLength(14);
    expect(screen.queryByRole('treeitem', { name: CHIP })).toBeNull();
    expect(graphUrls(fetch)).toHaveLength(calls);
    expect(window.location.hash).toBe(hash);
    expect(announce()).toHaveTextContent(`Showing 4 more in ${XSS}, 11–14`);
    // Focus lands on the 11th child, which the chip revealed.
    expect(rgItems()[10]).toHaveFocus();
    expect(budget()).toHaveTextContent(`${1 + 6 + 14} / 400 nodes`);
  });

  it('Space on the chip reveals too; a canvas click on the chip reveals', async () => {
    await openSub();
    await findItem(RG_NAME);
    act(() => chipItem().focus());
    await userEvent.keyboard('[Space]');
    expect(rgItems()).toHaveLength(14);

    // Collapse and re-expand: the top 10 again (the reveal is cleared), then reveal by canvas.
    act(() => item(XSS).focus());
    await userEvent.keyboard('{ArrowLeft}{ArrowRight}');
    expect(rgItems()).toHaveLength(11);
    fireEvent.click(await within(canvasEl()).findByRole('group', { name: CHIP }));
    expect(rgItems()).toHaveLength(14);
  });

  it('collapse siblings (default on): expanding an RG collapses the other expanded RG, announced', async () => {
    const other = SUB.nodes.find((n) => n.name === 'rg-shared');
    if (!other) throw new Error('no rg-shared');
    const hood = {
      ...RG,
      focus: { ...other, attachments: null },
      nodes: [],
      edges: [],
      rest: null,
    };
    await openSub((node) => (node === other.id ? hood : undefined));
    expect(
      within(panel()).getByRole('checkbox', { name: 'Collapse siblings on expand' }),
    ).toBeChecked();
    act(() => item(RG_NAME).focus());
    await userEvent.keyboard('{Enter}');
    await findItem(VM.focus.name);
    act(() => item('rg-shared').focus());
    await userEvent.keyboard('{Enter}');
    expect(item('rg-shared')).toHaveAttribute('aria-expanded', 'true');
    expect(item(RG_NAME)).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByRole('treeitem', { name: escapeRe(VM.focus.name) })).toBeNull();
    expect(announce()).toHaveTextContent(
      `rg-shared expanded, ${other.child_count} children. Collapsed 1 other resource group`,
    );
  });

  it('collapse siblings off: both RGs stay expanded, nothing is collapsed', async () => {
    const other = SUB.nodes.find((n) => n.name === 'rg-shared');
    if (!other) throw new Error('no rg-shared');
    const hood = {
      ...RG,
      focus: { ...other, attachments: null },
      nodes: [],
      edges: [],
      rest: null,
    };
    await openSub((node) => (node === other.id ? hood : undefined));
    await userEvent.click(
      within(panel()).getByRole('checkbox', { name: 'Collapse siblings on expand' }),
    );
    act(() => item(RG_NAME).focus());
    await userEvent.keyboard('{Enter}');
    await findItem(VM.focus.name);
    act(() => item('rg-shared').focus());
    await userEvent.keyboard('{Enter}');
    expect(item('rg-shared')).toHaveAttribute('aria-expanded', 'true');
    expect(item(RG_NAME)).toHaveAttribute('aria-expanded', 'true');
    expect(announce()).toHaveTextContent('rg-shared expanded');
    expect(announce()).not.toHaveTextContent(/Collapsed/);
  });

  it('budget: a chip reveal that would exceed 400 drawn nodes is refused and announced', async () => {
    const big = bigSub(395);
    await openSub((node) => (node === SUB.focus.id ? big : undefined));
    const chip = await screen.findByRole('treeitem', { name: /^11–395 · 385 more loaded/ });
    act(() => chip.focus());
    await userEvent.keyboard('{Enter}');
    expect(announce()).toHaveTextContent(
      `Not shown: 385 more in ${XSS} would show ${1 + 6 + 395} nodes, over the 400-node budget`,
    );
    expect(rgItems()).toHaveLength(11);
    expect(chip).toHaveFocus();
  });

  it('budget: an expansion that would exceed it is refused and announced, with no fetch', async () => {
    const big = bigSub(393);
    const { fetch } = await openSub((node) => (node === SUB.focus.id ? big : undefined));
    const chip = await screen.findByRole('treeitem', { name: /^11–393 · 383 more loaded/ });
    act(() => chip.focus());
    await userEvent.keyboard('{Enter}');
    expect(budget()).toHaveTextContent(`${1 + 6 + 393} / 400 nodes`);
    const before = graphUrls(fetch).length;
    const hash = window.location.hash;
    const other = item('contoso-dev');
    const statusBefore = live().textContent;
    act(() => other.focus());
    await userEvent.keyboard('{Enter}');
    expect(other).toHaveAttribute('aria-expanded', 'false');
    expect(graphUrls(fetch)).toHaveLength(before);
    expect(window.location.hash).toBe(hash);
    const text = `Not expanded: contoso-dev would show up to ${1 + 6 + 393 + 2} nodes, over the 400-node budget. Collapse something first.`;
    expect(announce()).toHaveTextContent(text);
    // Sighted users see the refusal too, as plain (non-live) text; the
    // status line is untouched.
    const visible = within(panel()).getByText(text, { selector: 'p.note' });
    expect(visible).not.toHaveAttribute('aria-live');
    expect(visible).not.toHaveAttribute('role');
    expect(live().textContent).toBe(statusBefore);
  });

  it('budget: the visible refusal clears on the next announcement; expand notes stay hidden', async () => {
    const big = bigSub(395);
    await openSub((node) => (node === SUB.focus.id ? big : undefined));
    const chip = await screen.findByRole('treeitem', { name: /^11–395 · 385 more loaded/ });
    act(() => chip.focus());
    await userEvent.keyboard('{Enter}');
    expect(within(panel()).getByText(/^Not shown: 385 more/, { selector: 'p.note' })).toBeVisible();
    act(() => item(XSS).focus());
    await userEvent.keyboard('{Enter}');
    await waitFor(() => expect(announce()).toHaveTextContent(`${XSS} collapsed`));
    expect(within(panel()).queryByText(/^Not shown:/, { selector: 'p.note' })).toBeNull();
    expect(within(panel()).queryByText(/collapsed/, { selector: 'p.note' })).toBeNull();
  });
});

// Deep links, month change, view switching. Neighbourhoods with no fixture are built
// in memory from fixture records (placeholder names and ids only); ranks come from the fixtures.
const TENANT_ID = TENANT.focus.id;
const SUB_RGS = SUB.nodes.filter((n) => n.parent_id === SUB.focus.id && !n.stub).sort(byAmount);
/** A neighbourhood for `focus` with its ancestors, listing `nodes` (+ `rest`). */
function hood(
  focus: GraphNode,
  ancestors: string[],
  nodes: GraphNode[] = [],
  rest: GraphRest | null = null,
): GraphResponse {
  return {
    billing_currency: 'EUR',
    month: RG.month,
    focus: { ...focus, attachments: null },
    ancestors,
    nodes,
    edges: [],
    rest,
  };
}
/** Each crumb's name (the label, then the link or current crumb; not its €). */
const breadcrumb = (): (string | null)[] =>
  within(within(panel()).getByRole('navigation', { name: 'Breadcrumb' }))
    .getAllByRole('listitem')
    .map((l) => (l.querySelector('a, [aria-current]') ?? l).textContent);
const graphLink = (month: string, id: string): string =>
  exploreHash({ view: 'graph', month, path: [id] });
const escapeAmount = (amount: number): string => money(amount).replace(/[.]/g, '\\.');
const NOPE = 'resource:/subscriptions/none/resourcegroups/none/providers/x/y/nope';

describe('node graph deep links', () => {
  it('a deep link fetches the node, expands its ancestors and lands on it', async () => {
    const fetch = stubFetch(respond());
    renderApp(graphLink('2026-11', VM.focus.id));
    const vm = await findItem(VM.focus.name);
    expect(item(XSS)).toHaveAttribute('aria-expanded', 'true');
    expect(item(RG_NAME)).toHaveAttribute('aria-expanded', 'true');
    // The target itself is fetched, and opened (a link "fetches the node").
    await waitFor(() => expect(vm).toHaveAttribute('aria-expanded', 'true'));
    expect(vm).toHaveAttribute('tabindex', '0');
    expect(heading()).toHaveTextContent(VM.focus.name);
    expect(breadcrumb()).toEqual(['Containment', TENANT_NAME, XSS, RG_NAME, VM.focus.name]);
    expect(new Set(graphUrls(fetch))).toEqual(
      new Set(['', VM.focus.id, SUB.focus.id, RG.focus.id]),
    );
    // The hash holds only the focused node.
    expect(window.location.hash).toBe(graphLink('2026-11', VM.focus.id));
  });

  it('after a link, collapsing an ancestor keeps it collapsed', async () => {
    stubFetch(respond());
    renderApp(graphLink('2026-11', VM.focus.id));
    await findItem(VM.focus.name);
    act(() => item(XSS).focus());
    await userEvent.keyboard('{ArrowLeft}');
    expect(item(XSS)).toHaveAttribute('aria-expanded', 'false');
    await waitFor(() => expect(announce()).toHaveTextContent(`${XSS} collapsed`));
    expect(item(XSS)).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByRole('treeitem', { name: escapeRe(RG_NAME) })).toBeNull();
  });

  it('back to a link after the tenant re-opens it, though an ancestor was collapsed there', async () => {
    stubFetch(respond());
    renderApp(graphLink('2026-11', VM.focus.id));
    await findItem(VM.focus.name);
    await userEvent.click(within(panel()).getByRole('link', { name: TENANT_NAME }));
    await waitFor(() => expect(window.location.hash).toBe('#/explore/graph/2026-11'));
    act(() => item(XSS).focus());
    await userEvent.keyboard('{ArrowLeft}');
    expect(item(XSS)).toHaveAttribute('aria-expanded', 'false');
    act(() => window.history.back());
    await waitFor(() => expect(item(XSS)).toHaveAttribute('aria-expanded', 'true'));
    expect(await findItem(VM.focus.name)).toHaveAttribute('tabindex', '0');
  });

  it('a node in its parent’s rest is a pinned "shown via link" extra; conservation holds', async () => {
    const vmRec = SUB.nodes[0] ?? SUB.focus;
    const pinRec = {
      ...vmRec,
      ...VM.focus,
      id: `${VM.focus.id}-pin`,
      name: 'res-pin',
      amount: 0.5,
      child_count: 0,
      // A plain resource, not a root.
      meta: { ...VM.focus.meta, with_attachments_amount: null, attachments_as_of: null },
      attachments: null,
    };
    const pin = hood(pinRec, VM.ancestors);
    stubFetch(respond((node) => (node === pinRec.id ? pin : undefined)));
    renderApp(graphLink('2026-11', pinRec.id));
    const it0 = await findItem('res-pin');
    const rest = RG.rest ?? { count: 0, amount: 0 };
    expect(it0).toHaveAccessibleName(
      `res-pin, ${money(0.5)}, resource, shown via link · included in +${rest.count} more`,
    );
    // Placed after the rest pill, under the RG.
    const all = screen.getAllByRole('treeitem');
    const pill = screen.getByRole('treeitem', { name: /^\+\d+ more · €[\d,.]+, not listed/ });
    expect(all.indexOf(it0)).toBeGreaterThan(all.indexOf(pill));
    expect(heading()).toHaveTextContent('res-pin');
    // Its € stays inside rest: the pill still reads the server's rest, and the shown VM + rest
    // is the RG's amount (conservation with the pin is asserted in graph.test.ts).
    expect(pill).toHaveAccessibleName(
      `+${rest.count} more · ${money(rest.amount)}, not listed Open 2026-11 in List`,
    );
    const vmItem = item(VM.focus.name);
    expect(vmItem).toHaveAccessibleName(
      new RegExp(`^${VM.focus.name}, ${escapeAmount(VM.focus.amount)} own,`),
    );
    expect(Math.abs(VM.focus.amount + rest.amount - RG.focus.amount)).toBeLessThan(0.01);
    // On the canvas too, and counted in the budget: tenant + its 6 children + top 10 + chip + the
    // RG's VM, rest, 3 disks in rest and the pin.
    expect(
      await within(canvasEl()).findByRole('group', { name: /^res-pin, .*shown via link/ }),
    ).toBeInTheDocument();
    expect(budget()).toHaveTextContent(`${1 + 6 + 10 + 1 + 1 + 1 + 3 + 1} / 400 nodes`);
  });

  it('a target ranked 11–50 auto-reveals its parent’s chip', async () => {
    const ranked = SUB_RGS[10];
    if (!ranked) throw new Error('no rank-11 RG');
    const target = hood(ranked, SUB.ancestors.concat(SUB.focus.id));
    stubFetch(respond((node) => (node === ranked.id ? target : undefined)));
    renderApp(graphLink('2026-11', ranked.id));
    await findItem(ranked.name);
    await waitFor(() => expect(rgItems()).toHaveLength(14));
    expect(screen.queryByRole('treeitem', { name: CHIP })).toBeNull();
    expect(heading()).toHaveTextContent(ranked.name);
  });

  it('an ancestor ranked 11–50 auto-reveals its chip on the way to the target', async () => {
    const ranked = SUB_RGS[12];
    if (!ranked) throw new Error('no rank-13 RG');
    const leafRec = {
      ...VM.focus,
      id: `${ranked.id}/r-leaf`,
      name: 'r-leaf',
      parent_id: ranked.id,
      amount: 1,
      child_count: 0,
    };
    const rgHood = hood(ranked, [TENANT_ID, SUB.focus.id], [leafRec]);
    const leaf = hood(leafRec, [TENANT_ID, SUB.focus.id, ranked.id]);
    stubFetch(
      respond((node) => (node === ranked.id ? rgHood : node === leafRec.id ? leaf : undefined)),
    );
    renderApp(graphLink('2026-11', leafRec.id));
    expect(await findItem('r-leaf')).toHaveAttribute('tabindex', '0');
    expect(item(ranked.name)).toHaveAttribute('aria-expanded', 'true');
    expect(screen.queryByRole('treeitem', { name: CHIP })).toBeNull();
    expect(breadcrumb()).toEqual(['Containment', TENANT_NAME, XSS, ranked.name, 'r-leaf']);
  });

  it('an auto-reveal over the budget is refused, announced, and lands on the deepest drawn ancestor', async () => {
    const big = bigSub(395);
    const ranked = big.nodes[20];
    const src = SUB_RGS[0];
    if (!ranked || !src) throw new Error('no clone');
    const target = hood({ ...src, ...ranked }, [TENANT_ID, SUB.focus.id]);
    stubFetch(
      respond((node) => (node === SUB.focus.id ? big : node === ranked.id ? target : undefined)),
    );
    renderApp(graphLink('2026-11', ranked.id));
    await waitFor(() =>
      expect(live()).toHaveTextContent(
        `Not shown: 385 more in ${XSS} would show ${1 + 6 + 395} nodes, over the 400-node budget; showing the deepest drawn ancestor`,
      ),
    );
    expect(rgItems()).toHaveLength(11);
    expect(screen.queryByRole('treeitem', { name: escapeRe(ranked.name) })).toBeNull();
    expect(heading()).toHaveTextContent(XSS);
    expect(item(XSS)).toHaveAttribute('tabindex', '0');
  });

  it('an unknown node id opens the tenant of the same month and says why', async () => {
    stubFetch(respond());
    renderApp(graphLink('2026-11', NOPE));
    const tenant = await findItem(TENANT_NAME);
    await waitFor(() =>
      expect(live()).toHaveTextContent('nope is not in 2026-11; showing the tenant'),
    );
    expect(tenant).toHaveAttribute('tabindex', '0');
    expect(heading()).toHaveTextContent(TENANT_NAME);
    expect(breadcrumb()).toEqual(['Containment', TENANT_NAME]);
    expect(screen.queryByText(/Failed to load/)).toBeNull();
  });

  it('a link’s reason stays with its hash: not repeated after an unsynced month or a return', async () => {
    stubFetch(respond());
    renderApp(graphLink('2026-11', NOPE));
    await waitFor(() =>
      expect(live()).toHaveTextContent('nope is not in 2026-11; showing the tenant'),
    );
    // 2025-01 falls back to 2026-11, the month the reason was made in.
    act(() => {
      window.location.hash = '#/explore/graph/2025-01';
    });
    await waitFor(() =>
      expect(live()).toHaveTextContent(
        '2025-01 is not synced; showing 2026-11 (newest complete month)',
      ),
    );
    expect(live()).not.toHaveTextContent(/nope/);
    act(() => {
      window.location.hash = '#/explore/graph/2026-11';
    });
    await waitFor(() => expect(live()).not.toHaveTextContent(/not synced/));
    expect(live()).not.toHaveTextContent(/nope/);
  });

  it('after a deep link, an unknown id says why and pans to the tenant; no note outlives its hash', async () => {
    stubFetch(respond());
    renderApp(graphLink('2026-11', VM.focus.id));
    const vm = await findItem(VM.focus.name);
    await waitFor(() => expect(vm).toHaveAttribute('aria-expanded', 'true'));
    await waitFor(() => expect(lastPan()).toEqual(centreOf(VM.focus.name)));
    const step = async (hash: string, text: string): Promise<void> => {
      act(() => {
        window.location.hash = hash;
      });
      await waitFor(() => expect(live()).toHaveTextContent(text));
    };
    await step(graphLink('2026-11', NOPE), 'nope is not in 2026-11; showing the tenant');
    expect(live()).not.toHaveTextContent(/expanded|collapsed/);
    expect(heading()).toHaveTextContent(TENANT_NAME);
    expect(item(TENANT_NAME)).toHaveAttribute('tabindex', '0');
    expect(lastPan()).toEqual(centreOf(TENANT_NAME));
    await step('#/explore/graph/2025-01', '2025-01 is not synced; showing 2026-11');
    expect(live()).not.toHaveTextContent(/nope|expanded|collapsed/);
    await step('#/explore/graph/2026-11', 'Explore · Graph · 2026-11');
    await waitFor(() => expect(live()).not.toHaveTextContent(/not synced/));
    expect(live()).not.toHaveTextContent(/nope|expanded|collapsed/);
  });

  it('a month absent from the trend opens the newest complete month’s tenant, with the reason', async () => {
    stubFetch(respond());
    renderApp(graphLink('2026-08', VM.focus.id));
    const tenant = await findItem(TENANT_NAME);
    expect(live()).toHaveTextContent(
      '2026-08 is not synced; showing 2026-11 (newest complete month)',
    );
    expect(heading()).toHaveTextContent(TENANT_NAME);
    expect(item(XSS)).toHaveAttribute('aria-expanded', 'false');
    expect(tenant).toHaveAttribute('aria-expanded', 'true');
  });

  it('a root "month not synced" 404 opens the newest complete month’s tenant, with the reason', async () => {
    stubFetch((url) => {
      const month = new URLSearchParams(url.slice(url.indexOf('?') + 1)).get('month');
      if (month === '2026-10' && graphNode(url) === '')
        return { status: 404, body: '{"error":"month not synced: 2026-10"}' };
      return respond()(url);
    });
    renderApp('#/explore/graph/2026-10');
    await findItem(TENANT_NAME);
    expect(live()).toHaveTextContent(
      '2026-10 is not synced; showing 2026-11 (newest complete month)',
    );
    expect(within(panel()).getByLabelText('Month')).toHaveValue('2026-11');
    expect(screen.queryByText(/Failed to load/)).toBeNull();
  });

  it('a deep link with a node, to a month whose root 404s, opens the newest month’s tenant', async () => {
    stubFetch((url) => {
      const month = new URLSearchParams(url.slice(url.indexOf('?') + 1)).get('month');
      if (month === '2026-10' && graphNode(url) === '')
        return { status: 404, body: '{"error":"month not synced: 2026-10"}' };
      return respond()(url);
    });
    renderApp(graphLink('2026-10', VM.focus.id));
    await findItem(TENANT_NAME);
    await waitFor(() =>
      expect(live()).toHaveTextContent(
        '2026-10 is not synced; showing 2026-11 (newest complete month)',
      ),
    );
    expect(within(panel()).getByLabelText('Month')).toHaveValue('2026-11');
    expect(heading()).toHaveTextContent(TENANT_NAME);
    expect(screen.queryByText(/Failed to load/)).toBeNull();
  });

  it('an unsynced month with no complete month synced shows the explorer’s no-complete-month state', async () => {
    const mtdOnly = { ...TREND, series: TREND.series.filter((s) => s.month === '2026-12') };
    stubFetch((url) => (url.startsWith('/api/trend') ? mtdOnly : respond()(url)));
    renderApp(graphLink('2026-08', VM.focus.id));
    expect(await within(panel()).findByText(/No complete month synced/)).toBeInTheDocument();
    expect(screen.queryByRole('tree')).toBeNull();
  });

  it('a repeated identical announcement still changes the live region', async () => {
    const big = bigSub(395);
    await openSub((node) => (node === SUB.focus.id ? big : undefined));
    const chip = await screen.findByRole('treeitem', { name: /^11–395 · 385 more loaded/ });
    act(() => chip.focus());
    await userEvent.keyboard('{Enter}');
    const first = announce().textContent;
    await userEvent.keyboard('{Enter}');
    const second = announce().textContent;
    expect(second).not.toBe(first);
    expect(second?.replace('​', '')).toBe(first?.replace('​', ''));
  });
});

describe('node graph month change', () => {
  it('keeps expanded ids, drops a 404 id and a focus failing the resource filter; the focus falls back', async () => {
    const other = SUB.nodes.find((n) => n.name === 'rg-shared');
    if (!other) throw new Error('no rg-shared');
    const otherHood = hood(other, [TENANT_ID, SUB.focus.id]);
    // 2026-10: rg-shared does not exist; the VM is €0 cost-only (it fails the resource filter), so its RG lists no VM.
    const vmOct = {
      ...VM,
      focus: { ...VM.focus, amount: 0, meta: { ...VM.focus.meta, type: 'cost-only' } },
    };
    const rgOct = { ...RG, nodes: RG.nodes.filter((n) => n.id !== VM.focus.id) };
    stubFetch((url) => {
      const month = new URLSearchParams(url.slice(url.indexOf('?') + 1)).get('month');
      const node = graphNode(url);
      if (month === '2026-10') {
        if (node === other.id) return { status: 404, body: '{"error":"node not found"}' };
        if (node === VM.focus.id) return vmOct;
        if (node === RG.focus.id) return rgOct;
      }
      return respond((n) => (n === other.id ? otherHood : undefined))(url);
    });
    renderApp(graphLink('2026-11', VM.focus.id));
    await findItem(VM.focus.name);
    await userEvent.click(
      within(panel()).getByRole('checkbox', { name: 'Collapse siblings on expand' }),
    );
    fireEvent.click(item('rg-shared'));
    await waitFor(() => expect(item('rg-shared')).toHaveAttribute('aria-expanded', 'true'));
    // Back on the VM link, then change month: the hash keeps the VM as the focus.
    act(() => window.history.back());
    await waitFor(() => expect(window.location.hash).toBe(graphLink('2026-11', VM.focus.id)));

    await userEvent.selectOptions(within(panel()).getByLabelText('Month'), '2026-10');
    expect(window.location.hash).toBe(graphLink('2026-10', VM.focus.id));
    await waitFor(() =>
      expect(live()).toHaveTextContent(
        `${VM.focus.name} has no cost in 2026-10 and is not live inventory; showing its nearest loaded ancestor`,
      ),
    );
    // Kept by id: the subscription and the VM's RG stay expanded.
    expect(item(XSS)).toHaveAttribute('aria-expanded', 'true');
    expect(item(RG_NAME)).toHaveAttribute('aria-expanded', 'true');
    // Dropped: rg-shared (404) is closed, not "failed — retry".
    expect(item('rg-shared')).toHaveAttribute('aria-expanded', 'false');
    expect(item('rg-shared')).not.toHaveAccessibleName(/failed/);
    // The focus falls back to its nearest loaded ancestor.
    expect(screen.queryByRole('treeitem', { name: escapeRe(VM.focus.name) })).toBeNull();
    expect(heading()).toHaveTextContent(RG_NAME);
    expect(item(RG_NAME)).toHaveAttribute('tabindex', '0');

    // The drops really left the expanded set: back in 2026-11, the VM and rg-shared stay closed.
    await userEvent.selectOptions(within(panel()).getByLabelText('Month'), '2026-11');
    const vm = await findItem(VM.focus.name);
    expect(vm).toHaveAttribute('aria-expanded', 'false');
    expect(item('rg-shared')).toHaveAttribute('aria-expanded', 'false');
    expect(item(RG_NAME)).toHaveAttribute('aria-expanded', 'true');
  });
});

describe('view switching', () => {
  const VM_ARM = VM.focus.id.slice('resource:'.length);
  const vmPath = costPathOf(toGeneric(TREE), VM_ARM);
  const withTree = (url: string): FakeResponse =>
    url.startsWith('/api/tree') ? TREE : respond()(url);
  const radio = (name: string): HTMLElement => within(panel()).getByRole('radio', { name });

  it.each([
    ['the icicle', exploreHash({ view: 'icicle', month: '2026-11', path: vmPath })],
    [
      'icicle compare (B month)',
      exploreHash({ view: 'icicle', month: '2026-11', compare: '2026-10', path: vmPath }),
    ],
    ['the list (its focus path)', exploreHash({ view: 'list', month: '2026-11', path: vmPath })],
  ])('from %s with a resource selected, the graph opens on it', async (_, from) => {
    expect(vmPath.length).toBe(4);
    stubFetch(withTree);
    renderApp(from);
    await within(panel()).findByRole('navigation', { name: 'Breadcrumb' });
    await waitFor(() => expect(radio('Graph')).toBeEnabled());
    await userEvent.click(radio('Graph'));
    expect(window.location.hash).toBe(graphLink('2026-11', VM.focus.id));
    expect(await findItem(VM.focus.name)).toHaveAttribute('tabindex', '0');
    expect(item(RG_NAME)).toHaveAttribute('aria-expanded', 'true');
  });

  it.each(['icicle'] as const)(
    'a resource block selected (not zoomed) in the %s opens the graph on it',
    async (view) => {
      const name = resolveFocus(toGeneric(TREE), vmPath).chain.at(-1)?.name ?? '';
      stubFetch(withTree);
      renderApp(exploreHash({ view, month: '2026-11', path: vmPath.slice(0, 3) }));
      const blockEl = await within(panel()).findByRole('button', {
        name: new RegExp(`^${name}, `),
      });
      fireEvent.click(blockEl);
      await userEvent.click(radio('Graph'));
      expect(window.location.hash).toBe(graphLink('2026-11', VM.focus.id));
      expect(await findItem(VM.focus.name)).toHaveAttribute('tabindex', '0');
    },
  );

  it('graph → icicle uses the graph selection when it differs from the hash focus', async () => {
    stubFetch(withTree);
    renderApp(graphLink('2026-11', RG.focus.id));
    const vm = await findItem(VM.focus.name);
    act(() => vm.focus());
    expect(heading()).toHaveTextContent(VM.focus.name);
    await userEvent.click(radio('Icicle'));
    await waitFor(() =>
      expect(window.location.hash).toBe(
        exploreHash({ view: 'icicle', month: '2026-11', path: vmPath }),
      ),
    );
  });

  it('a selected category opens on its parent resource', async () => {
    const vm = resolveFocus(toGeneric(TREE), vmPath).chain.at(-1);
    const category = vm?.children[0]?.key;
    if (!category) throw new Error('no category');
    stubFetch(withTree);
    renderApp(exploreHash({ view: 'icicle', month: '2026-11', path: [...vmPath, category] }));
    await waitFor(() => expect(radio('Graph')).toBeEnabled());
    await userEvent.click(radio('Graph'));
    expect(window.location.hash).toBe(graphLink('2026-11', VM.focus.id));
    await findItem(VM.focus.name);
  });

  it('above the resource tier, the graph opens at the tenant', async () => {
    stubFetch(withTree);
    renderApp(exploreHash({ view: 'icicle', month: '2026-11', path: vmPath.slice(0, 2) }));
    await waitFor(() => expect(radio('Graph')).toBeEnabled());
    await userEvent.click(radio('Graph'));
    expect(window.location.hash).toBe('#/explore/graph/2026-11');
    await findItem(TENANT_NAME);
  });

  it.each([
    ['Icicle', 'icicle'],
    ['List', 'list'],
  ] as const)('graph → %s with a resource selected opens its cost path', async (label, view) => {
    stubFetch(withTree);
    renderApp(graphLink('2026-11', VM.focus.id));
    await findItem(VM.focus.name);
    await userEvent.click(radio(label));
    await waitFor(() =>
      expect(window.location.hash).toBe(exploreHash({ view, month: '2026-11', path: vmPath })),
    );
  });

  it('graph → icicle: a tree that fails to load, or a resource not in it, opens at the root', async () => {
    stubFetch((url) =>
      url.startsWith('/api/tree') ? { status: 500, body: '{"error":"boom"}' } : respond()(url),
    );
    renderApp(graphLink('2026-11', VM.focus.id));
    await findItem(VM.focus.name);
    await userEvent.click(radio('Icicle'));
    await waitFor(() => expect(window.location.hash).toBe('#/explore/icicle/2026-11'));

    const pruned = { ...TREE, children: [] };
    stubFetch((url) => (url.startsWith('/api/tree') ? pruned : respond()(url)));
    window.location.hash = graphLink('2026-10', VM.focus.id);
    await waitFor(() => expect(radio('Graph')).toBeChecked());
    await findItem(VM.focus.name);
    await userEvent.click(radio('List'));
    await waitFor(() => expect(window.location.hash).toBe('#/explore/list/2026-10'));
  });

  it('graph → icicle reuses the tree the switch fetched: one /api/tree request', async () => {
    const fetch = stubFetch(withTree);
    renderApp(graphLink('2026-11', VM.focus.id));
    await findItem(VM.focus.name);
    await userEvent.click(radio('Icicle'));
    await waitFor(() => expect(announce()).toHaveTextContent(/Zoomed to/));
    expect(window.location.hash).toBe(
      exploreHash({ view: 'icicle', month: '2026-11', path: vmPath }),
    );
    expect(fetch.mock.calls.filter((c) => String(c[0]).startsWith('/api/tree'))).toHaveLength(1);
  });

  it('graph → icicle shows a busy note while the cost tree loads', async () => {
    let release: () => void = () => undefined;
    const gate = new Promise<void>((r) => {
      release = r;
    });
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => {
        if (url.startsWith('/api/tree')) await gate;
        const r = withTree(url);
        return typeof r === 'object' && r !== null && 'status' in r && 'body' in r
          ? new Response(String(r.body), { status: Number(r.status) })
          : new Response(JSON.stringify(r), { status: 200 });
      }),
    );
    renderApp(graphLink('2026-11', VM.focus.id));
    await findItem(VM.focus.name);
    await userEvent.click(radio('Icicle'));
    expect(
      await within(panel()).findByText('Opening Icicle on the selected resource…'),
    ).toBeInTheDocument();
    expect(panel().querySelector('.explore')).toHaveAttribute('aria-busy', 'true');
    act(() => release());
    await waitFor(() =>
      expect(window.location.hash).toBe(
        exploreHash({ view: 'icicle', month: '2026-11', path: vmPath }),
      ),
    );
    expect(within(panel()).queryByText(/^Opening Icicle/)).toBeNull();
  });

  it('graph → icicle with no resource selected opens at the tenant root', async () => {
    stubFetch(withTree);
    renderApp(graphLink('2026-11', SUB.focus.id));
    await findItem(RG_NAME);
    await userEvent.click(radio('Icicle'));
    await waitFor(() => expect(window.location.hash).toBe('#/explore/icicle/2026-11'));
  });

  it('the canvas has zoom controls with fit view, and a minimap', async () => {
    await openGraph();
    expect(within(canvasEl()).getByRole('button', { name: 'Fit view' })).toBeInTheDocument();
    expect(within(canvasEl()).getByRole('button', { name: 'Zoom in' })).toBeInTheDocument();
    expect(within(canvasEl()).getByRole('button', { name: 'Zoom out' })).toBeInTheDocument();
    expect(within(canvasEl()).queryByRole('button', { name: 'Toggle Interactivity' })).toBeNull();
    expect(within(canvasEl()).getByRole('img', { name: 'Mini Map' })).toBeInTheDocument();
  });
});

describe('canvas panning and node reuse', () => {
  it('a link landing on a node pans the canvas to it', async () => {
    stubFetch(respond());
    renderApp(graphLink('2026-11', VM.focus.id));
    await findItem(VM.focus.name);
    await waitFor(() => expect(lastPan()).toEqual(centreOf(VM.focus.name)));
  });

  it('an unknown id lands on the tenant: the canvas pans there', async () => {
    await openGraph();
    await waitFor(() => expect(rf.ready).toBe(true));
    rf.setCenter.mockClear();
    act(() => {
      window.location.hash = graphLink('2026-11', NOPE);
    });
    await waitFor(() => expect(live()).toHaveTextContent('nope is not in 2026-11'));
    expect(lastPan()).toEqual(centreOf(TENANT_NAME));
  });

  it('a breadcrumb back to the tenant pans the canvas there', async () => {
    stubFetch(respond());
    renderApp(graphLink('2026-11', VM.focus.id));
    await findItem(VM.focus.name);
    await waitFor(() => expect(lastPan()).toEqual(centreOf(VM.focus.name)));
    rf.setCenter.mockClear();
    await userEvent.click(within(panel()).getByRole('link', { name: TENANT_NAME }));
    await waitFor(() => expect(lastPan()).toEqual(centreOf(TENANT_NAME)));
  });

  it('a landing before React Flow’s onInit is applied on init', async () => {
    rf.hold = true;
    stubFetch(respond());
    renderApp(graphLink('2026-11', VM.focus.id));
    const vm = await findItem(VM.focus.name);
    await waitFor(() => expect(vm).toHaveAttribute('aria-expanded', 'true'));
    await waitFor(() => expect(rf.held).not.toBeNull());
    expect(rf.setCenter).not.toHaveBeenCalled();
    act(() => rf.held?.());
    expect(lastPan()).toEqual(centreOf(VM.focus.name));
  });

  it('a month change remounts the canvas: its landing pans on the new React Flow', async () => {
    stubFetch(respond());
    renderApp(graphLink('2026-11', RG.focus.id));
    await findItem(RG_NAME);
    await waitFor(() => expect(rf.inits).toBe(1));
    await userEvent.selectOptions(within(panel()).getByLabelText('Month'), '2026-10');
    await waitFor(() => expect(rf.inits).toBe(2));
    await waitFor(() => expect(rf.panFrom.at(-1)).toBe(2));
    expect(lastPan()).toEqual(centreOf(RG_NAME));
  });

  it('a chip reveal pans to the 11th child, which takes focus', async () => {
    await openSub();
    await findItem(RG_NAME);
    await waitFor(() => expect(rf.ready).toBe(true));
    act(() => chipItem().focus());
    rf.setCenter.mockClear();
    await userEvent.keyboard('{Enter}');
    const eleventh = SUB_RGS[10]?.name ?? '';
    expect(rgItems()[10]).toHaveFocus();
    expect(rgItems()[10]).toHaveAccessibleName(escapeRe(eleventh));
    // Only there: never at the chip, which the reveal removed.
    expect(rf.setCenter.mock.calls.map((c) => c.slice(0, 2))).toEqual([centreOf(eleventh)]);
  });

  it('an unchanged node keeps its React Flow object across an expansion elsewhere', async () => {
    // The tidy layout moves what sits below an expansion; the RGs ranked above RG-App keep their
    // rows when it expands.
    await openSub();
    await findNode(RG_NAME);
    const before = new Map(rf.nodes.map((n) => [n.id, n]));
    act(() => item(RG_NAME).focus());
    await userEvent.keyboard('{Enter}');
    await findNode(VM.focus.name);
    const unchanged = rf.nodes.filter((n) => {
      const b = before.get(n.id);
      return (
        b !== undefined &&
        b.position.x === n.position.x &&
        b.position.y === n.position.y &&
        b.ariaLabel === n.ariaLabel
      );
    });
    expect(unchanged.length).toBeGreaterThan(0);
    for (const n of unchanged) expect(n).toBe(before.get(n.id));
  });
});

describe('node graph root states', () => {
  it('"Loading <month>…" while the root loads', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string) =>
        url.startsWith('/api/trend')
          ? Promise.resolve(new Response(JSON.stringify(TREND)))
          : new Promise<Response>(() => undefined),
      ),
    );
    renderApp('#/explore/graph/2026-11');
    expect(await within(panel()).findByText('Loading 2026-11…')).toBeInTheDocument();
  });

  it('a root failure shows "Failed to load: …" with Retry', async () => {
    let fail = true;
    stubFetch(
      respond((node) =>
        node === '' && fail
          ? { status: 404, body: '{"error":"month not synced: 2026-11"}' }
          : undefined,
      ),
    );
    renderApp('#/explore/graph/2026-11');
    expect(
      await within(panel()).findByText(/Failed to load: HTTP 404: month not synced: 2026-11/),
    ).toBeInTheDocument();
    fail = false;
    await userEvent.click(within(panel()).getByRole('button', { name: 'Retry' }));
    expect(await findItem(TENANT_NAME)).toBeInTheDocument();
  });

  it('a month with tenant €0 and no children shows the empty-month text', async () => {
    const empty = {
      ...TENANT,
      focus: { ...TENANT.focus, amount: 0, child_count: 0 },
      nodes: [],
      edges: [],
    };
    stubFetch(respond((node) => (node === '' ? empty : undefined)));
    renderApp('#/explore/graph/2026-11');
    expect(
      await within(panel()).findByText('No cost in the amortized view for 2026-11'),
    ).toBeInTheDocument();
    expect(screen.queryByRole('tree')).not.toBeInTheDocument();
  });
});

// The VM fixture is a root. Its shared nodes cost €0, so these variants
// (built in memory, the fixtures are never edited) give the NIC a non-zero € shared by 2, an
// untrusted disk name and an `attachments.rest`.
const NIC_ID = VM.nodes.find((n) => n.name === 'nic-app-01')?.id ?? '';
const XSS2 = '<em>disk</em>';
type Att = GraphResponse['focus']['attachments'];
function vmRoot(att: Partial<NonNullable<Att>> = {}, extra: GraphNode[] = []): GraphResponse {
  return {
    ...VM,
    focus: {
      ...VM.focus,
      attachments: {
        ...VM.focus.attachments,
        shared: [{ id: NIC_ID, amount: 12.34, shared_by: 2 }],
        rest: { count: 7, amount: 3.21 },
        ...att,
      },
    },
    nodes: [
      ...VM.nodes.map((n) =>
        n.id === NIC_ID
          ? { ...n, amount: 12.34, shared_by: 2 }
          : n.name === 'data-app-02'
            ? { ...n, name: XSS2 }
            : n,
      ),
      ...extra,
    ],
  };
}
async function openRoot(r: GraphResponse): Promise<HTMLElement> {
  stubFetch(respond((node) => (node === VM.focus.id ? r : undefined)));
  renderApp(graphLink('2026-11', VM.focus.id));
  const vm = await findItem(VM.focus.name);
  await waitFor(() => expect(vm).toHaveAttribute('aria-expanded', 'true'));
  return vm;
}
const details = (): HTMLElement => within(panel()).getByRole('complementary', { name: 'Details' });
const SHARED_TEXT = 'shared by 2, not included in any with-attachments figure';

describe('node graph cost with attachments', () => {
  it('a root reads own € and the figure from the wire; its reach is grouped by relation', async () => {
    const vm = await openRoot(vmRoot());
    const own = money(VM.focus.amount);
    const figure = money(VM.focus.attachments.with_attachments_amount);
    expect(vm).toHaveAccessibleName(
      `${VM.focus.name}, ${own} own, ${figure} with attachments, resource`,
    );
    // Canvas: one line, name and own €;
    // the figure stays in the node's accessible name.
    const node = await findNode(VM.focus.name);
    expect(node.querySelector('.gnode-label')).toHaveTextContent(`${VM.focus.name}${own}`);
    expect(node).not.toHaveTextContent('with attachments');
    expect(node).toHaveAccessibleName(`${VM.focus.name}, ${own} own · ${figure} with attachments`);
    // Outline: a reach disk shows its LUN in the right column, its € stays in the name.
    const disk = screen.getByRole('treeitem', {
      name: new RegExp(`^${XSS2}, .*attached disk, LUN 1`),
    });
    expect(disk.querySelector('.graph-amount')).toHaveTextContent('LUN 1');
    // Outline: the disks first, then the NIC (precedence), each with its relation as text.
    const levels5 = screen
      .getAllByRole('treeitem')
      .filter((i) => i.getAttribute('aria-level') === '5')
      .map((i) => i.textContent);
    expect(
      levels5.slice(0, 4).map((t) => /attached disk|network interface/.exec(t ?? '')?.[0]),
    ).toEqual(['attached disk', 'attached disk', 'attached disk', 'network interface']);
    // The untrusted disk name is literal text, in the outline and the panel.
    // (twice: the root's sub-item and the RG's stub of a disk in its rest)
    expect(screen.getAllByRole('treeitem', { name: new RegExp(`^${XSS2}, `) })).toHaveLength(2);
    expect(document.querySelector('em')).toBeNull();
    // The root's rest line.
    expect(
      screen.getByRole('treeitem', { name: /^\+7 more · €3\.21, not listed/ }),
    ).toHaveAttribute('aria-level', '5');
  });

  it('a shared node: badge, tooltip and aria text; its outline item; the panel when selected', async () => {
    await openRoot(vmRoot());
    const nic = screen.getByRole('treeitem', {
      name: `nic-app-01, ${money(12.34)}, ${SHARED_TEXT}, network interface, in RG-App`,
    });
    const drawn = await findNode('nic-app-01');
    expect(drawn).toHaveAccessibleName(`nic-app-01, ${money(12.34)}, ${SHARED_TEXT}, in RG-App`);
    expect(drawn).toHaveTextContent('shared by 2');
    expect(drawn.querySelector('.gnode')).toHaveAttribute('title', `nic-app-01, ${SHARED_TEXT}`);
    act(() => nic.focus());
    expect(heading()).toHaveTextContent('nic-app-01');
    expect(details()).toHaveTextContent(`Shared${SHARED_TEXT}`);
  });

  it('a click on a reach leaf on the canvas selects it (its panel shows)', async () => {
    await openRoot(vmRoot());
    fireEvent.click(await findNode('nic-app-01'));
    await waitFor(() => expect(heading()).toHaveTextContent('nic-app-01'));
    expect(details()).toHaveTextContent(`Shared${SHARED_TEXT}`);
  });

  it('a root’s expansion is announced with its attachments, not its disk count', async () => {
    const vm = await openRoot(vmRoot());
    act(() => vm.focus());
    await userEvent.keyboard('{ArrowLeft}');
    await waitFor(() => expect(vm).toHaveAttribute('aria-expanded', 'false'));
    await userEvent.keyboard('{ArrowRight}');
    // Loaded: 4 listed reach nodes + 7 in attachments.rest.
    await waitFor(() =>
      expect(announce()).toHaveTextContent(`${VM.focus.name} expanded, 11 attachments`),
    );
  });

  it('the legend lists only the relation types drawn', async () => {
    await openRoot(vmRoot());
    const legend = within(panel()).getByRole('list', { name: 'Relation edges' });
    expect(
      within(legend)
        .getAllByRole('listitem')
        .map((l) => l.textContent),
    ).toEqual(['network interface']);
    // The attached-disk line is a fixed legend entry.
    expect(within(panel()).getByText('attached disk (LUN · caching)')).toBeInTheDocument();
  });

  it('the root panel: with-attachments row, attached disks, other attachments, rest, as of', async () => {
    await openRoot(vmRoot());
    const att = VM.focus.attachments;
    const panelEl = await within(details()).findByRole('region', { name: 'Cost with attachments' });
    expect(panelEl).toHaveTextContent(
      `With attachments${money(att.with_attachments_amount)} = ${money(att.own_amount)} own + ${money(att.by_type.attaches_disk + att.by_type.has_nic)}`,
    );
    // One muted line for the as-of note and the caveat.
    expect(panelEl).toHaveTextContent(
      'attachments as of 2026-12-01 08:30 UTC · relations reflect the estate at last sync, not in 2026-11',
    );
    expect(
      within(panelEl).getByRole('heading', { name: 'Attached disks (3)' }),
    ).toBeInTheDocument();
    expect(
      within(panelEl).getByRole('heading', { name: 'Other attachments (1)' }),
    ).toBeInTheDocument();
    const [disks, others] = within(panelEl).getAllByRole('list');
    expect(within(disks ?? panelEl).getAllByRole('listitem')).toHaveLength(3);
    expect(within(disks ?? panelEl).getByRole('link', { name: XSS2 })).toHaveAttribute(
      'href',
      graphLink('2026-11', VM.nodes.find((n) => n.name === 'data-app-02')?.id ?? ''),
    );
    expect(disks).toHaveTextContent('LUN 1 · caching None · in this RG');
    expect(others).toHaveTextContent(
      `nic-app-01${money(12.34)}network interface · in this RG; ${SHARED_TEXT}`,
    );
    expect(document.querySelector('em')).toBeNull();
    expect(panelEl).toHaveTextContent(`+7 more · ${money(3.21)} (in the figure, not listed)`);
    // The canvas figure moved here: no "By relation type" table any more.
    expect(within(panelEl).queryByRole('table')).toBeNull();
  });

  it('the figure is read from the wire, never recomputed; no caveat in the as_of month', async () => {
    await openRoot(
      vmRoot({ with_attachments_amount: 999.99, as_of: '2026-11-30T23:59:59Z', rest: null }),
    );
    const panelEl = await within(details()).findByRole('region', { name: 'Cost with attachments' });
    expect(panelEl).toHaveTextContent(`With attachments${money(999.99)} =`);
    expect(panelEl).toHaveTextContent('attachments as of 2026-11-30 23:59 UTC');
    expect(panelEl).not.toHaveTextContent('relations reflect');
    expect(panelEl).not.toHaveTextContent('(in the figure, not listed)');
  });

  it('a root with no relation edge recorded: "No attachments recorded at last sync"', async () => {
    await openRoot(vmRoot({ as_of: null }));
    const panelEl = await within(details()).findByRole('region', { name: 'Cost with attachments' });
    expect(panelEl).toHaveTextContent('No attachments recorded at last sync');
    expect(panelEl).not.toHaveTextContent('attachments as of');
    expect(panelEl).not.toHaveTextContent('relations reflect');
  });

  it('more than 10 reach nodes: top 10, the chip (Enter reveals, budget counted), then rest', async () => {
    const disk = VM.nodes[0] ?? VM.focus;
    const extra = Array.from({ length: 8 }, (_, i) => ({
      ...disk,
      id: `${disk.id}-x${i}`,
      name: `res-x${i}`,
      amount: 0.5 - i * 0.01,
    }));
    await openRoot(vmRoot({}, extra));
    const chip = screen.getByRole('treeitem', {
      name: /^11–12 · 2 more loaded · €[\d,.]+ · show$/,
    });
    const before = budget().textContent;
    act(() => chip.focus());
    await userEvent.keyboard('{Enter}');
    // The 11th in wire order takes focus (the variant appends the extras after the NIC).
    expect(await findItem('res-x6')).toHaveFocus();
    expect(budget().textContent).not.toBe(before);
    expect(screen.queryByRole('treeitem', { name: /^11–12 · / })).toBeNull();
  });
});

// /api/graph has no category breakdown; the panel joins the month's /api/tree by id.
describe('graph detail panel: categories and meters', () => {
  const VM_ARM = VM.focus.id.slice('resource:'.length);
  /** The graph tree with placeholder meters under the VM's categories (an XSS name, a reservation). */
  function metered(): TreeNode {
    const tree = structuredClone(TREE) as TreeNode;
    const g = toGeneric(tree);
    const keys = costPathOf(g, VM_ARM);
    let vm: TreeNode | undefined = tree;
    for (const k of keys) vm = vm?.children?.find((c) => (c.id ?? c.name) === k);
    if (!vm?.children?.length) throw new Error('VM not in the graph tree');
    vm.children = vm.children.map((c, i) => ({
      ...c,
      children:
        i === 0
          ? [
              {
                name: XSS,
                level: 'meter',
                amount: c.amount,
                kind: 'meter',
                sub_category: 'S',
                meter: XSS,
              },
              {
                name: 'Reservation · Standard_D2s_v5',
                level: 'meter',
                amount: 0,
                kind: 'reservation',
              },
            ]
          : [
              {
                name: `${c.name} meter`,
                level: 'meter',
                amount: c.amount,
                kind: 'meter',
                meter: 'm',
              },
            ],
    }));
    return { ...tree, meter_detail: 'synced' };
  }
  const details = (): HTMLElement =>
    within(panel()).getByRole('complementary', { name: 'Details' });

  it('a selected resource lists its categories with their meters, names as text', async () => {
    const tree = metered();
    stubFetch((url) => (url.startsWith('/api/tree') ? tree : respond()(url)));
    renderApp(graphLink('2026-11', VM.focus.id));
    await findItem(VM.focus.name);
    expect(heading()).toHaveTextContent(VM.focus.name);
    await within(details()).findByRole('heading', { name: 'Categories', level: 3 });
    const vm = resolveFocus(toGeneric(tree), costPathOf(toGeneric(tree), VM_ARM)).chain.at(-1);
    const first = vm?.children[0];
    if (!first) throw new Error('no category');
    const meters = within(details()).getByRole('list', { name: `Meters of ${first.name}` });
    expect(
      within(meters)
        .getAllByRole('listitem')
        .map((li) => li.textContent),
    ).toEqual([
      `${XSS} ${money(first.amount)}`,
      `Reservation · Standard_D2s_v5 (amortized reservation, not a meter) ${money(0)}`,
    ]);
    expect(document.querySelector('img')).toBeNull();
    expect(within(details()).getAllByRole('list', { name: /^Meters of / })).toHaveLength(
      vm?.children.length ?? -1,
    );
  });

  it('a month without meter detail lists the categories and says so', async () => {
    const tree = notSynced(TREE as TreeNode);
    stubFetch((url) => (url.startsWith('/api/tree') ? tree : respond()(url)));
    renderApp(graphLink('2026-11', VM.focus.id));
    await findItem(VM.focus.name);
    expect(
      await within(details()).findByText('Meter detail not synced for 2026-11'),
    ).toBeInTheDocument();
    expect(within(details()).getByRole('heading', { name: 'Categories' })).toBeInTheDocument();
    expect(within(details()).queryByRole('list', { name: /^Meters of / })).toBeNull();
  });

  it('a tree that fails to load says so in the panel; the graph keeps working', async () => {
    stubFetch((url) =>
      url.startsWith('/api/tree') ? { status: 500, body: '{"error":"boom"}' } : respond()(url),
    );
    renderApp(graphLink('2026-11', VM.focus.id));
    await findItem(VM.focus.name);
    expect(
      await within(details()).findByText('Categories failed to load: HTTP 500: boom'),
    ).toBeInTheDocument();
  });

  it('a non-resource selection asks for no tree', async () => {
    const { fetch } = await openGraph();
    expect(heading()).toHaveTextContent(TENANT_NAME);
    expect(fetch.mock.calls.some((c) => String(c[0]).startsWith('/api/tree'))).toBe(false);
  });
});

// The visible status line, the toolbar's Table and Copy link, and the panel's facts and "Go to"
// actions.
describe('graph status line, toolbar and panel controls', () => {
  afterEach(() => {
    Reflect.deleteProperty(navigator, 'clipboard');
  });

  /** A clipboard stub; fireEvent (not user-event, which installs its own clipboard). */
  function mockClipboard(): ReturnType<typeof vi.fn<(text: string) => Promise<void>>> {
    const writeText = vi.fn<(text: string) => Promise<void>>(() => Promise.resolve());
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    return writeText;
  }

  it('the status line reads the month, the last expansion and the selection', async () => {
    const { tenant } = await openGraph();
    expect(within(panel()).getByText(`2026-11 · ${TENANT_NAME} selected`)).toBeInTheDocument();
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    await findItem(RG_NAME);
    expect(
      within(panel()).getByText(
        `2026-11 · ${XSS} expanded: top 10 of 14 loaded shown · ${XSS} selected`,
      ),
    ).not.toHaveAttribute('role');
    // The live region still carries the title: read, not shown.
    expect(live()).toHaveTextContent('Explore · Graph · 2026-11');
    expect(live()).toHaveClass('sr-only');
  });

  it('Table shows the drawn nodes as a table under the legend', async () => {
    await openGraph();
    const toggle = within(panel()).getByRole('button', { name: 'Table' });
    expect(toggle).toHaveAttribute('aria-pressed', 'false');
    expect(within(panel()).queryByRole('table', { name: 'Graph nodes' })).toBeNull();
    await userEvent.click(toggle);
    expect(toggle).toHaveAttribute('aria-pressed', 'true');
    const table = within(panel()).getByRole('table', { name: 'Graph nodes' });
    const rows = within(table).getAllByRole('row').slice(1);
    expect(rows).toHaveLength(1 + TENANT.nodes.length);
    expect(rows[0]).toHaveTextContent(`${TENANT_NAME}tenant${money(TENANT.focus.amount)}`);
    const pct = ((SUB.focus.amount / TENANT.focus.amount) * 100).toFixed(1);
    expect(rows.find((r) => r.textContent?.startsWith(XSS))).toHaveTextContent(
      `${XSS}subscription${money(SUB.focus.amount)}${pct}%`,
    );
    expect(document.querySelector('img')).toBeNull();
    await userEvent.click(toggle);
    expect(within(panel()).queryByRole('table', { name: 'Graph nodes' })).toBeNull();
  });

  it('meta.untracked labels the resource in the outline, canvas, table and panel', async () => {
    const purchase = TENANT.nodes.find((n) => n.meta.untracked === 'purchase');
    if (!purchase) throw new Error('fixture: tenant lists the savings-plan purchase');
    const LABEL = 'Purchase (not a resource)';
    await openGraph();
    const row = await findItem(purchase.name);
    // Read once at the end of the name (sr-only), shown once after it (aria-hidden).
    expect(row).toHaveAccessibleName(/, resource, Purchase \(not a resource\)$/);
    expect(row.querySelector('.graph-name')).toHaveTextContent(`${purchase.name} · ${LABEL}`);
    const node = await findNode(purchase.name);
    expect(node).toHaveAccessibleName(new RegExp(`, ${escapeRe(LABEL).source.slice(1, -1)}$`));
    expect(node).toHaveTextContent(LABEL);
    // A current resource carries no label.
    expect(within(canvasEl()).getAllByText(LABEL)).toHaveLength(1);
    await userEvent.click(within(panel()).getByRole('button', { name: 'Table' }));
    const table = within(panel()).getByRole('table', { name: 'Graph nodes' });
    const tr = within(table).getByRole('rowheader', { name: purchase.name }).closest('tr');
    expect(tr).toHaveTextContent(`resource · ${LABEL}`);
    fireEvent.click(row);
    const details = within(panel()).getByRole('complementary', { name: 'Details' });
    expect(await within(details).findByText('Inventory')).toBeInTheDocument();
    expect(within(details).getByText(LABEL)).toBeInTheDocument();
  });

  it('the toolbar Copy link copies the page URL and announces it; the next note replaces it', async () => {
    const { tenant } = await openGraph();
    const writeText = mockClipboard();
    fireEvent.click(within(panel()).getByRole('button', { name: 'Copy link' }));
    expect(writeText).toHaveBeenCalledWith(window.location.href);
    await waitFor(() => expect(announce()).toHaveTextContent('Link copied'));
    expect(within(panel()).getByRole('button', { name: 'Copied' })).toBeInTheDocument();
    act(() => tenant.focus());
    await userEvent.keyboard('{ArrowDown}{ArrowRight}');
    await waitFor(() => expect(announce()).toHaveTextContent(`${XSS} expanded, 14 children`));
    expect(announce()).not.toHaveTextContent('Link copied');
  });

  it('while the month loads: the labelled crumb row, the title read but not shown', async () => {
    const ok = respond();
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string) =>
        graphNode(url) === undefined
          ? Promise.resolve(new Response(JSON.stringify(ok(url))))
          : new Promise<Response>(() => undefined),
      ),
    );
    renderApp('#/explore/graph/2026-11');
    expect(await within(panel()).findByText('Loading 2026-11…')).toBeInTheDocument();
    expect(breadcrumb()).toEqual(['Containment']);
    expect(live()).toHaveTextContent('Explore · Graph · 2026-11');
    expect(live()).toHaveClass('sr-only');
  });

  it('a landing reason is shown as text too (the status region is read, not shown)', async () => {
    stubFetch(respond());
    renderApp(graphLink('2026-11', NOPE));
    await waitFor(() => expect(live()).toHaveTextContent('nope is not in 2026-11'));
    expect(
      within(panel()).getByText('nope is not in 2026-11; showing the tenant', {
        selector: 'p.note',
      }),
    ).toBeInTheDocument();
  });

  it('a failed copy is announced, not swallowed', async () => {
    await openGraph();
    const writeText = mockClipboard();
    writeText.mockImplementation(() => Promise.reject(new Error('denied')));
    fireEvent.click(within(panel()).getByRole('button', { name: 'Copy link' }));
    await waitFor(() => expect(announce()).toHaveTextContent('Copy failed: denied'));
    // Visible too: the button reads "Copy failed" and the error stays as a note.
    expect(within(panel()).getByRole('button', { name: 'Copy failed' })).toBeInTheDocument();
    expect(
      within(panel()).getByText('Copy failed: denied', { selector: 'p.note' }),
    ).toBeInTheDocument();
  });

  it('the panel: kind, attached-to row, Go to links and Copy link to this node', async () => {
    const diskId = RG.nodes.find((n) => n.name === 'os-app-01')?.id ?? '';
    stubFetch(respond());
    renderApp(graphLink('2026-11', RG.focus.id));
    const disk = await screen.findByRole('treeitem', { name: /^os-app-01, .*, in RG-App$/ });
    act(() => disk.focus());
    expect(details()).toHaveTextContent('Selected · resource');
    expect(within(details()).getByRole('heading', { name: 'Attached to (1)' })).toBeInTheDocument();
    expect(within(details()).getByRole('link', { name: VM.focus.name })).toHaveAttribute(
      'href',
      graphLink('2026-11', VM.focus.id),
    );
    expect(details()).toHaveTextContent('OS disk · caching ReadWrite · in this RG');
    expect(within(details()).getByRole('link', { name: 'Open 2026-11 in List' })).toHaveAttribute(
      'href',
      '#/explore/list/2026-11',
    );

    const writeText = mockClipboard();
    fireEvent.click(within(details()).getByRole('button', { name: 'Copy link to this node' }));
    expect(writeText).toHaveBeenCalledWith(
      new URL(graphLink('2026-11', diskId), window.location.href).href,
    );
    await waitFor(() => expect(announce()).toHaveTextContent('Link copied'));
  });

  it('"Open in icicle (cost path)" is the view switch', async () => {
    await openGraph();
    fireEvent.click(within(details()).getByRole('button', { name: 'Open in icicle (cost path)' }));
    await waitFor(() => expect(window.location.hash).toBe('#/explore/icicle/2026-11'));
  });
});
