import {suggestionKey, type SuggestionKeyEvent} from './suggestion-keys.ts';

const press = (key: string, target: EventTarget, more: Partial<SuggestionKeyEvent> = {}): SuggestionKeyEvent => ({
  key, target, ctrlKey: false, altKey: false, metaKey: false, repeat: false, isComposing: false, defaultPrevented: false, ...more,
});

test('suggestionKey', () => {
  const page = document.createElement('div');
  page.innerHTML = '<textarea class="composer"></textarea><textarea class="other"></textarea><input type="text"><input type="checkbox"><div contenteditable="true"><span>x</span></div>';
  document.body.append(page);
  const composer = page.querySelector('.composer')!;
  const pick = (e: SuggestionKeyEvent) => suggestionKey(e, composer, 3);

  expect(pick(press('1', document.body))).toBe(0);
  expect(pick(press('3', document.body))).toBe(2);
  expect(suggestionKey(press('3', document.body), composer, 2)).toBe(-1);
  expect(pick(press('4', document.body))).toBe(-1);
  expect(pick(press('0', document.body))).toBe(-1);
  expect(pick({...press('1', document.body), shiftKey: true} as SuggestionKeyEvent)).toBe(0); // AZERTY types digits with Shift
  for (const more of [{ctrlKey: true}, {altKey: true}, {metaKey: true}, {repeat: true}, {isComposing: true}, {defaultPrevented: true}]) {
    expect(pick(press('1', document.body, more)), JSON.stringify(more)).toBe(-1);
  }

  expect(pick(press('2', composer))).toBe(1);
  expect(pick(press('2', page.querySelector('.other')!))).toBe(-1);
  expect(pick(press('2', page.querySelector('input[type=text]')!))).toBe(-1);
  expect(pick(press('2', page.querySelector('input[type=checkbox]')!))).toBe(1);
  expect(pick(press('2', page.querySelector('span')!))).toBe(-1);
  page.remove();
});
