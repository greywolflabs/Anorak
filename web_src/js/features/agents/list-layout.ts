import {POST} from '../../modules/fetch.ts';
import {confirmModal} from '../comp/ConfirmModal.ts';
import {layoutText, moveShown, saveQueue} from './side-layout.ts';
import {startSideDrag} from './side-drag.ts';

type ListKind = 'links' | 'pins' | 'repos' | 'sections';
type ListChange = {kind: 'move', list: 'sections', names: string[]} | {kind: 'move', list: 'pins' | 'repos', ids: number[]} | {kind: 'reset', side: 'list'};

// what moves in the list: the things of a list sit in one element, one for each open repository's links and one for all
// of any other kind, and a press on a thing's handle drags it. Projects and the tasks Anorak sorts are none of them
const lists: Record<ListKind, {within: string, item: string, handle: string, id: string}> = {
  links: {within: '.agent-sidebar-links', item: 'a', handle: '.agent-sidebar-links > a', id: 'data-link'},
  pins: {within: '.agent-sidebar-pins', item: '.agent-sidebar-pinned', handle: '.agent-sidebar-pinned', id: 'data-pin'},
  repos: {within: '.agent-sidebar-repos', item: '.agent-sidebar-repo-group', handle: '.agent-sidebar-repos .agent-sidebar-repo-line', id: 'data-repo'},
  sections: {within: '.agent-sidebar-sections', item: '.agent-sidebar-section', handle: '.agent-sidebar-section > .agent-sidebar-head', id: 'data-section'},
};
const kinds = Object.keys(lists) as ListKind[];

type Thing = {kind: ListKind, el: HTMLElement, list: Element}; // list: what it moves in
type Order = {all: Map<Element, HTMLElement[]>, repos: boolean, own: boolean}; // all: each list's things, repos: in the person's order, own: anything Reset puts back is
type Save = {url: string, data: ListChange | URLSearchParams, after: Order};

// arrange puts a list in an order by moving the others around the one that keeps the focus and the finger on it
function arrange(order: HTMLElement[], stays: Element | null) {
  const all = order.filter((el) => el.isConnected);
  const at = Math.max(all.findIndex((el) => el.contains(stays)), 0);
  all[at]?.before(...all.slice(0, at));
  all[at]?.after(...all.slice(at + 1));
}

