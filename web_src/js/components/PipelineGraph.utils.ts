export type PipelineValue = {kind: 'scalar' | 'list' | 'map'; scalar?: string; list?: PipelineValue[]; map?: PipelineEntry[]};
export type PipelineEntry = {key: string; value: PipelineValue};
export type PipelineStep = {id?: string; name?: string; uses?: string; run?: string};
export type PipelineNode = {
  id: string;
  name?: string;
  kind: string;
  base?: string; // the kind a custom node's node file runs as
  engine?: string; // and its engine, for an agent or prompt
  needs?: string[];
  if?: string;
  uses?: string;
  with?: PipelineEntry[];
  steps?: PipelineStep[];
  runs_on?: PipelineValue;
  at?: Point; // its saved canvas spot: x from the canvas's centre line, y from the top of the first node row
};
export type PipelineWire = {from: string; to: string; label?: string; dashed?: boolean};
export type PipelineGraphData = {nodes: PipelineNode[]; wires: PipelineWire[]};

// sizes from the mockup (design/pipeline-builder mockup.html)
export const nodeWidth = 128;
export const nodeHeight = 50;
export const columnWidth = 150;
export const rowHeight = 76;

export type Point = {x: number; y: number};
// origin is where a saved spot's 0,0 sits on the stage; placed is whether the file has saved spots
export type PipelineLayout = {pos: Map<string, Point>; width: number; height: number; origin: Point; placed: boolean};

export const gridStep = 16; // the canvas's dot grid
export const minScale = 0.6;
export const maxScale = 1.5; // cards grow to fill a wide, tall canvas
export const fitScale = 0.8; // and shrink this far to fit a pane's height before the pane scrolls
export const maxSpotX = 4000;
export const maxSpotY = 8000;
const top = 14;
export const edge = 10; // room left beside the outermost cards, which a drag stays within so it never resizes the stage

export const snap = (v: number) => Math.round(v / gridStep) * gridStep;
export const clampSpot = (p: Point): Point => ({
  x: Math.round(Math.max(-maxSpotX, Math.min(maxSpotX, p.x))),
  y: Math.round(Math.max(0, Math.min(maxSpotY, p.y))),
});

// overlaps reports whether a card at p would touch one of the others, with a margin between them.
export function overlaps(p: Point, others: Iterable<Point>, margin = 8): boolean {
  for (const o of others) {
    if (p.x < o.x + nodeWidth + margin && o.x < p.x + nodeWidth + margin && p.y < o.y + nodeHeight + margin && o.y < p.y + nodeHeight + margin) return true;
  }
  return false;
}

// freeSpot is the first spot from start that no card overlaps, within the spots a file can hold: along its row in column
// steps, right then left, then row by row down, then up. With none free, start itself.
export function freeSpot(start: Point, taken: Point[]): Point {
  const from = clampSpot(start);
  const rows: number[] = [];
  for (let y = from.y; y <= maxSpotY; y += rowHeight) rows.push(y);
  for (let y = from.y - rowHeight; y >= 0; y -= rowHeight) rows.push(y);
  for (const y of rows) {
    for (const dir of [1, -1]) {
      for (let x = dir > 0 ? from.x : from.x - columnWidth; Math.abs(x) <= maxSpotX; x += dir * columnWidth) {
        if (!overlaps({x, y}, taken)) return {x, y};
      }
    }
  }
  return from;
}

// snapWithin snaps v to the grid, staying between lo and hi.
export function snapWithin(v: number, lo: number, hi: number): number {
  const s = snap(v);
  if (s > hi) return Math.floor(hi / gridStep) * gridStep;
  if (s < lo) return Math.ceil(lo / gridStep) * gridStep;
  return s;
}

// dropSpot is the saved spot of a card dropped with its centre at p, a point on the layout's stage: kept inside the canvas
// and below the start card (floor is the lowest a card may go), as a moved card is, and on the grid when snapping.
export function dropSpot(p: Point, l: PipelineLayout, floor: number, snapOn: boolean): Point {
  const o = l.origin, right = l.width - nodeWidth - edge;
  const x = Math.max(edge, Math.min(right, p.x - nodeWidth / 2)) - o.x, y = Math.max(o.y, Math.min(floor, p.y - nodeHeight / 2)) - o.y;
  return clampSpot(snapOn ? {x: snapWithin(x, edge - o.x, right - o.x), y: snapWithin(y, 0, floor - o.y)} : {x, y});
}

