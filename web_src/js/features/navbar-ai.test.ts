import {GET} from '../modules/fetch.ts';
import {onUserEvent} from '../modules/worker.ts';
import {initNavbarAI} from './navbar-ai.ts';

vi.mock('../modules/fetch.ts', () => ({GET: vi.fn()}));
vi.mock('../modules/worker.ts', () => ({onUserEvent: vi.fn()}));

test('the count follows a task change without a reload, and is gone at none', async () => {
  document.body.innerHTML = '<a class="navbar-ai">AI<span class="navbar-ai-live" data-url="/user/agents/needs-you"><span class="navbar-ai-count">2</span></span></a>';
  initNavbarAI();
  const live = document.querySelector('.navbar-ai-live')!;
  const taskChanged = vi.mocked(onUserEvent).mock.calls.find(([event]) => event === 'agent-tasks')![1] as () => Promise<void>;
  const answer = (html: string) => vi.mocked(GET).mockResolvedValueOnce(new Response(html));

  answer('<span class="navbar-ai-count">3</span>');
  await taskChanged();
  expect(GET).toHaveBeenCalledWith('/user/agents/needs-you');
  expect(live.textContent).toBe('3');

  answer('');
  await taskChanged();
  expect(live.childElementCount).toBe(0);
});
