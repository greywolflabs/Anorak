import {localUserSettings} from '../../modules/user-settings.ts';

// services/anorak/agents_own_host.go
export type OwnHost = {state: string, host_id?: number};
export type OwnHostError = {error: string, message: string};
export type OwnHostStep = {key: 'making' | 'installing' | 'connecting', status: 'done' | 'now' | 'todo'};

const stepKeys: OwnHostStep['key'][] = ['making', 'installing', 'connecting'];

// ownHostSteps are the steps a container getting ready shows, none in any other state
export function ownHostSteps(state: string): OwnHostStep[] {
  const now = stepKeys.indexOf(state as OwnHostStep['key']);
  if (now < 0) return [];
  return stepKeys.map((key, i) => ({key, status: i < now ? 'done' : i === now ? 'now' : 'todo'}));
}

// ownHostPolls reports a state that changes by itself, which the page asks for often
export function ownHostPolls(state: string): boolean {
  return state !== 'none' && state !== 'ready';
}

// ownHostPieces splits a text at its %[n]s arguments, which the card fills with a command or a link
export function ownHostPieces(text: string): Array<{text: string, arg?: number}> {
  const out: Array<{text: string, arg?: number}> = [];
  let last = 0;
  for (const m of text.matchAll(/%\[(\d)\]s/g)) {
    if (m.index > last) out.push({text: text.slice(last, m.index)});
    out.push({text: '', arg: Number(m[1])});
    last = m.index + m[0].length;
  }
  if (last < text.length) out.push({text: text.slice(last)});
  return out;
}

const pendingFor = 24 * 60 * 60 * 1000; // a click from days ago opens no terminal
const pendingKey = (userId: number) => `anorak-own-host-sign-in:${userId}`;

// pendingSignIn is the engine the person asked to sign in to, kept until its terminal opens, across reloads
export function pendingSignIn(userId: number): string {
  const saved = localUserSettings.getJsonObject<{engine?: unknown, at?: number}>(pendingKey(userId), {});
  return typeof saved.engine === 'string' && Date.now() - (saved.at ?? 0) < pendingFor ? saved.engine : '';
}

export function setPendingSignIn(userId: number, engine: string) {
  localUserSettings.setJsonObject(pendingKey(userId), engine ? {engine, at: Date.now()} : {});
}