// pipelineDepths places each node one row below its deepest known need. It's bounded by the node count, so unknown
// and cyclic needs still give every node a row.
export function pipelineDepths(nodes: PipelineNode[]): Map<string, number> {
  const ids = new Set(nodes.map((n) => n.id));
  const depth = new Map(nodes.map((n) => [n.id, 0]));
  let changed = true;
  for (let pass = 0; changed && pass < nodes.length; pass++) {
    changed = false;
    for (const n of nodes) {
      const d = Math.min(nodes.length - 1, Math.max(0, ...(n.needs ?? []).filter((x) => ids.has(x) && x !== n.id).map((x) => depth.get(x)! + 1)));
      if (d > depth.get(n.id)!) {
        depth.set(n.id, d);
        changed = true;
      }
    }
  }
  return depth;
}

// pipelineZoom is the scale that fits a layout's cards to the canvas: shrunk to its width, grown up to max while the room
// allows, and shrunk to the room's height no further than least (1: the canvas grows instead).
export function pipelineZoom(natural: {width: number; height: number}, width: number, height: number, max = maxScale, least = 1): number {
  return Math.max(minScale, Math.min(max, width / natural.width, Math.max(least, height / natural.height)));
}

// layoutPipeline draws saved spots when the file has them (moved overrides them while an edit saves), else lays the
// graph out top to bottom, each row centred in width; START is the optional Called by node on top.
export function layoutPipeline(nodes: PipelineNode[], hasStart: boolean, width: number, moved?: ReadonlyMap<string, Point>): PipelineLayout {
  const spots = new Map<string, Point>();
  for (const n of nodes) {
    const p = moved?.get(n.id) ?? n.at;
    if (p) spots.set(n.id, p);
  }
  return spots.size ? placedLayout(nodes, hasStart, width, spots) : autoLayout(nodes, hasStart, width);
}

function autoLayout(nodes: PipelineNode[], hasStart: boolean, width: number): PipelineLayout {
  const depth = pipelineDepths(nodes);
  const offset = hasStart ? 1 : 0;
  const rows = new Map<number, PipelineNode[]>();
  for (const n of nodes) {
    const r = depth.get(n.id)! + offset;
    rows.set(r, [...(rows.get(r) ?? []), n]);
  }
  const maxCols = Math.max(1, ...rows.values().map((r) => r.length));
  const w = Math.max(width, maxCols * columnWidth + 20);
  const pos = new Map<string, Point>();
  if (hasStart) pos.set('', {x: w / 2 - nodeWidth / 2, y: 14});
  for (const [r, row] of rows) {
    for (const [i, n] of row.entries()) {
      pos.set(n.id, {x: w / 2 - (row.length * columnWidth) / 2 + i * columnWidth + 11, y: 14 + r * rowHeight});
    }
  }
  const lastRow = Math.max(0, ...rows.keys());
  return {pos, width: w, height: top + (lastRow + 1) * rowHeight + 20, origin: {x: w / 2, y: top + offset * rowHeight}, placed: false};
}

// placedLayout puts each card at its spot, measured from a fixed origin, so moving one card never moves the others; cards
// without one go to free spots below the placed ones, in run order.
function placedLayout(nodes: PipelineNode[], hasStart: boolean, width: number, spots: Map<string, Point>): PipelineLayout {
  const rel = new Map(spots);
  const placed = rel.values().toArray();
  const depth = pipelineDepths(nodes);
  const loose = nodes.filter((n) => !rel.has(n.id)).sort((a, b) => depth.get(a.id)! - depth.get(b.id)!);
  if (loose.length) {
    const start = {x: Math.min(...placed.map((p) => p.x)), y: snap(Math.max(...placed.map((p) => p.y)) + rowHeight)};
    for (const n of loose) {
      const p = freeSpot(start, rel.values().toArray());
      rel.set(n.id, p);
    }
  }
  const all = rel.values().toArray();
  const reach = Math.max(...all.map((p) => Math.max(-p.x, p.x + nodeWidth))) + edge;
  const w = Math.max(width, 2 * reach);
  const origin = {x: w / 2, y: top + (hasStart ? rowHeight : 0)};
  const pos = new Map<string, Point>();
  if (hasStart) pos.set('', {x: w / 2 - nodeWidth / 2, y: top});
  for (const [id, p] of rel) pos.set(id, {x: origin.x + p.x, y: origin.y + p.y});
  const bottom = Math.max(...all.map((p) => p.y)) + nodeHeight + rowHeight; // a free row below to drop into
  return {pos, width: w, height: origin.y + bottom + 20, origin, placed: true};
}

// spotsOf is where every card of a layout sits, measured from its origin, for saving the layout as it's shown.
export function spotsOf(layout: PipelineLayout, ids: string[]): Record<string, Point> {
  const out: Record<string, Point> = {};
  for (const id of ids) {
    const p = layout.pos.get(id);
    if (p) out[id] = clampSpot({x: p.x - layout.origin.x, y: p.y - layout.origin.y});
  }
  return out;
}

