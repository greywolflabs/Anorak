import {GET} from '../modules/fetch.ts';
import {refreshSidePanel, swapSidePanel} from './repo-pipelines-test.ts';

vi.mock('../modules/fetch.ts', () => ({GET: vi.fn()}));

const panelHTML = (status: string, refresh: string, approval = '') => `<aside id="pb-side-run"${refresh ? ` data-pb-side-refresh="${refresh}"` : ''}>
  <div data-pb-side-status aria-live="polite">${status}</div>
  <button data-pb-side="in" class="on"></button><button data-pb-side="out"></button>
  <pre data-pb-side-pane="in">in</pre><pre data-pb-side-pane="out" class="tw-hidden">out ${status}</pre>${approval}
</aside>`;

function parse(html: string): HTMLElement {
  const box = document.createElement('div');
  box.innerHTML = html;
  return box.firstElementChild as HTMLElement;
}

// a real Response's body settles on the browser's own clock, which fake timers don't move
const answer = (html: string, status = 200) => ({ok: status < 300, status, text: () => Promise.resolve(html)}) as Response;

beforeEach(() => {
  vi.useFakeTimers();
  vi.mocked(GET).mockReset();
});

afterEach(() => {
  vi.useRealTimers();
  document.body.replaceChildren();
});

test('swapSidePanel keeps the status line and the picked tab', () => {
  const panel = parse(panelHTML('running', '/x'));
  document.body.append(panel);
  const status = panel.querySelector('[data-pb-side-status]');
  panel.querySelector<HTMLButtonElement>('[data-pb-side="out"]')!.classList.add('on');
  panel.querySelector<HTMLButtonElement>('[data-pb-side="in"]')!.classList.remove('on');
  panel.querySelector<HTMLButtonElement>('[data-pb-side="out"]')!.focus();

  swapSidePanel(panel, parse(panelHTML('done', '')));
  expect(panel.querySelector('[data-pb-side-status]')).toBe(status); // the live region stays the same element
  expect(status!.textContent).toBe('done');
  expect(panel.querySelector('[data-pb-side="out"]')!.getAttribute('aria-selected')).toBe('true');
  expect(document.activeElement).toBe(panel.querySelector('[data-pb-side="out"]')); // and the tab keeps the focus
  expect(panel.querySelector('[data-pb-side-pane="out"]')!.classList.contains('tw-hidden')).toBe(false);
  expect(panel.querySelector('[data-pb-side-pane="out"]')!.textContent).toBe('out done');
  expect(panel.hasAttribute('data-pb-side-refresh')).toBe(false); // a done panel stops refreshing
});

test('swapSidePanel keeps where the panel is scrolled to, following its end', () => {
  const tall = (lines: number) => parse(`<aside id="pb-side" style="max-height: 100px; overflow-y: auto"><pre>${'line\n'.repeat(lines)}</pre></aside>`);
  const panel = tall(40);
  document.body.append(panel);
  panel.scrollTop = panel.scrollHeight;
  swapSidePanel(panel, tall(80));
  expect(panel.scrollTop + panel.clientHeight).toBeGreaterThanOrEqual(panel.scrollHeight - 2); // a log being followed
  panel.scrollTop = 20;
  swapSidePanel(panel, tall(120));
  expect(panel.scrollTop).toBe(20);
});

test('refreshSidePanel swaps until done, past a failed request', async () => {
  const panel = parse(panelHTML('running', '/a?part=last-run'));
  document.body.append(panel);
  vi.mocked(GET)
    .mockRejectedValueOnce(new Error('offline'))
    .mockResolvedValueOnce(answer(panelHTML('still running', '/a?part=last-run')))
    .mockResolvedValueOnce(answer(panelHTML('done', '')));
  const done = refreshSidePanel(panel);
  await vi.advanceTimersByTimeAsync(4000);
  expect(panel.querySelector('[data-pb-side-status]')!.textContent).toBe('still running');
  await vi.advanceTimersByTimeAsync(4000);
  await done;
  expect(panel.querySelector('[data-pb-side-status]')!.textContent).toBe('done');
  expect(GET).toHaveBeenCalledTimes(3);
  expect(GET).toHaveBeenCalledWith('/a?part=last-run');
});

test('refreshSidePanel drops a stale answer, waits for an approval being filled in, and stops on 404', async () => {
  const card = '<div class="pb-approval"><textarea name="comment"></textarea></div>';
  const panel = parse(panelHTML('running', '/a', card));
  document.body.append(panel);
  let release!: (r: Response) => void;
  vi.mocked(GET).mockReturnValueOnce(new Promise((r) => (release = r)));
  const done = refreshSidePanel(panel);
  await vi.advanceTimersByTimeAsync(2000);
  panel.setAttribute('data-pb-side-refresh', '/b'); // the panel moved on while /a was asked for
  release(answer(panelHTML('from a', '/a')));
  await vi.advanceTimersByTimeAsync(0);
  expect(panel.querySelector('[data-pb-side-status]')!.textContent).toBe('running');

  panel.querySelector('textarea')!.value = 'looks good';
  vi.mocked(GET).mockResolvedValueOnce(answer(panelHTML('from b', '/b')));
  await vi.advanceTimersByTimeAsync(2000);
  expect(panel.querySelector('[data-pb-side-status]')!.textContent).toBe('running'); // never wipes what's typed

  vi.mocked(GET).mockResolvedValue(answer('', 404));
  await vi.advanceTimersByTimeAsync(2000);
  await done;
  expect(GET).toHaveBeenCalledTimes(3);
  expect(panel.querySelector('[data-pb-side-status]')!.textContent).toBe('running');
});
