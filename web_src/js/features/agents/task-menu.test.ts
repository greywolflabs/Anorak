import {initTaskMenu} from './task-menu.ts';

const ran: string[] = [];
const setup = () => {
  document.body.innerHTML = `<div id="rows">
    <a class="row" href="#" data-rename-url="/o/r/agents/1/title">One</a>
    <a class="row" href="#">Two</a></div>`;
  const container = document.querySelector<HTMLElement>('#rows')!;
  initTaskMenu(container, '.row', (row) => [
    {label: 'Rename', run: () => { ran.push(`rename ${row.textContent}`) }},
    {label: 'Other', run: () => { ran.push('other') }},
  ]);
  return [...container.querySelectorAll<HTMLElement>('.row')];
};
const menu = () => document.querySelector('[role="menu"]');
const items = () => [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')];
const contextmenu = (el: Element, init: MouseEventInit = {}) => el.dispatchEvent(new MouseEvent('contextmenu', {bubbles: true, cancelable: true, ...init}));
const key = (name: string) => document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', {key: name, bubbles: true, cancelable: true}));
const touch = (type: string, el: Element, x = 5, y = 5) => el.dispatchEvent(new PointerEvent(type, {bubbles: true, cancelable: true, pointerType: 'touch', clientX: x, clientY: y}));

beforeEach(() => {
  ran.length = 0;
});

afterEach(() => {
  vi.useRealTimers();
});

test('a right-click on a renamable row opens its menu, whose keys move, run and close it', () => {
  const [one, two] = setup();
  expect(contextmenu(two)).toBe(true); // the browser's menu
  expect(menu()).toBeNull();

  one.focus();
  expect(contextmenu(one)).toBe(false); // the ContextMenu key: no coordinates, so under the row
  expect(items().map((el) => el.textContent)).toEqual(['Rename', 'Other']);
  expect(document.activeElement).toBe(items()[0]);
  key('ArrowDown');
  expect(document.activeElement).toBe(items()[1]);
  key('ArrowDown');
  expect(document.activeElement).toBe(items()[0]);
  key('End');
  expect(document.activeElement).toBe(items()[1]);
  key('Home');
  expect(document.activeElement).toBe(items()[0]);
  key('Escape');
  expect(menu()).toBeNull();
  expect(document.activeElement).toBe(one);

  const box = one.getBoundingClientRect();
  contextmenu(one, {clientX: box.left + 2, clientY: box.top + 2});
  key('Enter');
  expect(ran).toEqual(['rename One']);
  expect(menu()).toBeNull();
  expect(document.activeElement).toBe(one);
});

test('a long press opens the menu, and swallows only the click that ends it', () => {
  vi.useFakeTimers();
  const [one] = setup();
  let clicks = 0;
  document.addEventListener('click', (e) => {
    clicks++;
    e.preventDefault();
  });
  const click = (el: Element = one) => el.dispatchEvent(new MouseEvent('click', {bubbles: true, cancelable: true, detail: 1}));

  touch('pointerdown', one);
  touch('pointermove', one, 20, 5);
  vi.advanceTimersByTime(600);
  expect(menu()).toBeNull(); // the finger moved: a scroll
  touch('pointerdown', one);
  vi.advanceTimersByTime(499);
  touch('pointerup', one);
  vi.advanceTimersByTime(100);
  expect(menu()).toBeNull(); // a tap
  click();
  expect(clicks).toBe(1);

  touch('pointerdown', one);
  vi.advanceTimersByTime(500);
  const opened = menu();
  expect(opened).not.toBeNull();
  contextmenu(one, {clientX: 5, clientY: 5}); // Android's own long press
  expect(menu()).toBe(opened);
  touch('pointerup', one);
  click();
  expect(clicks).toBe(1);
  click();
  expect(clicks).toBe(2);
  key('Escape');

  touch('pointerdown', one);
  vi.advanceTimersByTime(500);
  touch('pointerup', one);
  vi.advanceTimersByTime(401);
  click(); // too late to be the long press's own
  expect(clicks).toBe(3);
  key('Escape');

  touch('pointerdown', one);
  vi.advanceTimersByTime(500);
  touch('pointerup', one);
  click(document.body); // it can land beside the menu, outside the list
  expect(clicks).toBe(3);
  key('Escape');
  touch('pointerdown', one);
  vi.advanceTimersByTime(500);
  touch('pointerup', one);
  touch('pointerdown', document.body); // a quick tap elsewhere has a click of its own
  click(document.body);
  expect(clicks).toBe(4);

  touch('pointerdown', one);
  vi.advanceTimersByTime(500);
  touch('pointerup', document.body); // lifted outside the list
  key('Enter'); // at once, on the menu's first item
  expect(ran).toEqual(['rename One']);
  expect(clicks).toBe(5);
  vi.advanceTimersByTime(401);
  click();
  expect(clicks).toBe(6);
});

test('an open menu holds live refreshes off its row, and Tab closes it and moves on', () => {
  const [one] = setup();
  const released = vi.fn();
  document.addEventListener('live-release', released);
  one.focus();
  contextmenu(one);
  expect(one.hasAttribute('data-live-hold')).toBe(true);
  expect(key('Tab')).toBe(true); // not prevented: the browser moves focus on from the row
  expect(menu()).toBeNull();
  expect(document.activeElement).toBe(one);
  expect(one.hasAttribute('data-live-hold')).toBe(false);
  expect(released).toHaveBeenCalledTimes(1);
  document.removeEventListener('live-release', released);
});

test('opening the menu moves focus without scrolling the page', () => {
  const [one] = setup();
  const focus = vi.spyOn(HTMLElement.prototype, 'focus');
  contextmenu(one);
  expect(document.activeElement).toBe(items()[0]);
  expect(focus.mock.contexts.at(-1)).toBe(items()[0]);
  expect(focus).toHaveBeenLastCalledWith({preventScroll: true}); // it sits at the page's top until placed
  key('Escape');
  expect(focus.mock.contexts.at(-1)).toBe(one);
  expect(focus).toHaveBeenLastCalledWith({preventScroll: true}); // nor scrolls back to a row scrolled away
  focus.mockRestore();
});