// newNodeSpot is where + Add node puts a node: one row under the lowest card, or the first free spot right of there.
export function newNodeSpot(spots: Point[]): Point {
  if (!spots.length) return {x: -nodeWidth / 2, y: 0};
  let low = spots[0];
  for (const p of spots) if (p.y > low.y || p.y === low.y && p.x < low.x) low = p;
  return freeSpot({x: low.x, y: snap(low.y + rowHeight)}, spots);
}

function input(n: PipelineNode, key: string): string {
  const v = n.with?.find((e) => e.key === key)?.value;
  return v?.scalar ?? v?.list?.map((x) => x.scalar ?? '').join(', ') ?? '';
}

// pipelineNodeSummary is a card's second line, as the mockup shows it.
export function pipelineNodeSummary(n: PipelineNode): string {
  switch (n.kind) {
    case 'job':
      return n.steps?.find((s) => s.run)?.run ?? n.steps?.at(-1)?.uses ?? '';
    case 'workflow':
      return n.uses ?? '';
    case 'agent':
    case 'prompt':
      return [input(n, 'model'), input(n, 'effort')].filter(Boolean).join(' · ');
    case 'approval':
      return input(n, 'approvers');
    case 'tool':
      return input(n, 'tool');
    default:
      return n.uses ?? '';
  }
}

export function pipelineNodeEngine(n: PipelineNode): string {
  if (n.kind === 'custom') return n.base === 'agent' ? n.engine ?? '' : '';
  return n.kind === 'agent' ? input(n, 'engine') : '';
}

export type MenuItem = {key: string; label: string; danger?: boolean};

// joinNames lists names as "a, b and c".
export function joinNames(names: string[], and: string): string {
  return names.length < 2 ? names.join('') : `${names.slice(0, -1).join(', ')} ${and} ${names.at(-1)}`;
}

// removalEffect is what deleting a node does to the nodes after it, as the confirm dialog says: they take its needs.
export function removalEffect(nodes: PipelineNode[], id: string): {after: string[]; needs: string[]} {
  return {
    after: nodes.filter((n) => n.needs?.includes(id)).map((n) => n.id),
    needs: nodes.find((n) => n.id === id)?.needs ?? [],
  };
}

// the mockup's icons, drawn as SVG elements since the page allows no v-html
export type IconPart = {tag: 'path' | 'rect' | 'circle'; attrs: Record<string, string | number>};
const stroke = {fill: 'none', stroke: 'currentColor', 'stroke-width': 1.6};
export const pipelineIcons: Record<string, IconPart[]> = {
  job: [{tag: 'rect', attrs: {...stroke, x: 1.5, y: 2.5, width: 13, height: 11, rx: 2}}, {tag: 'path', attrs: {...stroke, d: 'M4.5 6.5l2 1.5-2 1.5M8 10h3.5'}}],
  workflow: [{tag: 'rect', attrs: {...stroke, x: 1.5, y: 4.5, width: 9, height: 9, rx: 1.5}}, {tag: 'path', attrs: {...stroke, d: 'M5.5 2.5h8v8'}}],
  agent: [{tag: 'path', attrs: {fill: 'currentColor', d: 'M8 1l1.6 4.4L14 7l-4.4 1.6L8 13l-1.6-4.4L2 7l4.4-1.6z'}}, {tag: 'circle', attrs: {fill: 'currentColor', cx: 13, cy: 13, r: 1.4}}],
  prompt: [{tag: 'path', attrs: {...stroke, d: 'M2.5 3.5h11v7h-6l-3 2.5v-2.5h-2z'}}],
  approval: [{tag: 'circle', attrs: {...stroke, 'stroke-width': 1.7, cx: 6, cy: 5, r: 2.5}}, {tag: 'path', attrs: {...stroke, 'stroke-width': 1.7, d: 'M1.5 13.5c.6-2.6 2.3-4 4.5-4s3 .8 3.6 1.8M9.5 12l1.8 1.8 3.4-3.6'}}],
  tool: [{tag: 'path', attrs: {...stroke, d: 'M10.5 1.8a3.3 3.3 0 00-3.8 4.4L2 10.9 5.1 14l4.7-4.7a3.3 3.3 0 004.4-3.8l-2 2-2.2-.6-.6-2.2z'}}],
  start: [{tag: 'path', attrs: {fill: 'currentColor', d: 'M9.5 1L3 9h4l-1 6 6.5-8h-4z'}}],
};

