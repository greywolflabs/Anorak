import {leaveBody} from './project-leave.ts';
import {GET} from '../../modules/fetch.ts';

vi.mock('../../modules/fetch.ts', () => ({GET: vi.fn()}));

test('a list asks with the texts of the task\'s kind, and says when a project\'s chat has work the project lacks', async () => {
  document.body.innerHTML = `<div data-delete-body="Code." data-complete-body="Done." data-project-delete-body="Chat." data-project-complete-body="Chat done." data-project-not-in="Not in." data-project-unknown="Unknown.">
    <a id="code"></a><a id="chat" data-project="/o/p/agents/1"></a></div>`;
  const holder = document.querySelector<HTMLElement>('div')!;
  const chat = document.querySelector<HTMLElement>('#chat')!;
  const answers = (state: string) => vi.mocked(GET).mockResolvedValueOnce(Response.json({project: {state, files: 1}}));

  expect(await leaveBody(document.querySelector('#code')!, holder, 'delete')).toBe('Code.');
  expect(GET).not.toHaveBeenCalled();
  answers('not_added');
  expect(await leaveBody(chat, holder, 'delete')).toBe('Not in. Chat.');
  expect(GET).toHaveBeenCalledWith('/o/p/agents/1/git');
  answers('added');
  expect(await leaveBody(chat, holder, 'complete')).toBe('Chat done.');
  answers('unknown');
  expect(await leaveBody(chat, holder, 'complete')).toBe('Unknown. Chat done.');
  vi.mocked(GET).mockResolvedValueOnce(new Response('', {status: 500}));
  expect(await leaveBody(chat, holder, 'complete')).toBe('Unknown. Chat done.');
  vi.mocked(GET).mockRejectedValueOnce(new Error('offline'));
  expect(await leaveBody(chat, holder, 'complete')).toBe('Unknown. Chat done.');
});
