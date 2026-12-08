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