// menuKeydown moves focus through a menu's items with the arrow keys, Home and End; Escape and Tab close it
export function menuKeydown(e: KeyboardEvent, close: (refocus: boolean) => void) {
  const items = Array.from((e.currentTarget as HTMLElement).querySelectorAll<HTMLButtonElement>('[role="menuitem"]:not(:disabled)'));
  const i = items.indexOf(document.activeElement as HTMLButtonElement);
  const next = ({ArrowDown: (i + 1) % items.length, ArrowUp: (i - 1 + items.length) % items.length, Home: 0, End: items.length - 1} as Record<string, number>)[e.key];
  if (e.key === 'Escape' || e.key === 'Tab') {
    if (e.key === 'Escape') e.preventDefault();
    close(e.key === 'Escape');
  } else if (next !== undefined) {
    e.preventDefault();
    items[next]?.focus();
  }
}

// focusFirstItem focuses a menu's first enabled item once it has rendered
export function focusFirstItem(menu: HTMLElement | null) {
  menu?.querySelector<HTMLButtonElement>('[role="menuitem"]:not(:disabled)')?.focus();
}

// wireTargets are the nodes a wire from a node may go to: not itself, not a node it already feeds, and not one it
// runs after, which would close a loop
export function wireTargets(nodes: PipelineNode[], from: string): Set<string> {
  const byId = new Map(nodes.map((n) => [n.id, n]));
  const above = new Set<string>();
  const walk = (id: string) => {
    for (const need of byId.get(id)?.needs ?? []) {
      if (!above.has(need)) {
        above.add(need);
        walk(need);
      }
    }
  };
  walk(from);
  return new Set(nodes.filter((n) => n.id !== from && !above.has(n.id) && !n.needs?.includes(from)).map((n) => n.id));
}

// wireFocusMoves says whether focus follows a removed wire to the one now in its place: only when the graph that came
// back no longer has it (a refused or discarded removal leaves it) and focus is still on it
export function wireFocusMoves(removed: string, focused: string | undefined, wires: string[]): boolean {
  return focused === removed && !wires.includes(removed);
}

export type NodeRun = {st: string; job?: number; secs?: number};

// durationText says how long a finished node took, as the mockup writes it: 40s, 1m 12s, 2h 5m.
export function durationText(secs: number): string {
  const s = Math.floor(secs), m = Math.floor(s / 60), h = Math.floor(m / 60);
  if (h) return `${h}h ${m % 60}m`;
  return m ? `${m}m ${s % 60}s` : `${s}s`;
}

// clockText is a running node's time so far: 0:41, 12:05, 1:02:09.
export function clockText(secs: number): string {
  const s = Math.floor(secs), m = Math.floor(s / 60), h = Math.floor(m / 60);
  const pad = (n: number) => String(n).padStart(2, '0');
  return h ? `${h}:${pad(m % 60)}:${pad(s % 60)}` : `${m}:${pad(s % 60)}`;
}

// runNodeHref is where a card of the graph being edited goes while its run's results show: a node the run had opens
// with the run, on this branch (links.run) when unchanged since, else at the version that ran (links.ranAt); one added
// since opens as usual (links.node). since null: nothing can be told, so the version that ran.
export function runNodeHref(id: string, ran: ReadonlySet<string>, since: Record<string, string> | null, links: {node: string; run: string; ranAt: string}): string {
  const link = !ran.has(id) ? links.node : links.run && since && !since[id] ? links.run : links.ranAt;
  return link.replace('{node}', () => encodeURIComponent(id));
}

// traceGlyphs are the mockup's trace badges, by node status.
export const traceGlyphs: Record<string, string> = {ok: '✓', fail: '✕', run: '●', wait: '…', skip: '–', pend: '·'};

// traceSubtitle is a node's small line in a run's trace; empty keeps its usual summary, as for a finished node with no times.
export function traceSubtitle(run: NodeRun, texts: Record<string, string>): string {
  switch (run.st) {
    case 'ok': case 'fail': return run.secs ? durationText(run.secs) : '';
    case 'run': return (texts.traceRunning ?? '').replace('%s', () => clockText(run.secs ?? 0));
    case 'wait': return texts.traceWaiting ?? '';
    case 'skip': return texts.traceSkipped ?? '';
    default: return texts.traceNotStarted ?? '';
  }
}

// withElapsed moves the running nodes' clocks on by the seconds since the statuses were read; no secs is a clock at 0.
export function withElapsed(statuses: Record<string, NodeRun>, elapsed: number): Record<string, NodeRun> {
  const add = Math.max(0, Math.floor(elapsed));
  if (!add) return statuses;
  return Object.fromEntries(Object.entries(statuses).map(([id, r]) => [id, r.st === 'run' ? {...r, secs: (r.secs ?? 0) + add} : r]));
}