// initListLayout puts the task list's sections, the pinned tasks and the repositories in the person's own order
//, and an open repository's links: a mouse drags a section by its
// title, a pinned task or a repository by its line and a link by itself at any time; a finger and the arrow keys move
// them by their dots, a link by itself, while Customize is open. The server draws the saved order, so a drag holds the
// rows' refresh, and one that changed something holds it until its save is answered. Customize and its lines sit outside
// the refreshed rows. It gives the calls to make after a refresh, with the id that had the focus, and as the search box
// fills or empties.
export function initListLayout(sidebar: HTMLElement, rows: HTMLElement, refresh: (invalidate?: boolean) => Promise<void>) {
  const foot = sidebar.querySelector<HTMLElement>('.agent-sidebar-cz')!;
  const customize = foot.querySelector<HTMLButtonElement>('.agent-sidebar-customize')!;
  const reset = foot.querySelector<HTMLButtonElement>('.agent-sidebar-reset')!;
  const why = foot.querySelector<HTMLElement>('#agent-sidebar-cz-why')!;
  const notSaved = foot.querySelector<HTMLElement>('.agent-sidebar-not-saved')!;
  const linkKeys = foot.querySelector<HTMLElement>('#agent-sidebar-link-keys')!;
  const said = sidebar.querySelector<HTMLElement>('.agent-sidebar-said')!;
  const text = (name: string) => foot.getAttribute(`data-${name}`)!;
  const say = (line: string) => { said.textContent = said.textContent === line ? `${line} ` : line }; // the same line twice is read twice
  const editing = () => sidebar.classList.contains('editing');
  const searching = () => sidebar.classList.contains('searching');
  new ResizeObserver(() => sidebar.style.setProperty('--agent-sidebar-foot', `${foot.offsetHeight}px`)).observe(foot); // a focused row scrolls clear of it, however it wraps

  const sections = () => rows.querySelector<HTMLElement>(lists.sections.within)!;
  const itemsOf = (within: Element, kind: ListKind) => Array.from(within.querySelectorAll<HTMLElement>(`:scope > ${lists[kind].item}`));
  const visible = (els: HTMLElement[]) => els.filter((el) => editing() || !el.classList.contains('ghost')); // an empty section shows in Customize alone
  const all = ({kind, list}: Thing) => itemsOf(list, kind);
  const shown = (thing: Thing) => visible(all(thing));
  const nameOf = (el: Element) => el.getAttribute('data-name') ?? el.textContent.trim();
  const thingAt = (target: Element): Thing | null => {
    const kind = kinds.find((k) => target.closest(lists[k].handle));
    if (!kind) return null;
    const el = target.closest<HTMLElement>(lists[kind].item)!;
    return {kind, el, list: el.parentElement!};
  };
  const keyOf = (target: Element) => target.closest(`.agent-sidebar-grip, ${lists.links.handle}`); // what a finger and the arrow keys move a thing by: its dots, or the link itself
  const words = () => rows.querySelector<HTMLElement>('.agent-sidebar-order')!;
  const read = (): Order => ({
    all: new Map(kinds.flatMap((kind) => Array.from(rows.querySelectorAll(lists[kind].within), (within) => [within, itemsOf(within, kind)] as const))),
    repos: words().classList.contains('mine'), own: sections().classList.contains('mine'),
  });
  const markRepos = (mine: boolean) => {
    words().classList.toggle('mine', mine);
    words().textContent = words().getAttribute(mine ? 'data-own' : 'data-automatic')!;
  };
  const placeAt = (thing: Thing, to: number) => { // the empty sections that don't show keep their places, as the server keeps them
    const {el} = thing;
    const now = all(thing);
    const order = moveShown(now, visible(now).filter((x) => x !== el).toSpliced(to, 0, el));
    if (order.some((x, i) => x !== now[i])) arrange(order, el);
  };

  let settled: Order | null = null; // while saves are on their way, the list as the last one that landed left it
  let drag: {el: HTMLElement, stop: () => void} | null = null;
  let answered: {failed: boolean} | null = null; // an answer that came during a press waits for its end
  let resetting = false; // until Anorak's order is drawn, a move would save the old one again
  const hold = () => sections().setAttribute('data-live-hold', '');
  const letGo = (invalidate: boolean) => {
    sections().removeAttribute('data-live-hold');
    refresh(invalidate);
  };
  const settle = (failed: boolean) => {
    if (failed) resetting = false;
    if (failed && settled) {
      for (const order of settled.all.values()) arrange(order, document.activeElement);
      markRepos(settled.repos);
      sections().classList.toggle('mine', settled.own);
    }
    settled = null;
    letGo(true);
  };
  const post = async ({url, data, after}: Save) => {
    const resp = await POST(url, {data});
    if (!resp.ok || resp.redirected) return null;
    settled = after;
    return true as const;
  };
  const queue = saveQueue(post, () => Promise.resolve(null), (_, failed) => {
    if (failed) {
      notSaved.classList.remove('tw-hidden');
      say(notSaved.textContent.trim());
    }
    if (drag) answered = {failed};
    else settle(failed);
  });
  const send = (data: Save['data'], before: Order, url = text('url')) => {
    notSaved.classList.add('tw-hidden');
    settled ??= before;
    hold();
    queue.send({url, data, after: read()});
  };
  const sendOrder = (thing: Thing, before: Order) => {
    const {kind, list} = thing;
    const ids = shown(thing).map((x) => x.getAttribute(lists[kind].id)!);
    if (kind === 'links') { // saved with the ticks of the repository's "+"
      send(new URLSearchParams({order: ids.join(',')}), before, list.querySelector('.agent-sidebar-setup')!.getAttribute('data-setup-url')!);
      return;
    }
    if (kind === 'repos') markRepos(true);
    sections().classList.add('mine');
    send(kind === 'sections' ? {kind: 'move', list: kind, names: ids} : {kind: 'move', list: kind, ids: ids.map(Number)}, before);
  };

  rows.addEventListener('pointerdown', (e) => {
    if (e.button || e.ctrlKey || drag || resetting || searching()) return; // Ctrl+click is a Mac's right-click; startSideDrag ends a drag on a second finger
    const target = e.target as Element;
    const thing = thingAt(target);
    if (!thing || target.closest('.agent-sidebar-repo-tile, .agent-sidebar-repo-new')) return;
    if (e.pointerType === 'touch' && !(editing() && keyOf(target))) return; // elsewhere a finger scrolls
    const {kind, el} = thing;
    if (kind === 'pins' && el.querySelector('[data-live-hold]')) return; // being renamed, or its menu is open
    let before = read();
    const moved = () => shown(thing).some((x, i) => x !== visible(before.all.get(thing.list)!)[i]);
    drag = {el, stop: startSideDrag(e, {
      start() {
        thing.list = el.parentElement!; // a refresh may have come since the press
        before = read();
        hold();
        el.classList.add('drag');
      },
      place(y, x) {
        let to = 0;
        for (const other of shown(thing)) {
          if (other === el) continue;
          const r = other.getBoundingClientRect();
          if (kind === 'links' ? r.bottom < y || (r.top <= y && r.left + r.width / 2 < x) : r.top + r.height / 2 < y) to++; // links stand in rows
        }
        placeAt(thing, to);
        if (kind === 'repos') markRepos(before.repos || moved());
      },
      end(put, dragged) {
        drag = null;
        const answer = answered;
        answered = null;
        if (answer && !answer.failed) settled = null;
        el.classList.remove('drag');
        if (dragged && put && !answer?.failed && moved()) {
          sendOrder(thing, before);
          return;
        }
        if (dragged) {
          arrange(before.all.get(thing.list)!, el);
          if (kind === 'repos') markRepos(before.repos);
        }
        if (answer) settle(answer.failed);
        else if (dragged && !queue.busy) letGo(false);
      },
      scroller: () => sidebar,
    })};
  });

  rows.addEventListener('contextmenu', (e) => { // a finger held on a link before it drags it opens no menu
    if (drag?.el.matches(lists.links.handle)) e.preventDefault();
  });

  rows.addEventListener('keydown', (e) => {
    const target = e.target as Element;
    if (!editing() || keyOf(target) !== target || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return; // Alt+Left goes back a page
    const thing = thingAt(target)!;
    const by = (thing.kind === 'links' ? ['ArrowLeft', 'ArrowRight'] : ['ArrowUp', 'ArrowDown']).indexOf(e.key);
    if (by < 0) return;
    e.preventDefault();
    if (drag || resetting) return;
    const before = read();
    const among = shown(thing);
    const to = among.indexOf(thing.el) + (by ? 1 : -1);
    if (to < 0 || to >= among.length) {
      say(layoutText(text(to < 0 ? 'first' : 'last'), nameOf(thing.el)));
      return;
    }
    placeAt(thing, to);
    target.scrollIntoView({block: 'nearest'});
    say(layoutText(text('place'), nameOf(thing.el), to + 1, among.length));
    sendOrder(thing, before);
  });

  const setEditing = (on: boolean) => {
    sidebar.classList.toggle('editing', on);
    customize.classList.toggle('on', on);
    customize.querySelector('span')!.textContent = customize.getAttribute(on ? 'data-done' : 'data-customize')!;
    reset.classList.toggle('tw-hidden', !on);
    linkKeys.textContent = on ? text('link-keys') : '';
  };
  customize.addEventListener('click', () => {
    if (!searching()) setEditing(!editing());
  });
  reset.addEventListener('click', async () => {
    if (resetting || (read().own && !await confirmModal({header: text('reset-header'), content: text('reset-body')})) || resetting) return; // one began meanwhile
    resetting = true;
    send({kind: 'reset', side: 'list'}, read()); // Anorak's order comes with the refresh
    say(text('reset-done'));
  });
  sidebar.addEventListener('keydown', (e) => { // from anywhere in the list, unless something in it took the key
    if (e.key !== 'Escape' || !editing() || e.defaultPrevented) return;
    e.preventDefault();
    e.stopPropagation(); // the drawer stays open
    setEditing(false);
    customize.focus();
  });

  return {
    morphed(focused: string) {
      resetting = false; // the hold keeps every answer read before the Reset out
      if (drag && !drag.el.isConnected) drag.stop(); // still a press, or the refresh would have waited
      if (!focused.startsWith('agent-move-') || document.activeElement?.id === focused) return;
      (document.querySelector<HTMLElement>(`#${CSS.escape(focused)}`) ?? (editing() ? customize : null))?.focus({preventScroll: true});
    },
    search(on: boolean) {
      if (on === searching()) return;
      if (on) {
        drag?.stop();
        setEditing(false);
        customize.setAttribute('aria-describedby', why.id);
      } else {
        customize.removeAttribute('aria-describedby');
      }
      sidebar.classList.toggle('searching', on);
      why.classList.toggle('tw-hidden', !on);
      customize.setAttribute('aria-disabled', String(on));
    },
  };
}
