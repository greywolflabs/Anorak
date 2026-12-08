import {POST} from '../../modules/fetch.ts';
import {newIdempotencyKey} from './idempotency.ts';

// The chat's operations, through the routes of routers/web/repo/agents_tasks.go, which answer as the API does.

export type CommandResult = {ok: true, seq?: number, status: string, waiting?: number, title?: string} | {ok: false, error: string, current?: Record<string, any>};

const tries = 3;

// runCommand sends one user action under one idempotency key, kept across retries of an answer that settles nothing
// (a network failure, a server error, in_progress), so a retry never acts twice
export async function runCommand(url: string, body: Record<string, any>, {wait = (ms: number) => new Promise((r) => setTimeout(r, ms)), post = POST} = {}): Promise<CommandResult> {
  const key = newIdempotencyKey();
  for (let attempt = 1; ; attempt++) {
    let error = 'failed';
    try {
      const resp = await post(url, {data: body, headers: {'Idempotency-Key': key}});
      if (resp.redirected) return {ok: false, error: 'signed_out'}; // sent to sign in
      let answer: Record<string, any> = {};
      try {
        answer = await resp.json();
      } catch {} // a refusal the web layer answered before the route
      if (resp.ok) return {ok: true, seq: answer.seq, status: answer.status, waiting: answer.waiting, title: answer.title};
      error = answer.error ?? 'failed';
      if (resp.status < 500 && error !== 'in_progress') return {ok: false, error, current: answer.current};
    } catch {} // the network: try again
    if (attempt >= tries) return {ok: false, error};
    await wait(500 * 2 ** attempt);
  }
}

// deleteTask deletes a task that runs nothing, and its branch when asked, answering the doer's waiting count after it,
// or the refusal's code
export async function deleteTask(url: string, {post = POST, branch = false} = {}): Promise<{ok: boolean, waiting?: number, error?: string}> {
  try {
    const resp = await post(branch ? `${url}?branch=true` : url);
    if (resp.redirected) return {ok: false, error: 'signed_out'};
    if (resp.ok) {
      const body = await resp.text(); // empty from an older server's 204
      return {ok: true, waiting: body ? JSON.parse(body).waiting : undefined};
    }
    return {ok: false, error: (await resp.json()).error ?? 'failed'};
  } catch {
    return {ok: false, error: 'failed'}; // the network, or a refusal the web layer answered before the route
  }
}
