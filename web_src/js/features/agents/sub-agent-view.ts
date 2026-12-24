import {agentLabel, duration, ranFor, type SubAgent} from './agents-used.ts';
import {engineName, modelLabel} from './agent-profiles.ts';
import {isOmitted, stepCount, type ChatItem, type WorkStep} from './chat-model.ts';
import type {EngineChoices} from './model-choices.ts';
import {tokens} from './turn-ai.ts';
import {statusIcons, stepStatus} from './work-step.ts';
import type {SvgName} from '../../svg.ts';

// A sub-agent opened next to the task's chat. What it was asked, did and answered come from its step in the chat, which
// follows the live feed; the server's answer adds what the page can't know, and stands in until the history is in.

type Texts = Record<string, string>;

// what `<task>/sub-agents/<seq>` answers, routers/web/repo/agents_used.go
export type SubAgentDetail = {
  sub_agent: SubAgent & {model_source: '' | 'ran' | 'asked'},
  asked: {prompt: string, state: 'given' | 'not_given' | 'omitted'},
  answered: {status: string, output: string, omitted_bytes: number} | null,
  answer_html: string, // empty when the text shows as it is
};
export type SubAgentStory = {
  name: string, type: string, engine: string, status: string,
  asked: string, askedState: SubAgentDetail['asked']['state'],
  answer: string, html: string, answerLeftOut: boolean, cutBytes: number,
};
export type Fact = {key: string, text: string, tip?: string, icon?: SvgName, color?: string, opens?: number};

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));

export function story(step: WorkStep | undefined, detail: SubAgentDetail | null): SubAgentStory | null {
  const row = detail?.sub_agent, answered = detail?.answered;
  if (!step) {
    if (!detail || !row) return null;
    const answer = answered?.output ?? '';
    return {
      name: row.name, type: row.type, engine: row.engine, status: row.status, asked: detail.asked.prompt, askedState: detail.asked.state,
      answer, html: detail.answer_html, answerLeftOut: isOmitted(answer), cutBytes: answered?.omitted_bytes ?? 0,
    };
  }
  const item = step.item as Extract<ChatItem, {type: 'tool'}>, sub = item.sub!;
  return {
    name: sub.name, type: sub.type, engine: sub.engine || (row?.engine ?? ''), status: stepStatus(step), asked: sub.asked, askedState: sub.askedState,
    answer: item.output, html: answered?.output === item.output ? detail!.answer_html : '', answerLeftOut: isOmitted(item.output), cutBytes: item.omitted,
  };
}

// facts are the short lines under the name, each left out when unknown
export function facts(step: WorkStep | undefined, detail: SubAgentDetail | null, texts: Texts, choices: EngineChoices[], now: number, starterName: string): Fact[] {
  const s = story(step, detail);
  if (!s) return [];
  const row = detail?.sub_agent, item = step?.item as Extract<ChatItem, {type: 'tool'}> | undefined;
  const engine = engineName(s.engine), reported = format(texts.agents_reported, engine);
  const out: Fact[] = [
    {key: 'state', text: {denied: texts.agents_denied, launched: texts.agents_in_background}[s.status] ?? texts[`agents_state_${{running: 'running', ok: 'ok', error: 'failed'}[s.status] ?? 'none'}`], ...statusIcons[s.status]},
    {key: 'kind', text: [texts.agents_sub_agent, s.type].filter(Boolean).join(' · ')},
  ];

  const model = row?.model ? modelLabel({engine: s.engine, model: row.model, effort: '', model_server: '', model_server_source: ''}, choices, '') : '';
  const ai = [engine, model].filter(Boolean).join(' · ');
  if (ai) out.push({key: 'model', text: model && row!.model_source === 'asked' ? format(texts.agents_asked_for, ai) : ai});

  if (s.status !== 'denied') {
    const claimedMs = item?.sub?.durationMs || row?.duration_ms || 0;
    const ran = item ? ranFor({status: s.status, started: item.time, ended: item.end || null, duration_ms: claimedMs} as SubAgent, now) : ranFor(row!, now);
    if (s.status !== 'launched') out.push({key: 'time', text: duration(Math.max(0, ran)), tip: claimedMs && s.status !== 'running' ? reported : undefined}); // no end seen

    const held = step ? stepCount({...step, item: {...step.item, sub: undefined} as ChatItem}) : row!.steps; // what the journal holds
    const steps = held || item?.sub?.steps || row?.steps_claimed || 0;
    out.push({key: 'steps', text: format(texts[steps === 1 ? 'agents_steps' : 'agents_steps_n'], steps), tip: steps > held ? reported : undefined});
  }
  if (row?.tokens) out.push({key: 'tokens', text: format(texts.agents_tokens, tokens(row.tokens)), tip: reported});

  if (row?.parent_seq) out.push({key: 'starter', text: starterName ? format(texts.agents_started_by_sub, starterName) : texts.agents_started_by_another, opens: row.parent_seq});
  else if (row) out.push({key: 'starter', text: format(texts.agents_started_by, agentLabel(row.turn_agent, texts, engineName), row.turn)});
  return out;
}

export const storyName = (s: SubAgentStory | null, texts: Texts) => s?.name || texts.agents_sub_agent;

// the page's address, ?sub=<seq>
export type SubAddress = {seq: number | null, wrong: boolean};
export function subInAddress(search: string): SubAddress {
  const value = new URLSearchParams(search).get('sub');
  if (value === null) return {seq: null, wrong: false};
  const seq = /^[1-9]\d{0,14}$/.test(value) ? Number(value) : null;
  return {seq, wrong: seq === null};
}

// addressOf is the page's address with a sub-agent open, or none: a file shares its place, so it goes, and the rest stays
export function addressOf(href: string, seq: number | null): string {
  const url = new URL(href);
  url.searchParams.delete('file');
  if (seq === null) url.searchParams.delete('sub');
  else url.searchParams.set('sub', String(seq));
  return url.href;
}
