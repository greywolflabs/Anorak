import {bindThemePicker} from './theme-picker.ts';

const radio = (value: string, name: string) => `<label><input type="radio" name="theme" value="${value}" data-theme-name="${name}">${name}</label>`;
const picked = () => document.querySelector<HTMLInputElement>('input:checked')!.value;
const press = (key: string, more: KeyboardEventInit = {}) => {
  const e = new KeyboardEvent('keydown', {key, bubbles: true, cancelable: true, ...more});
  document.activeElement!.dispatchEvent(e);
  return e;
};

test('a letter picks the next theme whose name starts with it, across the cards and the list', () => {
  document.body.innerHTML = `<div id="picker">
    <div>${radio('auto', 'Auto')}${radio('dark', 'Dark')}${radio('terminal', 'Terminal')}${radio('own', 'élan')}</div>
    <a href="#help">help</a>
    <div>${radio('auto-rg', 'Auto')}${radio('dark-rg', 'Dark')}</div>
  </div>`;
  const group = document.querySelector<HTMLElement>('#picker')!;
  bindThemePicker(group);
  const first = group.querySelector<HTMLInputElement>('input')!;
  first.checked = true;
  first.focus();

  expect(press('d').defaultPrevented).toBe(true);
  expect(picked()).toBe('dark');
  expect(document.activeElement).toBe(group.querySelector('[value="dark"]'));
  press('D'); // the next one, in the list under the cards
  expect(picked()).toBe('dark-rg');
  press('d'); // and round again
  expect(picked()).toBe('dark');
  press('t');
  expect(picked()).toBe('terminal');
  press('t'); // the only match stays
  expect(picked()).toBe('terminal');
  press('É'); // an admin's own theme
  expect(picked()).toBe('own');
  press('a');
  expect(picked()).toBe('auto-rg');

  for (const e of [press('x'), press(' '), press('d', {ctrlKey: true}), press('d', {altKey: true}), press('d', {metaKey: true}), press('ArrowRight'), press('Enter')]) {
    expect(e.defaultPrevented).toBe(false);
  }
  expect(picked()).toBe('auto-rg');
  group.querySelector<HTMLElement>('a')!.focus(); // only from a radio
  expect(press('d').defaultPrevented).toBe(false);
  expect(picked()).toBe('auto-rg');
});
