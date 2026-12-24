import {liveFragment} from './agents/live-fragment.ts';
import {initAgentsPill} from './agents-pill.ts';

vi.mock('./agents/live-fragment.ts', () => ({liveFragment: vi.fn()}));

test('each copy of the pill follows its fragment, hidden while it is empty', () => {
  document.body.innerHTML = `<a class="agents-pill-item tw-hidden" data-url="/user/agents/pill"></a><a class="agents-pill-item tw-hidden" data-url="/user/agents/pill"></a>`;
  initAgentsPill();
  expect(liveFragment).toHaveBeenCalledTimes(2);
  const [el, url, events, onMorph] = vi.mocked(liveFragment).mock.calls[0];
  expect([url, events]).toEqual(['/user/agents/pill', ['agent-connections']]);
  el.innerHTML = '<span class="agents-pill">Agents ok</span>';
  onMorph!('');
  expect(el.classList.contains('tw-hidden')).toBe(false);
  el.replaceChildren();
  onMorph!('');
  expect(el.classList.contains('tw-hidden')).toBe(true);
});
