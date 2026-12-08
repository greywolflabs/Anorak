import {deleteTask, runCommand} from './task-commands.ts';
import type {POST} from '../../modules/fetch.ts';

const answer = (status: number, body: any, redirected = false) => Promise.resolve({ok: status < 300, status, redirected, json: () => Promise.resolve(body), text: () => Promise.resolve(body === null ? '' : JSON.stringify(body))} as Response);
const noWait = () => Promise.resolve();
const post = vi.fn<typeof POST>(); // not a mock of the fetch module, which other test files mock in the same browser at once

beforeEach(() => {
  post.mockReset();
});

test('one key across retries of answers that settle nothing, none after one that does', async () => {
  post.mockReturnValueOnce(Promise.reject(new Error('network')))
    .mockReturnValueOnce(answer(409, {error: 'in_progress'}))
    .mockReturnValueOnce(answer(200, {seq: 7, status: 'queued'}));
  expect(await runCommand('/o/r/agents/1/messages', {text: 'go'}, {wait: noWait, post})).toEqual({ok: true, seq: 7, status: 'queued'});
  const keys = post.mock.calls.map(([, opts]) => (opts!.headers as Record<string, string>)['Idempotency-Key']);
  expect(new Set(keys).size).toBe(1);

  post.mockReset().mockReturnValueOnce(answer(409, {error: 'stale', current: {after_seq: 9}}));
  expect(await runCommand('/o/r/agents/1/messages', {text: 'go'}, {wait: noWait, post})).toEqual({ok: false, error: 'stale', current: {after_seq: 9}});
  expect(post).toHaveBeenCalledTimes(1);
});

test('a session that ended sends the request to sign in, which says so', async () => {
  post.mockReturnValueOnce(answer(200, {}, true));
  expect(await runCommand('/o/r/agents/1/stop', {}, {wait: noWait, post})).toEqual({ok: false, error: 'signed_out'});
});

test('a delete answers ok or the refusal\'s code', async () => {
  post.mockReturnValueOnce(answer(200, {waiting: 2}));
  expect(await deleteTask('/o/r/agents/1/delete', {post})).toEqual({ok: true, waiting: 2});
  post.mockReturnValueOnce(answer(204, null));
  expect(await deleteTask('/o/r/agents/1/delete', {post})).toEqual({ok: true, waiting: undefined}); // an older server's
  post.mockReturnValueOnce(answer(409, {error: 'active'}));
  expect(await deleteTask('/o/r/agents/1/delete', {post})).toEqual({ok: false, error: 'active'});
  post.mockReturnValueOnce(answer(409, {error: 'pull_open'}));
  expect(await deleteTask('/o/r/agents/1/delete', {post, branch: true})).toEqual({ok: false, error: 'pull_open'});
  expect(post).toHaveBeenLastCalledWith('/o/r/agents/1/delete?branch=true');
});
