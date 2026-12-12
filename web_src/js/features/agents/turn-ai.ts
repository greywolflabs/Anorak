import type {AgentEvent} from './chat-model.ts';

export type ContextWindow = {used: number, window: number};
export type LiveContext = {turn: string, used: number, window: number};
export type TurnAI = {
  turn: string, agent: number, engine: string, model: string, login: string, effort: string, server: string, // agent: the copy's ID, 0 for none or a one-off model; server: the model server it runs on
  running: boolean, context: ContextWindow | null,
};

const windowKey = (engine: string, model: string) => `${engine}\n${model}`;

// latestTurnAI is the latest turn's, or null before any; a live report counts only for its own turn, and stands when the
// turn ends without one. A window the engine hasn't said yet comes from an earlier turn on the same engine and model.
export function latestTurnAI(events: AgentEvent[], live: LiveContext | null): TurnAI | null {
  const windows = new Map<string, number>();
  let ai: TurnAI | null = null;
  let asked = '';
  const learn = (turn: TurnAI, cw: any): ContextWindow | null => {
    if (!cw || typeof cw.used_tokens !== 'number') return turn.context;
    const window = cw.window_tokens || turn.context?.window || 0;
    if (window > 0) windows.set(windowKey(turn.engine, asked), window);
    return {used: cw.used_tokens, window};
  };
  for (const e of events) {
    const d = e.data ?? {};
    if (e.kind === 'turn.started') {
      const id = d.identity ?? {};
      asked = id.model_requested ?? '';
      const own = e.turn && live?.turn === e.turn ? {used: live.used, window: live.window} : null;
      ai = {turn: e.turn ?? '', agent: id.agent?.id ?? 0, engine: id.engine ?? '', model: asked, login: id.login ?? '', effort: id.effort_requested ?? '', server: id.model_server ?? '', running: true, context: own};
    } else if (ai && e.turn === ai.turn && e.kind === 'turn.completed') {
      const claims = d.claims ?? {};
      ai.model = claims.model_reported || ai.model;
      ai.effort = claims.effort_reported || ai.effort;
      ai.running = false;
      ai.context = learn(ai, claims.context_window);
    } else if (ai && e.turn === ai.turn && e.kind === 'turn.failed') {
      ai.running = false;
      ai.context = learn(ai, d.context_window);
    }
  }
  if (!ai) return null;
  if (ai.context && !ai.context.window) ai = {...ai, context: {...ai.context, window: windows.get(windowKey(ai.engine, asked)) ?? 0}};
  return ai;
}

export function tokens(n: number): string {
  if (n >= 999_500) return `${(n / 1_000_000).toFixed(n >= 9_950_000 ? 0 : 1).replace(/\.0$/, '')}M`;
  if (n >= 1000) return `${Math.round(n / 1000)}k`;
  return String(n);
}

export function percent(c: ContextWindow): number | null {
  if (!c.window) return null;
  return Math.max(0, Math.min(100, Math.round(c.used / c.window * 100)));
}
