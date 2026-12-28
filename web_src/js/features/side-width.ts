// the bounds of a resizable side beside a page's main column, the same as the CSS that draws it (agents.css,
// pipelines-builder.css) and the first-paint scripts (workspace_start.tmpl, pipelines/side_start.tmpl)
export const sideMin = 200;
const sideCap = 560;
const collapseBelow = sideMin - 80; // a drag that far past the narrowest hides the side

export type Side = 'left' | 'right';

// a side's saved width and hidden flag, kept per browser
export type SideSettings = {widthKey: string; collapsedKey: string; def: number};

export const agentsSidebar: SideSettings = {widthKey: 'agents-sidebar-width', collapsedKey: 'agents-sidebar-collapsed', def: 260};
export const pipelinesList: SideSettings = {widthKey: 'pipelines-list-width', collapsedKey: 'pipelines-list-collapsed', def: 280};
export const pipelinesSide: SideSettings = {widthKey: 'pipelines-side-width', collapsedKey: 'pipelines-side-collapsed', def: 300};
export const pipelinesNodeSide: SideSettings = {widthKey: 'pipelines-node-side-width', collapsedKey: 'pipelines-node-side-collapsed', def: 400}; // a node page's side shows other things than Files': a step's form needs the room
export const pipelinesSideTab = 'pipelines-side-tab';
export const pipelinesMainMin = 480; // the graph keeps this much between the two sides
export const sideHandle = 16; // a resize handle's width
export const pipelinesDrawerBelow = pipelinesMainMin + 2 * (sideMin + sideHandle); // narrower, the right side is a drawer

// maxSideWidth is the widest a side may be in room px
export const maxSideWidth = (room: number) => Math.max(sideMin, Math.min(sideCap, Math.floor(room)));

export function clampSideWidth(px: number, room: number, def: number): number {
  const want = Number.isFinite(px) ? px : def; // whatever storage held
  return Math.min(Math.max(Math.round(want), sideMin), maxSideWidth(room));
}

// the AI workspace's task list takes at most half the workspace
export const agentsSidebarRoom = (workspaceWidth: number) => workspaceWidth / 2;

// beside a page that is no AI page the list shows from a window this wide and leaves the page pageMin, as agents.css;
// the pipeline builder has two sides of its own to keep
const besideList = {from: 1100, pageMin: 784};
const besideBuilder = {from: 1400, pageMin: 1084};
export const besidePage = (page: Element) => (page.querySelector('.pb-ws') ? besideBuilder : besideList);
export const besideListRoom = (pageWidth: number, pageMin: number) => Math.min(agentsSidebarRoom(pageWidth), pageWidth - pageMin - sideHandle);

// pipelinesFree is the room both sides share beside the graph and their shown handles
export const pipelinesFree = (workspaceWidth: number, listShown: boolean, sideShown: boolean) => workspaceWidth - pipelinesMainMin - (listShown ? sideHandle : 0) - (sideShown ? sideHandle : 0);
// the right side gets the room the list leaves, so a narrower window or a wider list squeezes it first
export const pipelinesListRoom = (free: number, sideShown: boolean) => free - (sideShown ? sideMin : 0);
export const pipelinesSideRoom = (free: number, listWidth: number) => free - listWidth;

// pipelinesWidths is how wide the list and the right side show, from their saved widths; null is a side that's hidden
// or a drawer
export function pipelinesWidths(workspaceWidth: number, list: number | null, side: number | null): {list: number, side: number} {
  const free = pipelinesFree(workspaceWidth, list !== null, side !== null);
  const l = list === null ? 0 : clampSideWidth(list, pipelinesListRoom(free, side !== null), pipelinesList.def);
  const s = side === null ? 0 : clampSideWidth(side, pipelinesSideRoom(free, l), pipelinesSide.def);
  return {list: l, side: s};
}

const keySteps: Record<string, number> = {ArrowRight: 1, ArrowLeft: -1};
const grows = (side: Side) => (side === 'left' ? 1 : -1); // a right side widens as its handle moves left

// sideWidthKey is the width a key on the handle asks for, null for a key it doesn't handle
export function sideWidthKey(e: {key: string, shiftKey: boolean}, px: number, room: number, side: Side, def: number): number | null {
  if (e.key === 'Home') return sideMin;
  if (e.key === 'End') return maxSideWidth(room);
  const step = keySteps[e.key];
  return step ? clampSideWidth(px + grows(side) * step * (e.shiftKey ? 64 : 16), room, def) : null;
}

// a drag keeps its grab offset, so the side doesn't jump to the pointer
type DragStart = {x: number, width: number};
const dragged = (start: DragStart, clientX: number, side: Side) => start.width + grows(side) * (clientX - start.x);
export const dragSideWidth = (start: DragStart, clientX: number, room: number, side: Side, def: number) => clampSideWidth(dragged(start, clientX, side), room, def);
export const dragCollapses = (start: DragStart, clientX: number, side: Side) => dragged(start, clientX, side) < collapseBelow;
