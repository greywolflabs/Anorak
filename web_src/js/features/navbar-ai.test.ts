import {GET} from '../modules/fetch.ts';
import {onUserEvent} from '../modules/worker.ts';
import {initNavbarAI} from './navbar-ai.ts';

vi.mock('../modules/fetch.ts', () => ({GET: vi.fn()}));
vi.mock('../modules/worker.ts', () => ({onUserEvent: vi.fn()}));

test('the count, the title and the hidden task list\'s tab follow a task change without a reload, also in a background tab, and are gone at none', async () => {
  document.title = 'Home - Anorak';
  document.body.innerHTML = '<a class="navbar-ai">AI<span class="navbar-ai-live" data-url="/user/agents/needs-you"><span class="navbar-ai-count" data-count="2">2</span></span></a><button><span class="agent-list-tab-count"></span></button>';
  initNavbarAI();
  expect(document.title).toBe('(2) Home - Anorak');
  const live = document.querySelector('.navbar-ai-live')!;
  const tab = document.querySelector('.agent-list-tab-count')!;
  expect(tab.innerHTML).toBe(live.innerHTML);
  const taskChanged = vi.mocked(onUserEvent).mock.calls.find(([event]) => event === 'agent-tasks')![1] as () => Promise<void>;
  const answer = (html: string) => vi.mocked(GET).mockResolvedValueOnce(new Response(html));

  answer('<span class="navbar-ai-count" data-count="3">3</span>');
  await taskChanged();
  expect(GET).toHaveBeenCalledWith('/user/agents/needs-you');
  expect(live.textContent).toBe('3');
  expect(tab.querySelector('.navbar-ai-count')!.getAttribute('data-count')).toBe('3');
  expect(document.title).toBe('(3) Home - Anorak');

  vi.spyOn(document, 'hidden', 'get').mockReturnValue(true);
  answer('<span class="navbar-ai-count" data-count="1">1</span>');
  await taskChanged();
  expect(document.title).toBe('(1) Home - Anorak');

  answer('');
  await taskChanged();
  expect(live.childElementCount).toBe(0);
  expect(tab.childElementCount).toBe(0);
  expect(document.title).toBe('Home - Anorak');
});
