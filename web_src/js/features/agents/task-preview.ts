// the Preview tab of the task page (docs/anorak/agents.md, "Preview (planned)")

// the task's app, as its journal tells it: the current run, or the last one
export type TaskApp = {run: string, state: string, ports?: number[], path?: string, source: string, reason?: string, status?: string, ended?: string, mine: boolean};
// the switches, as the task page reads them: absent when Preview is off for the instance, which shows no tab
// idle is after how many minutes nobody looked an app is stopped, reopen the port of an app in the driver's Terminal whose
// preview was stopped, to open it again
export type TaskPreview = {off?: 'repo' | 'host', idle?: number, reopen?: number, real_page?: boolean}; // real_page: a preview domain offers the Real page

export const maxBarPorts = 4; // the bar's list; the host reports up to 8
export const phoneWidth = 375;
export const lookEvery = 20_000; // the idle rule's heartbeat while the tab is open and visible, which also says when the agent host is gone
export const crashLines = 40;

export type PreviewView = 'off' | 'lock' | 'none' | 'app' | 'crashed' | 'stopped';

// previewView is what the Preview tab shows: why nothing can be opened, the lock for anyone but the driver while an app
// runs, no app, the app, or how the last one ended
export function previewView(preview: TaskPreview, app: TaskApp | undefined, drives: boolean): PreviewView {
  if (preview.off) return 'off';
  if (app?.state === 'running') return drives && app.mine ? 'app' : 'lock';
  if (app?.state === 'crashed') return 'crashed';
  return ['stopped', 'exited'].includes(app?.state ?? '') ? 'stopped' : 'none';
}

// crashText is the text that says how the app crashed: an exit status, the signal that ended it, or lost
export function crashText(status: string | undefined): string {
  if (!status || status === '1') return 'preview_crashed_when';
  if (status === 'lost') return 'preview_crashed_when_lost';
  return /^-?\d+$/.test(status) ? 'preview_crashed_when_code' : 'preview_crashed_when_signal';
}

// stoppedText is the text that says why the app was stopped, spoken to its driver or about them
export function stoppedText(app: TaskApp, yours: boolean): string {
  if (app.state === 'exited') return app.source === 'terminal' ? 'preview_stopped_exited_terminal' : 'preview_stopped_exited';
  const reason = app.reason ?? 'host_stopped';
  return `preview_stopped_${reason}${yours && ['driver', 'access_revoked'].includes(reason) ? '_you' : ''}`;
}

// idleTime is the idle rule's time as the text that names it and its number
export function idleTime(minutes = 120): [text: string, n: number] {
  if (minutes === 60) return ['preview_time_hour', 1];
  if (minutes === 120) return ['preview_time_two_hours', 2];
  return minutes % 60 ? ['preview_time_minutes', minutes] : ['preview_time_hours', minutes / 60];
}

// fenced is an app's output as a code block, whatever backticks it holds
export function fenced(output: string): string {
  const longest = Math.max(2, ...Array.from(output.matchAll(/`+/g), (m) => m[0].length));
  const fence = '`'.repeat(longest + 1);
  return `${fence}\n${output}\n${fence}`;
}

export const appRunning = (app: TaskApp | undefined) => app?.state === 'running';

// the folded line a page too narrow for the side panel shows above the chat while Preview is on, which opens the Preview
// full screen in whatever state it is: its text, and the dot's look (none: no dot)
export type PreviewLine = {
  text: 'preview_line_running' | 'preview_line_no_port' | 'preview_line_only' | 'preview_line_none' | 'preview_line_off' | 'preview_line_crashed' | 'preview_line_stopped',
  dot: '' | 'bad' | 'off' | 'none',
};
export function previewLine(preview: TaskPreview | undefined, app: TaskApp | undefined, drives: boolean): PreviewLine | null {
  if (!preview) return null;
  switch (previewView(preview, app, drives)) {
    case 'off': return {text: 'preview_line_off', dot: 'none'};
    case 'lock': return {text: 'preview_line_only', dot: ''};
    case 'none': return {text: 'preview_line_none', dot: 'none'};
    case 'app': return {text: app!.ports?.length ? 'preview_line_running' : 'preview_line_no_port', dot: ''};
    case 'crashed': return {text: 'preview_line_crashed', dot: 'bad'};
    case 'stopped': return {text: 'preview_line_stopped', dot: 'off'};
  }
}

// barPorts are the ports the bar offers, the run's first ones
export const barPorts = (app: TaskApp | undefined) => (app?.ports ?? []).slice(0, maxBarPorts);

// validPath mirrors the pass endpoint's: the app's own path, never another site's or the preview's reserved one
export function validPath(p: string): boolean {
  return p.length <= 2048 && p.startsWith('/') && !p.startsWith('//') && !p.startsWith('/\\') && !p.startsWith('/__anorak/') &&
    Array.from(p).every((c) => c.charCodeAt(0) >= 0x20 && c.charCodeAt(0) !== 0x7f);
}

// keptPort is the port to show: the one picked while the run still listens on it, else the run's first
export const keptPort = (port: number, ports: number[]) => (ports.includes(port) ? port : ports[0] ?? 0);

// stillServes says whether the run and port a pass was asked for are still the app's, so its answer may be used
export const stillServes = (app: TaskApp | undefined, run: string, port: number) =>
  app?.state === 'running' && app.run === run && (app.ports ?? []).includes(port);

// firstPath is where a run's preview opens: the page the agent named, else the top
export const firstPath = (app: TaskApp | undefined) => (app?.path && validPath(app.path) ? app.path : '/');

// appAddress is the app's own address on the agent host, which Copy address copies: never a way in from a browser
export const appAddress = (port: number, path: string) => `http://localhost:${port}${path}`;

export type AppCardLook = 'running' | 'locked' | 'stopped' | 'crashed';

// appCardLook is how a card of a run looks: only the task's current run, while it runs, acts; its driver opens it, and
// everyone else sees the lock
export function appCardLook(run: string, ended: string, app: TaskApp | undefined, drives: boolean): AppCardLook {
  if (app?.run === run && app.state === 'running') return drives && app.mine ? 'running' : 'locked';
  if (ended === 'crashed' || (app?.run === run && app.state === 'crashed')) return 'crashed';
  return 'stopped';
}

// the open tab, the width and Show the real page instead, kept per task in the browser, for the tasks opened last
export type PanelSetting = {tab?: 'details' | 'preview', phone?: boolean, real?: boolean};
export const panelSettingsKey = 'agents-side-panel';
const keptTasks = 50;

export function keepPanelSetting(all: Record<string, PanelSetting>, task: string, setting: PanelSetting): Record<string, PanelSetting> {
  const rest = Object.entries(all).filter(([k]) => k !== task).slice(-(keptTasks - 1));
  return Object.fromEntries([...rest, [task, setting]]);
}

// PassGate drops a pass's answer that came after something newer was asked, or after what it was for changed
export class PassGate {
  private asked = 0;
  next(): number {
    return ++this.asked;
  }
  current(n: number): boolean {
    return n === this.asked;
  }
}
