import { createContext, useContext, useMemo, useState } from 'react';
import {
  Background,
  BackgroundVariant,
  BaseEdge,
  ControlButton,
  Controls,
  Handle,
  MiniMap,
  Position,
  ReactFlow,
  useReactFlow,
} from '@xyflow/react';
import type { Edge, EdgeProps, Node, NodeProps, ReactFlowInstance } from '@xyflow/react';
import { fmtCount, fmtMoney } from '@/lib/format';
import {
  ATTACHES_DISK,
  figureText,
  isRelation,
  isRoot,
  isShared,
  moreText,
  pinText,
  sharedText,
} from '@/lib/graph';
import type { LoadState } from '@/hooks/useGraph';
import { arcGeometry } from '@/lib/graphCanvas';
import type { Canvas, CanvasNode } from '@/lib/graphCanvas';
import { ROW_H } from '@/lib/graphLayout';
import { untrackedLabel } from '@/lib/untracked';
import type { GraphNode } from '@/types/api';
import '@xyflow/react/style.css';

type FlowNode = Node<{ c: CanvasNode }, 'graph' | 'rest' | 'more'>;

/** What changes on selection or load state, read by the node components. */
interface CanvasState {
  selectedKey: string;
  states: ReadonlyMap<string, LoadState>;
  month: string;
  /** The graph's billing currency (ISO code). */
  currency: string;
  listHref: string;
}

// Selection, load state and expansion travel through context, not the node objects: a new node
// object makes React Flow drop its measurement and re-measure (its edges unmount meanwhile), so
// an arrow key in the outline, or a node gaining drawn children, must not rebuild it.
const CanvasStateContext = createContext<CanvasState & { expanded: ReadonlySet<string> }>({
  selectedKey: '',
  states: new Map(),
  month: '',
  currency: '',
  listHref: '',
  expanded: new Set(),
});

/** The panning surface GraphView needs. */
export type CanvasFlow = Pick<ReactFlowInstance, 'setCenter' | 'getZoom'>;

export interface GraphCanvasProps extends CanvasState {
  canvas: Canvas;
  /** A click on a node (its layout key); a click on the rest pill's link only follows the link. */
  onNodeClick: (key: string) => void;
  onInit: (flow: CanvasFlow) => void;
}

function Handles(): React.JSX.Element {
  return (
    <>
      <Handle type="target" position={Position.Left} isConnectable={false} />
      <Handle type="source" position={Position.Right} isConnectable={false} />
    </>
  );
}

/** " · 12 RGs" for a subscription, " · 12" for another container; resources show no count. */
function countText(n: GraphNode): string {
  if (n.kind === 'resource' || n.child_count <= 0) return '';
  return ` · ${fmtCount(n.child_count)}${n.kind === 'subscription' ? ' RGs' : ''}`;
}

