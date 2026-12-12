import {localUserSettings} from '../modules/user-settings.ts';
import {pipelinesDrawerBelow, pipelinesFree, pipelinesList, pipelinesListRoom, pipelinesNodeSide, pipelinesSide, pipelinesSideRoom, pipelinesSideTab} from './side-width.ts';
import {initDrawer, initSideResize, type SideResize} from './side-resize.ts';

const narrowScreen = matchMedia('(max-width: 767.98px)'); // both sides are drawers, as in pipelines-builder.css

// initPipelinesWorkspace lays out Pipelines › Files as the AI task page: the list on the left and, beside a pipeline
// file, Add nodes and its Details on the right (on a node, node file or MCP server page, its own side), each resized or
// hidden on its handle and kept per browser (side_start.tmpl applies them before the first paint), and drawers when the
// screen is too narrow for them. changed runs after either side moved, hid or opened, and when the workspace's width
// moved.
export function initPipelinesWorkspace(ws: HTMLElement, changed: () => void) {
  const list = ws.querySelector<HTMLElement>('#pb-list')!;
  const showList = ws.querySelector<HTMLButtonElement>('.pb-show-list')!;
  const side = ws.querySelector<HTMLElement>('#pb-side');
  const showSide = ws.querySelector<HTMLButtonElement>('.pb-show-side');
  const isDrawer = () => ws.classList.contains('pb-side-drawer');
  const listShown = () => !narrowScreen.matches && !ws.classList.contains('pb-list-collapsed');
  const sideShown = () => Boolean(side) && !isDrawer() && !ws.classList.contains('pb-side-collapsed');
  const free = () => pipelinesFree(ws.clientWidth, listShown(), sideShown());

  const sizes: SideResize[] = [];
  const moved = () => {
    for (const size of sizes) size.apply(); // either side's width moves the other's room
    changed();
  };
  const listSize = initSideResize({
    ...pipelinesList, workspace: ws, handle: ws.querySelector<HTMLElement>('[data-pb-handle="list"]')!, side: 'left', toggle: showList,
    cssVar: '--pb-list-width', collapsedClass: 'pb-list-collapsed', resizingClass: 'pb-resizing',
    room: () => pipelinesListRoom(free(), sideShown()), changed: moved,
  });
  sizes.push(listSize);
  const listDrawer = initDrawer(list, showList, () => list.querySelector<HTMLElement>('.pb-newbtn:enabled, .pb-search'), changed);
  showList.addEventListener('click', () => {
    if (narrowScreen.matches) {
      listDrawer.setOpen(!listDrawer.isOpen());
      return;
    }
    listSize.setCollapsed(false);
    ws.querySelector<HTMLElement>('[data-pb-handle="list"]')!.focus();
  });
  list.querySelector('.pb-hide-list')!.addEventListener('click', () => {
    if (listDrawer.isOpen()) {
      listDrawer.close();
    } else {
      listSize.setCollapsed(true);
    }
  });
  narrowScreen.addEventListener('change', () => listDrawer.setOpen(false)); // a drawer left open would come back with the narrow screen

  if (side && showSide) {
    const handle = ws.querySelector<HTMLElement>('[data-pb-handle="side"]')!;
    const sideSize = initSideResize({
      ...(ws.classList.contains('pb-node-ws') ? pipelinesNodeSide : pipelinesSide), workspace: ws, handle, side: 'right', toggle: showSide,
      cssVar: '--pb-side-width', collapsedClass: 'pb-side-collapsed', resizingClass: 'pb-resizing',
      room: () => pipelinesSideRoom(free(), listShown() ? listSize.width() : 0), changed: moved,
    });
    sizes.push(sideSize);
    const sideDrawer = initDrawer(side, showSide, () => side.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]:not(.tw-hidden *), a[href], button:not(.pb-hide-side)'), changed);
    initSideTabs(side, showSide);
    showSide.addEventListener('click', () => {
      if (isDrawer()) {
        sideDrawer.setOpen(!sideDrawer.isOpen());
        return;
      }
      sideSize.setCollapsed(false);
      handle.focus();
    });
    side.addEventListener('click', (e) => { // delegated: a node test's panel redraws its button as it refreshes
      if (!(e.target as Element).closest('.pb-hide-side')) return;
      if (sideDrawer.isOpen()) {
        sideDrawer.close();
      } else {
        sideSize.setCollapsed(true);
      }
    });
    narrowScreen.addEventListener('change', () => sideDrawer.setOpen(false));
    side.addEventListener('pb-close-drawer', () => sideDrawer.setOpen(false));
    side.addEventListener('pb-show-side', () => { // something the person asked for answers there
      if (isDrawer()) {
        sideDrawer.setOpen(true);
      } else if (ws.classList.contains('pb-side-collapsed')) {
        sideSize.setCollapsed(false);
      }
    });
  }
  let width = -1;
  new ResizeObserver(() => requestAnimationFrame(() => { // after the observers ran: the canvas it resizes may bring the page's scrollbar, which would loop them
    if (ws.clientWidth === width) return;
    width = ws.clientWidth;
    const drawer = width < pipelinesDrawerBelow;
    if (drawer !== isDrawer()) {
      ws.classList.toggle('pb-side-drawer', drawer);
      side?.dispatchEvent(new Event('pb-close-drawer'));
    }
    moved();
  })).observe(ws);
}

