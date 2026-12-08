import {swapTestPanel} from './repo-pipelines-test.ts';

const panelHTML = (status: string, refresh: boolean) => `<aside data-pb-test-panel${refresh ? ' data-pb-test-refresh="/x"' : ''}>
  <div data-pb-test-status aria-live="polite">${status}</div>
  <button data-pb-side="in" class="on"></button><button data-pb-side="out"></button>
  <pre data-pb-side-pane="in">in</pre><pre data-pb-side-pane="out" class="tw-hidden">out ${status}</pre>
</aside>`;

function parse(html: string): HTMLElement {
  const box = document.createElement('div');
  box.innerHTML = html;
  return box.firstElementChild as HTMLElement;
}

test('swapTestPanel keeps the status line and the picked tab', () => {
  const panel = parse(panelHTML('running', true));
  document.body.append(panel);
  const status = panel.querySelector('[data-pb-test-status]');
  panel.querySelector<HTMLButtonElement>('[data-pb-side="out"]')!.classList.add('on');
  panel.querySelector<HTMLButtonElement>('[data-pb-side="in"]')!.classList.remove('on');

  swapTestPanel(panel, parse(panelHTML('done', false)));
  expect(panel.querySelector('[data-pb-test-status]')).toBe(status); // the live region stays the same element
  expect(status!.textContent).toBe('done');
  expect(panel.querySelector('[data-pb-side="out"]')!.getAttribute('aria-selected')).toBe('true');
  expect(panel.querySelector('[data-pb-side-pane="out"]')!.classList.contains('tw-hidden')).toBe(false);
  expect(panel.querySelector('[data-pb-side-pane="out"]')!.textContent).toBe('out done');
  expect(panel.hasAttribute('data-pb-test-refresh')).toBe(false); // a done test stops refreshing
  panel.remove();
});