function CostNode({ data: { c } }: NodeProps<FlowNode>): React.JSX.Element | null {
  const { selectedKey, states, expanded, currency } = useContext(CanvasStateContext);
  const n = c.node;
  if (!n) return null;
  const state = states.get(n.id);
  const open = expanded.has(c.key);
  // Every node shows its own amount only, a root VM too: the "€X own · €Y with attachments"
  // figure is not drawn on the canvas; the figure stays in the node's aria-label (flowNodes), the outline and
  // the panel. Size and colour stay on the own amount.
  const amount = fmtMoney(n.amount, currency);
  return (
    <div
      className={`gnode${open ? ' expanded' : ''}${c.key === selectedKey ? ' selected' : ''}`}
      // The tooltip of a shared node; its aria-label says the same (flowNodes).
      title={isShared(n) ? `${n.name}, ${sharedText(n)}` : undefined}
    >
      <span
        className={`gnode-dot ${c.step === 'zero' ? 'zero' : `amber-${c.step}`}${c.stub ? ' stub' : ''}${state === 'loading' ? ' loading' : ''}`}
        style={{ width: c.diameter, height: c.diameter }}
      >
        <Handles />
      </span>
      {/* An expanded node's label sits below-left of its dot on two lines;
          any other node reads on one line to its right. */}
      <span
        className="gnode-label"
        style={open ? { left: c.diameter / 2 - 14, top: c.diameter + 4 } : undefined}
      >
        {open ? (
          <>
            <span className="gnode-name">
              <bdi>{n.name}</bdi>
            </span>
            <span className="gnode-amount">{amount}</span>
          </>
        ) : (
          <span className="gnode-line">
            <span className="gnode-name">
              <bdi>{n.name}</bdi>
            </span>
            <span className="gnode-amount">
              {' '}
              {amount}
              {countText(n)}
            </span>
          </span>
        )}
        {isShared(n) && <span className="gnode-badge">shared by {fmtCount(n.shared_by)}</span>}
        {untrackedLabel(n.meta.untracked) !== undefined && (
          <span className="gnode-note">{untrackedLabel(n.meta.untracked)}</span>
        )}
        {c.pinned ? (
          <span className="gnode-note">{pinText(c.pinned)}</span>
        ) : (
          c.stub && (
            <span className="gnode-note">
              in <bdi>{n.parent_name}</bdi>
            </span>
          )
        )}
        {state === 'failed' && <span className="gnode-failed">failed — retry</span>}
      </span>
    </div>
  );
}

function RestNode({ data: { c } }: NodeProps<FlowNode>): React.JSX.Element {
  const { selectedKey, month, listHref, currency } = useContext(CanvasStateContext);
  const count = c.rest?.count ?? 0;
  return (
    <div className={`gnode-rest${c.key === selectedKey ? ' selected' : ''}`}>
      <Handles />
      <span className="gnode-pill">
        +{fmtCount(count)} more ·{' '}
        <span className="gnode-mono">{fmtMoney(c.rest?.amount, currency)}</span> · rest
      </span>
      {/* Read, not shown (only the pill is drawn). One tab stop stays in the outline:
          the link is reachable there by Enter or Space. */}
      <span className="sr-only">{fmtCount(count)} items not listed in the graph</span>
      <a href={listHref} tabIndex={-1} className="sr-only">
        Open {month} in List
      </a>
    </div>
  );
}

/** The "11–50 · N more loaded · €X · show" chip: a click reveals the loaded children (no fetch). */
function MoreNode({ data: { c } }: NodeProps<FlowNode>): React.JSX.Element {
  const { selectedKey, currency } = useContext(CanvasStateContext);
  return (
    <div className={`gnode-rest${c.key === selectedKey ? ' selected' : ''}`}>
      <Handles />
      <span className="gnode-pill gnode-more">{c.more ? moreText(c.more, currency) : ''}</span>
    </div>
  );
}

const NODE_TYPES = { graph: CostNode, rest: RestNode, more: MoreNode };

type ArcData = { label: string | null; rows: number };

/**
 * A relation edge between two nodes of the same column (a VM and the disks its RG lists): an arc
 * bowing out to the left of the column (`arcGeometry`: wider the more rows it spans, clamped
 * inside one column), with its label at the arc's leftmost point. Distinct
 * targets have distinct midpoints at least half a row apart, so no two labels share a spot;
 * labels sit left of the column, node labels to its right.
 */
function ArcEdge({
  id,
  sourceY,
  targetX,
  targetY,
  data,
}: EdgeProps<Edge<ArcData, 'arc'>>): React.JSX.Element {
  const { bow, labelDx } = arcGeometry(data?.rows ?? 1);
  // Both ends at the dots' left edge (the target's left handle; same column, same x).
  const x = targetX;
  const path = `M${x},${sourceY} C${x - bow},${sourceY} ${x - bow},${targetY} ${x},${targetY}`;
  return (
    <>
      <BaseEdge id={id} path={path} />
      {data?.label && (
        <text
          className="arc-label"
          x={x + labelDx}
          y={(sourceY + targetY) / 2}
          textAnchor="end"
          dominantBaseline="middle"
          aria-hidden="true"
        >
          {data.label}
        </text>
      )}
    </>
  );
}