// initSideTabs wires the right side's Add nodes | Details tabs, remembering the picked one (details.tmpl shows it before
// the first paint). The canvas turns Add nodes off while its file takes no edits (deleted or renamed in the changes):
// then the side is Details alone, as for a file the viewer can't edit.
function initSideTabs(side: HTMLElement, showSide: HTMLButtonElement) {
  const tabs = Array.from(side.querySelectorAll<HTMLElement>('[data-pb-rtab]'));
  if (!tabs.length) return;
  let runPicked = side.hasAttribute('data-pb-run-picked'); // its nodes on Details, for this load only
  const select = initTabs(tabs, (tab) => {
    runPicked = false;
    localUserSettings.setString(pipelinesSideTab, tab.getAttribute('data-pb-rtab')!);
  });
  const tablist = side.querySelector<HTMLElement>('[role="tablist"]')!, title = side.querySelector<HTMLElement>('#pb-side-h')!;
  const showText = showSide.querySelector('span')!, nodesText = showText.textContent;
  side.addEventListener('pb-add-nodes', (e) => {
    const on = (e as CustomEvent<boolean>).detail;
    tablist.classList.toggle('tw-hidden', !on);
    title.classList.toggle('tw-hidden', on);
    showText.textContent = on ? nodesText : showSide.getAttribute('data-details');
    if (on) {
      side.removeAttribute('aria-labelledby');
      const tab = runPicked ? 'details' : localUserSettings.getString(pipelinesSideTab, 'nodes');
      select(tabs.find((t) => t.getAttribute('data-pb-rtab') === tab) ?? tabs[0], runPicked);
    } else {
      side.setAttribute('aria-labelledby', title.id); // named by its title, over the tab list's label
      for (const t of tabs) side.querySelector(`#${t.getAttribute('aria-controls')}`)!.classList.toggle('tw-hidden', t.getAttribute('data-pb-rtab') !== 'details');
    }
  });
}

// initTabs wires a WAI-ARIA tab list: a click, the arrow keys, Home or End pick a tab and show the panel it controls.
// It returns the pick, for a page that switches tabs itself; a quiet one doesn't tell picked.
export function initTabs(tabs: HTMLElement[], picked?: (tab: HTMLElement) => void): (tab: HTMLElement, quiet?: boolean) => void {
  const select = (tab: HTMLElement, quiet = false) => {
    for (const t of tabs) {
      const on = t === tab;
      t.classList.toggle('on', on);
      t.setAttribute('aria-selected', String(on));
      t.tabIndex = on ? 0 : -1;
      document.querySelector(`#${t.getAttribute('aria-controls')}`)?.classList.toggle('tw-hidden', !on);
    }
    if (!quiet) picked?.(tab);
  };
  const keys: Record<string, (i: number) => number> = {
    ArrowRight: (i) => (i + 1) % tabs.length,
    ArrowLeft: (i) => (i + tabs.length - 1) % tabs.length,
    Home: () => 0,
    End: () => tabs.length - 1,
  };
  for (const [i, tab] of tabs.entries()) {
    tab.addEventListener('click', () => select(tab));
    tab.addEventListener('keydown', (e) => {
      if (!keys[e.key]) return;
      e.preventDefault();
      const next = tabs[keys[e.key](i)];
      select(next);
      next.focus();
    });
  }
  return select;
}
