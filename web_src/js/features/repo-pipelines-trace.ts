import {GET} from '../modules/fetch.ts';
import {withElapsed, type NodeRun} from '../components/PipelineGraph.utils.ts';

export type TraceUpdate = {done: boolean; statuses: Record<string, NodeRun>};

// pollTrace reads a running pipeline's trace every interval ms until the run is done. A refused answer (the run was
// deleted, access lost) ends it with null; a failed request or a server error is tried again on the next tick. It
// returns a stop function.
export function pollTrace(url: string, interval: number, onUpdate: (update: TraceUpdate | null) => void): () => void {
  let stopped = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const tick = async () => {
    let update: TraceUpdate | null;
    try {
      const resp = await GET(url);
      if (resp.status >= 500) throw new Error(`trace: ${resp.status}`);
      update = resp.ok ? await resp.json() : null;
    } catch {
      if (!stopped) timer = setTimeout(tick, interval);
      return;
    }
    if (stopped) return;
    onUpdate(update);
    if (update && !update.done) timer = setTimeout(tick, interval);
  };
  timer = setTimeout(tick, interval);
  return () => {
    stopped = true;
    clearTimeout(timer);
  };
}

// followTrace keeps a live trace's statuses current: read every interval ms, running nodes' clocks ticking each second
// between reads, until the run is done (onDone) or the returned stop is called.
export function followTrace(initial: Record<string, NodeRun>, url: string, interval: number, onStatuses: (statuses: Record<string, NodeRun>) => void, onDone: () => void): () => void {
  let base = initial, at = Date.now();
  const clock = setInterval(() => onStatuses(withElapsed(base, (Date.now() - at) / 1000)), 1000);
  const stopPoll = pollTrace(url, interval, (update) => {
    if (update) {
      base = update.statuses;
      at = Date.now();
      onStatuses(base);
    }
    if (update && !update.done) return;
    clearInterval(clock);
    onDone();
  });
  return () => {
    clearInterval(clock);
    stopPoll();
  };
}