const EDGE_TYPES = { arc: ArcEdge };

function Icon({ d }: { d: string }): React.JSX.Element {
  return (
    <svg
      aria-hidden="true"
      width="14"
      height="14"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d={d} />
    </svg>
  );
}

/**
 * Zoom in / out and fit view, top left; no lock button: nodes are
 * never draggable. Inside React Flow's Controls panel, so they stay its only focusable buttons.
 */
function ZoomControls(): React.JSX.Element {
  const flow = useReactFlow();
  return (
    <Controls position="top-left" showZoom={false} showFitView={false} showInteractive={false}>
      <ControlButton aria-label="Zoom in" title="Zoom in" onClick={() => void flow.zoomIn()}>
        <Icon d="M12 5v14M5 12h14" />
      </ControlButton>
      <ControlButton aria-label="Zoom out" title="Zoom out" onClick={() => void flow.zoomOut()}>
        <Icon d="M5 12h14" />
      </ControlButton>
      <ControlButton aria-label="Fit view" title="Fit view" onClick={() => void flow.fitView()}>
        <Icon d="M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5" />
      </ControlButton>
    </Controls>
  );
}

/** One dash pattern per relation type (global.css); the class comes from the known list only. */
function edgeClass(relation: string | null): string {
  if (relation === null || !isRelation(relation)) return 'gedge';
  return `gedge rel rel-${relation}${relation === ATTACHES_DISK ? ' disk' : ''}`;
}

function ariaLabel(c: CanvasNode, currency: string): string {
  if (c.type === 'more') return c.more ? moreText(c.more, currency) : '';
  if (!c.node)
    return `+${fmtCount(c.rest?.count ?? 0)} more · ${fmtMoney(c.rest?.amount, currency)}, not listed in the graph`;
  const n = c.node;
  const where = c.pinned ? `, ${pinText(c.pinned)}` : c.stub ? `, in ${n.parent_name}` : '';
  const amount = isRoot(n) ? figureText(n, currency) : fmtMoney(n.amount, currency);
  const shared = isShared(n) ? `, ${sharedText(n)}` : '';
  const notCurrent = untrackedLabel(n.meta.untracked);
  return `${n.name}, ${amount}${shared}${where}${notCurrent === undefined ? '' : `, ${notCurrent}`}`;
}

/**
 * React Flow nodes for a canvas. A node drawn exactly as in `previous` keeps its object, so an
 * expansion elsewhere does not make React Flow re-measure (and briefly hide) every node.
 */
function flowNodes(canvas: Canvas, previous: readonly FlowNode[], currency: string): FlowNode[] {
  const byId = new Map(previous.map((n) => [n.id, n]));
  return canvas.nodes.map((c): FlowNode => {
    const label = ariaLabel(c, currency);
    const old = byId.get(c.key);
    const o = old?.data.c;
    // The label carries every displayed text (name, amount, pin, stub parent, rest, chip).
    const same =
      old?.ariaLabel === label &&
      o?.type === c.type &&
      o.x === c.x &&
      o.y === c.y &&
      o.diameter === c.diameter &&
      o.step === c.step &&
      o.stub === c.stub;
    if (old && same) return old;
    return {
      id: c.key,
      type: c.type === 'node' ? 'graph' : c.type,
      position: { x: c.x, y: c.y },
      data: { c },
      ariaRole: 'group',
      ariaLabel: label,
    };
  });
}

/**
 * The node-graph canvas: the graph layout drawn with React Flow. Not
 * focusable and keyboard-inert; the outline is the keyboard path. The attribution stays.
 */
