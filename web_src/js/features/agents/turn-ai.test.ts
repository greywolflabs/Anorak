import {latestTurnAI, percent, tokens} from './turn-ai.ts';
import type {AgentEvent} from './chat-model.ts';

const ev = (seq: number, kind: string, turn: string, data: any): AgentEvent => ({seq, kind, turn, time: '', actor: {type: 'system'}, data});
const started = (seq: number, turn: string, model: string) => ev(seq, 'turn.started', turn, {identity: {engine: 'claude', model_requested: model, login: 'subscription', effort_requested: 'high'}});

test('the latest turn: what it asked for, then what the engine reported, and its context window', () => {
  const first = [started(1, 't1', 'opus'), ev(2, 'turn.completed', 't1', {claims: {model_reported: 'claude-opus-5-5', context_window: {used_tokens: 120_000, window_tokens: 200_000}}})];
  expect(latestTurnAI(first, null)).toEqual({turn: 't1', agent: 0, engine: 'claude', model: 'claude-opus-5-5', login: 'subscription', effort: 'high', server: '', running: false, context: {used: 120_000, window: 200_000}});

  const second = [...first, started(3, 't2', 'opus')];
  expect(latestTurnAI(second, null)?.context, 'none yet').toBeNull();
  expect(latestTurnAI(second, {turn: 't2', used: 30_000, window: 0})?.context, 'the window from the earlier turn on the same model').toEqual({used: 30_000, window: 200_000});
  expect(latestTurnAI(second, {turn: 't1', used: 1, window: 1})?.context, "another turn's report doesn't count").toBeNull();

  const failed = [...second, ev(4, 'turn.failed', 't2', {reason: 'context_exceeded', context_window: {used_tokens: 199_000}})];
  expect(latestTurnAI(failed, {turn: 't2', used: 30_000, window: 0})).toMatchObject({running: false, context: {used: 199_000, window: 200_000}});
  const lost = [...second, ev(4, 'turn.failed', 't2', {reason: 'host_lost'})];
  expect(latestTurnAI(lost, {turn: 't2', used: 30_000, window: 0})?.context, 'the last live report, when the end says none').toEqual({used: 30_000, window: 200_000});
  const windowless = [started(1, 't1', 'opus'), ev(2, 'turn.completed', 't1', {claims: {context_window: {used_tokens: 90_000}}})];
  expect(latestTurnAI(windowless, {turn: 't1', used: 80_000, window: 200_000})?.context, 'the live window, when the end says none').toEqual({used: 90_000, window: 200_000});
  const compacted = [...second, ev(4, 'turn.completed', 't2', {claims: {context_window: {used_tokens: 40_000, window_tokens: 200_000}}})];
  expect(latestTurnAI(compacted, {turn: 't2', used: 160_000, window: 200_000})?.context, "the end's smaller figure, after the engine compacted the session").toEqual({used: 40_000, window: 200_000});
  expect(latestTurnAI([], null)).toBeNull();
  expect(latestTurnAI([ev(1, 'turn.started', 't1', {identity: {engine: 'claude', agent: {id: 4, name: 'Go backend', engine: 'claude'}}})], null)?.agent).toBe(4);
});

test('short counts and a clamped percentage', () => {
  expect([tokens(950), tokens(12_400), tokens(999_600), tokens(1_200_000), tokens(12_000_000)]).toEqual(['950', '12k', '1M', '1.2M', '12M']);
  expect(percent({used: 122_000, window: 200_000})).toBe(61);
  expect(percent({used: 250_000, window: 200_000})).toBe(100);
  expect(percent({used: 5, window: 0})).toBeNull();
});
