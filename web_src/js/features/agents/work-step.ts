import {shortPath, toolKind, latestStep, stepCount, type ChatItem, type WorkRun, type WorkStep} from './chat-model.ts';
import {duration, minutes} from './agents-used.ts';
import type {SvgName} from '../../svg.ts';

// The words and icons of the agent's work in a task's chat: a run's summary line, and its steps, a sub-agent's row included.

type Texts = Record<string, string>;
type ApprovalItem = Extract<ChatItem, {type: 'approval'}>;

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const counted = (texts: Texts, key: string, n: number) => format(texts[n === 1 ? key : `${key}_n`], n);

export const statusIcons: Record<string, {icon: SvgName, color: string}> = {
  running: {icon: 'octicon-dot-fill', color: 'tw-text-blue'},
  ok: {icon: 'octicon-check', color: 'tw-text-green'},
  error: {icon: 'octicon-x', color: 'tw-text-red'},
  denied: {icon: 'octicon-circle-slash', color: 'tw-text-red'},
  unanswered: {icon: 'octicon-dot-fill', color: 'tw-text-text-light-3'},
  launched: {icon: 'octicon-dot-fill', color: 'tw-text-text-light-3'},
};

const statusWords: Record<string, string> = {unanswered: 'agents_state_none', launched: 'agents_in_background'};
export const statusWord = (status: string, texts: Texts) => texts[statusWords[status] ?? `tool_${status}`]; // for screen readers

export function workSummary(run: WorkRun, texts: Texts): string {
  const c = run.counts;
  const parts = (['read', 'edit', 'command', 'other', 'checkpoint', 'sub_agent'] as const).filter((k) => c[k]).map((k) => counted(texts, `work_${k}`, c[k]));
  const ms = run.start && run.end ? Date.parse(run.end) - Date.parse(run.start) : 0;
  if (!parts.length) return ms >= 1000 ? format(texts.thought_for, duration(ms)) : texts.step_thought;
  return [ms >= 1000 ? format(texts.work_for, duration(ms)) : texts.work, ...parts].join(' · ');
}

export function stepStatus(step: WorkStep): string {
  const i = step.item;
  if (i.type === 'tool' && i.status === 'ok' && i.sub?.launched) return 'launched';
  if (i.type === 'tool') return i.status ? (statusIcons[i.status] ? i.status : 'error') : i.over ? 'unanswered' : 'running';
  if (i.type === 'streaming') return 'running';
  if (i.type === 'approval') return i.decision === 'deny' || i.state === 'voided' ? 'denied' : 'ok';
  return '';
}

export function stepTitle(step: WorkStep): string {
  const i = step.item;
  if (i.type === 'tool') return i.title || i.tool;
  return i.type === 'approval' ? i.summary : '';
}

export function stepLabel(step: WorkStep, texts: Texts): string {
  const i = step.item;
  if (i.type === 'thinking') return texts.step_thought;
  if (i.type === 'streaming') return texts.thinking;
  if (i.type === 'approval') return `${i.tool} · ${shortPath(i.summary)}`;
  if (i.type !== 'tool') return '';
  if (i.sub) return i.sub.name || texts.agents_sub_agent;
  const title = shortPath(i.title || i.tool), kind = toolKind(i.tool);
  if (kind === 'command') return title;
  if (kind === 'mcp') {
    const [server, ...name] = i.tool.slice('mcp__'.length).split('__');
    return title === name.join('__') ? `${server} · ${title}` : `${server} · ${name.join('__')} · ${title}`;
  }
  if (kind === 'other') return title === i.tool ? title : `${i.tool} · ${title}`;
  return format(texts[`step_${kind}`], title);
}

export const stepApproval = (step: WorkStep) => (step.item.type === 'approval' ? step.item : step.approval);

const decisions = new Set(['allow_once', 'allow_task', 'allow_all', 'deny']);
const decisionKey = (a: ApprovalItem) => (decisions.has(a.decision) ? a.decision : 'deny');

export function stepTag(step: WorkStep, texts: Texts): string {
  const a = stepApproval(step);
  if (a) return texts[a.state === 'voided' ? 'tag_voided' : `tag_${decisionKey(a)}`];
  const status = step.item.type === 'tool' ? step.item.status : '';
  return status && status !== 'ok' ? texts[`tool_${status}`] ?? status : '';
}

// askedByLine names the sub-agent that asked for a step's approval, for its tag's tooltip; empty for the main agent's
export const askedByLine = (step: WorkStep, texts: Texts) => (step.askedBy && stepApproval(step) ? format(texts.approval_asked_by, stepLabel(step.askedBy, texts)) : '');

export function approvalOutcome(a: ApprovalItem, texts: Texts): string {
  if (a.state === 'voided') return format(texts.approval_voided, texts[`voided_${a.reason}`] ?? a.reason);
  return texts[`approval_${decisionKey(a)}`];
}

// subAgentLine is the line under a sub-agent's name: its kind, how long, how many steps, and while it runs its latest one
export function subAgentLine(step: WorkStep, texts: Texts, now: number): string {
  const i = step.item;
  if (i.type !== 'tool' || !i.sub) return '';
  const status = stepStatus(step), steps = counted(texts, 'agents_steps', stepCount(step));
  const parts = [texts.agents_sub_agent, i.sub.type];
  if (status === 'denied') return [...parts, texts.agents_denied].filter(Boolean).join(' · ');
  if (status === 'launched') return [...parts, texts.agents_in_background].filter(Boolean).join(' · '); // as the card: no end seen, so no time
  if (status === 'running') {
    const latest = latestStep(step);
    parts.push(duration(Math.max(0, now - Date.parse(i.time))), steps, latest ? stepLabel(latest, texts) : '');
  } else {
    parts.push(minutes(i.sub.durationMs || Date.parse(i.end) - Date.parse(i.time)), steps, status === 'unanswered' ? texts.agents_unanswered : '');
  }
  return parts.filter(Boolean).join(' · ');
}

// workingLine says what the working agent does now: how many sub-agents run, if any, and the newest running call
export function workingLine(running: number, call: WorkStep | undefined, texts: Texts): string {
  if (!running && call) return format(texts.working_on, stepLabel(call, texts));
  return [counted(texts, 'working_sub_agents', running), call ? stepLabel(call, texts) : ''].filter(Boolean).join(' · ');
}
