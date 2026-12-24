// the task page's side panel bounds, the same as AgentTask.vue's grid-template-columns
export const sideMin = 300;
export const chatMin = 420;
export const handleWidth = 16;
export const expandedShare = 0.6;

export const maxSideWidth = (bodyWidth: number) => Math.max(sideMin, Math.floor(bodyWidth - chatMin - handleWidth));

export function clampSideWidth(px: number, bodyWidth: number): number {
  if (!Number.isFinite(px)) return sideMin; // whatever storage held
  return Math.min(Math.max(Math.round(px), sideMin), maxSideWidth(bodyWidth));
}

const keySteps: Record<string, number> = {ArrowLeft: 1, ArrowRight: -1}; // the panel is on the right, so Left widens it

// sideWidthKey is the width a key on the handle asks for, null for a key it doesn't handle
export function sideWidthKey(e: {key: string, shiftKey: boolean}, px: number, bodyWidth: number): number | null {
  if (e.key === 'Home') return sideMin;
  if (e.key === 'End') return maxSideWidth(bodyWidth);
  const step = keySteps[e.key];
  return step ? clampSideWidth(px + step * (e.shiftKey ? 64 : 16), bodyWidth) : null;
}

// dragWidth keeps the grab offset of the drag's start, so the panel doesn't jump to the pointer
export const dragWidth = (start: {x: number, width: number}, clientX: number, bodyWidth: number) => clampSideWidth(start.width + start.x - clientX, bodyWidth);

// a file opens beside the chat only when the panel can grow past its minimum, else full screen
export const fileHasRoom = (bodyWidth: number) => maxSideWidth(bodyWidth) > sideMin;

// the width Expand gives the panel
export const expandedWidth = (bodyWidth: number) => clampSideWidth(expandedShare * bodyWidth, bodyWidth);

// the Preview tab's width: the share Expand gives until the person drags it, for this page only
export const previewWidth = (px: number | null, bodyWidth: number) => (px === null ? expandedWidth(bodyWidth) : clampSideWidth(px, bodyWidth));

// opening a file expands the panel when that gives the file more room than the panel has, and remembers it did, so
// closing the file narrows it again; a panel the person already widened as far, or further, stays as they set it
export function openFileWidth(s: {px: number, expanded: boolean, widened: boolean, bodyWidth: number}): {expanded: boolean, widened: boolean} {
  if (s.expanded || expandedWidth(s.bodyWidth) <= s.px) return {expanded: s.expanded, widened: s.widened};
  return {expanded: true, widened: true};
}

// closing the file undoes only the file's own widening; any change of width by the person meanwhile cleared widened
export const closeFileWidth = (s: {expanded: boolean, widened: boolean}) => ({expanded: s.expanded && !s.widened, widened: false});