export function GraphCanvas({
  canvas,
  selectedKey,
  states,
  month,
  currency,
  listHref,
  onNodeClick,
  onInit,
}: GraphCanvasProps): React.JSX.Element {
  // The node objects of the last canvas drawn, kept across renders (React's "storing information
  // from previous renders"; a ref may not be read during render).
  const [drawn, setDrawn] = useState(() => ({
    canvas,
    currency,
    nodes: flowNodes(canvas, [], currency),
  }));
  let nodes = drawn.nodes;
  if (drawn.canvas !== canvas || drawn.currency !== currency) {
    nodes = flowNodes(canvas, drawn.nodes, currency);
    setDrawn({ canvas, currency, nodes });
  }
  const edges = useMemo(() => {
    // A disk edge to a stub (a disk that lives elsewhere) is dashed.
    const stubs = new Set(canvas.nodes.filter((c) => c.stub).map((c) => c.key));
    const at = new Map(canvas.nodes.map((c) => [c.key, c]));
    return canvas.edges.map((e): Edge => {
      const s = at.get(e.source);
      const t = at.get(e.target);
      // A relation edge within one column is a left arc (ArcEdge) that draws its own label.
      const arc = e.label !== null && s !== undefined && t !== undefined && s.x === t.x;
      return {
        id: e.id,
        source: e.source,
        target: e.target,
        className: `${edgeClass(e.relation)}${
          e.relation === ATTACHES_DISK && (stubs.has(e.source) || stubs.has(e.target))
            ? ' stub'
            : ''
        }`,
        // Never React Flow's default "Edge from <id> to <id>": layout lines are hidden from
        // assistive tech (the outline carries containment), relation edges read their label.
        ...(e.label === null
          ? { domAttributes: { 'aria-hidden': true } }
          : arc
            ? {
                type: 'arc',
                data: { label: e.label, rows: Math.abs(t.y - s.y) / ROW_H },
                ariaLabel: e.label,
              }
            : { label: e.label, ariaLabel: e.label }),
      };
    });
  }, [canvas]);
  const state = useMemo(
    () => ({
      selectedKey,
      states,
      month,
      currency,
      listHref,
      expanded: new Set(canvas.nodes.filter((c) => c.expanded).map((c) => c.key)),
    }),
    [selectedKey, states, month, currency, listHref, canvas],
  );

  return (
    <CanvasStateContext value={state}>
      <div className="graph-canvas" role="group" aria-label="Graph canvas">
        <ReactFlow
          nodes={nodes}
          edges={edges}
          nodeTypes={NODE_TYPES}
          edgeTypes={EDGE_TYPES}
          nodeOrigin={[0, 0.5]}
          nodesDraggable={false}
          nodesConnectable={false}
          nodesFocusable={false}
          edgesFocusable={false}
          elementsSelectable={false}
          disableKeyboardA11y
          zoomOnDoubleClick={false}
          // d3-zoom swallows the click after a press that moved more than this (default 1 px):
          // a few px keeps a slightly shaky click on a node a click, and drags still pan.
          paneDragThreshold={4}
          deleteKeyCode={null}
          selectionKeyCode={null}
          multiSelectionKeyCode={null}
          panActivationKeyCode={null}
          zoomActivationKeyCode={null}
          minZoom={0.1}
          fitView
          // Never zoom past 1:1 on load: a small first tree would otherwise open at ~2x.
          fitViewOptions={{ maxZoom: 1 }}
          forceColorMode="dark"
          onInit={onInit}
          onNodeClick={(e, node) => {
            if (e.target instanceof Element && e.target.closest('a')) return;
            onNodeClick(node.id);
          }}
        >
          {/* The dot grid: colour from --xy-background-pattern-color (.graph-canvas). */}
          <Background variant={BackgroundVariant.Dots} gap={20} size={1} />
          <ZoomControls />
          {/* Bottom right, lifted above the attribution by CSS (.graph-canvas .react-flow__minimap). */}
          <MiniMap pannable={false} zoomable={false} style={{ width: 150, height: 120 }} />
        </ReactFlow>
      </div>
    </CanvasStateContext>
  );
}
