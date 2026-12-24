import {createApp, h, reactive, ref} from 'vue';
import {traceGlyphs, traceSubtitle, type NodeRun, type PipelineGraphData} from '../components/PipelineGraph.utils.ts';
import {followTrace} from './repo-pipelines-trace.ts';
import {refreshSidePanel, selectSideTab} from './repo-pipelines-test.ts';
import {initPipelinesWorkspace, initTabs} from './repo-pipelines-workspace.ts';

// initRepoPipelinesBuilder mounts the graph and wires the Graph | YAML (or Visual | Edit in YAML) switch of the
// Pipelines tab and its node page.
export async function initRepoPipelinesBuilder() {
  const page = document.querySelector<HTMLElement>('.pipeline-builder');
  if (!page) return;
  const files = page.querySelector<HTMLElement>('#pb-files-app');
  if (files) { // a code writer on a branch makes new files from the list
    const {default: PipelineFiles} = await import('../components/PipelineFiles.vue');
    createApp(PipelineFiles, {data: JSON.parse(files.getAttribute('data-files')!), page}).mount(files);
  }
  const editor = page.querySelector<HTMLElement>('#pb-node-editor');
  if (editor) { // the node page's form owns its Visual | Edit in YAML tabs
    const {default: PipelineNodeEditor} = await import('../components/PipelineNodeEditor.vue');
    createApp(PipelineNodeEditor, {data: JSON.parse(editor.getAttribute('data-editor')!), page}).mount(editor);
  }
  const nodeFile = page.querySelector<HTMLElement>('#pb-node-file-editor');
  if (nodeFile) { // a node file's page edits its YAML
    const {default: PipelineNodeFileEditor} = await import('../components/PipelineNodeFileEditor.vue');
    createApp(PipelineNodeFileEditor, {data: JSON.parse(nodeFile.getAttribute('data-editor')!), page}).mount(nodeFile);
  }
  const server = page.querySelector<HTMLElement>('#pb-mcp-server-editor');
  if (server) { // an MCP server file's page edits its form and YAML
    const {default: PipelineMCPServerEditor} = await import('../components/PipelineMCPServerEditor.vue');
    createApp(PipelineMCPServerEditor, {data: JSON.parse(server.getAttribute('data-editor')!), page}).mount(server);
  }
  const startsOn = page.querySelector<HTMLElement>('#pb-starts-on');
  if (startsOn) { // a workflow's Starts on page edits its on:
    const {default: PipelineStartsOn} = await import('../components/PipelineStartsOn.vue');
    createApp(PipelineStartsOn, {data: JSON.parse(startsOn.getAttribute('data-editor')!), page}).mount(startsOn);
  }
  const shared = page.querySelector<HTMLElement>('#pb-shared-card');
  if (shared) { // the This repo tab of a pipeline the repository uses
    const {default: PipelineSharedUse} = await import('../components/PipelineSharedUse.vue');
    createApp(PipelineSharedUse, {data: JSON.parse(shared.getAttribute('data-card')!)}).mount(shared);
  }
  initStoreClone(page);
  // Make one comes back with ?link=: its Link confirm opens, so the admin reads the warning and links it
  page.querySelector<HTMLElement>('[data-pb-link-open]')?.click();
  const list = page.querySelector<HTMLElement>('.pb-files');
  const closeMenus = list ? pinListMenus(list) : () => {};
  if (page.classList.contains('pb-ws')) {
    initPipelinesWorkspace(page, () => {
      closeMenus();
      page.dispatchEvent(new Event('pb-resized')); // the header's chips may wrap, moving the canvas
    });
  }
  const viewTabs = editor || startsOn ? [] : Array.from(page.querySelectorAll<HTMLElement>('[data-pb-view]'));
  const selectView = initTabs(viewTabs);
  const repoTab = viewTabs.find((tab) => tab.getAttribute('data-pb-view') === 'repo');
  if (repoTab) { // the graph's Starts on card and the head's Update chip lead to This repo
    page.addEventListener('click', (e) => {
      if (!(e.target as Element).closest('a[href="#pb-pane-repo"]')) return;
      e.preventDefault();
      selectView(repoTab);
      repoTab.focus(); // the card it came from is hidden now
    });
  }
  page.addEventListener('click', (e) => { // delegated, so a refreshed side panel's tabs work too
    const tab = (e.target as Element).closest<HTMLButtonElement>('[data-pb-side]');
    if (tab) selectSideTab(page, tab.getAttribute('data-pb-side')!);
  });
  const sidePanel = page.querySelector<HTMLElement>('#pb-side-run[data-pb-side-refresh]');
  if (sidePanel) refreshSidePanel(sidePanel);
  const filter = page.querySelector<HTMLInputElement>('.pb-search');
  filter?.addEventListener('input', () => {
    const q = filter.value.trim().toLowerCase();
    const shown = new Set<string>();
    for (const f of page.querySelectorAll<HTMLElement>('.pb-f[data-filter]')) {
      const match = f.getAttribute('data-filter')!.toLowerCase().includes(q);
      f.classList.toggle('tw-hidden', !match);
      if (match) shown.add(f.getAttribute('data-folder')!);
    }
    for (const folder of page.querySelectorAll<HTMLElement>('.pb-folder')) folder.classList.toggle('tw-hidden', !shown.has(folder.getAttribute('data-folder')!));
  });
  const el = document.querySelector<HTMLElement>('#pipeline-graph');
  if (!el) return;
  const {default: PipelineGraph} = await import('../components/PipelineGraph.vue');
  const texts = JSON.parse(el.getAttribute('data-texts')!);
  const plain = {data: JSON.parse(el.getAttribute('data-graph')!), texts, nodeLink: el.getAttribute('data-node-link')!};
  const toggle = page.querySelector<HTMLButtonElement>('#pb-trace-toggle');
  // the last run is drawn on the file as it was at that run's commit, with links that carry the run
  const since = el.getAttribute('data-trace-since');
  const trace = toggle ? reactive({
    data: JSON.parse(el.getAttribute('data-trace-graph')!),
    nodeLink: el.getAttribute('data-trace-node-link')!,
    statuses: JSON.parse(el.getAttribute('data-trace-statuses')!) as Record<string, NodeRun>,
    commit: el.getAttribute('data-trace-commit') ?? '', // an editable canvas's: its edits answer what changed since
    since: since ? JSON.parse(since) as Record<string, string> : null, // null: nothing can be told
    runNodeLink: el.getAttribute('data-trace-run-node-link') ?? '', // an unchanged node's page on this ref, with the run
  }) : null;
  const traceOn = ref(false);
  const askBar = page.querySelector<HTMLElement>('#pb-ask-bar');
  if (askBar) {
    const {default: PipelineAskBar} = await import('../components/PipelineAskBar.vue');
    createApp(PipelineAskBar, {data: JSON.parse(askBar.getAttribute('data-bar')!)}).mount(askBar);
  }
  const canvasData = el.getAttribute('data-editor');
  if (canvasData) { // a code writer on a branch edits the file on the canvas, which also draws the trace so its draft stays
    const {default: PipelineCanvas} = await import('../components/PipelineCanvas.vue');
    createApp(PipelineCanvas, {...plain, editor: JSON.parse(canvasData), page, trace, traceOn}).mount(el);
  } else {
    createApp({render: () => (traceOn.value ? h(PipelineGraph, {key: 'trace', data: trace!.data, nodeLink: trace!.nodeLink, statuses: trace!.statuses, texts}) : h(PipelineGraph, {key: 'file', ...plain}))}).mount(el);
  }
  // Show last run in the header and Show on graph in Details draw the same trace
  const showOnGraph = page.querySelector<HTMLButtonElement>('#pb-trace-show');
  const setTrace = (on: boolean) => {
    traceOn.value = on;
    for (const b of [toggle, showOnGraph]) {
      if (!b) continue;
      b.setAttribute('aria-pressed', String(on));
      b.textContent = b.getAttribute(on ? 'data-hide' : 'data-show');
    }
    toggle?.classList.toggle('on', on);
  };
  toggle?.addEventListener('click', () => {
    setTrace(!traceOn.value);
    if (traceOn.value && viewTabs.length) selectView(viewTabs[0]); // the run shows on the graph
  });
  showOnGraph?.addEventListener('click', () => {
    setTrace(!traceOn.value);
    if (viewTabs.length) selectView(viewTabs[0]); // the graph, not the YAML
    page.querySelector('#pb-side')!.dispatchEvent(new Event('pb-close-drawer')); // a drawer would hide the graph
  });
  if (toggle?.hasAttribute('data-open')) setTrace(true); // Show on graph from Runs, or a run still going, opens with its run drawn
  const runNodes = page.querySelector<HTMLElement>('#pb-run-nodes');
  if (runNodes && trace) createApp({render: () => traceNodeRows(trace, texts)}).mount(runNodes);
  const live = toggle?.getAttribute('data-live');
  if (live) followLiveTrace(page, trace!, live, Number(toggle!.getAttribute('data-live-interval')));
}

// traceNodeRows lists the trace's nodes in Details' Last run, each with its status and time, linking to its page at
// that run; the live trace's updates and clock tick them on.
function traceNodeRows(trace: {data: {graph: PipelineGraphData | null}, nodeLink: string, statuses: Record<string, NodeRun>}, texts: Record<string, string>) {
  return (trace.data.graph?.nodes ?? []).map((n) => {
    const run = trace.statuses[n.id] ?? trace.statuses[''] ?? {st: 'pend'}; // '' stands for every node Actions hasn't expanded yet
    return h('a', {class: 'pb-rnode', href: trace.nodeLink.replace('{node}', () => encodeURIComponent(n.id))}, [
      h('span', {class: ['pb-rnode-g', `st-${run.st}`]}, traceGlyphs[run.st] ?? traceGlyphs.pend),
      h('span', {class: 'tw-font-mono'}, n.id),
      h('span', {class: 'pb-rnode-tm'}, traceSubtitle(run, texts)),
    ]);
  });
}

// followLiveTrace keeps a running pipeline's trace current until its run ends, ticking the running nodes' clocks in
// between, then takes the Live pill away.
function followLiveTrace(page: HTMLElement, trace: {statuses: Record<string, NodeRun>}, url: string, interval: number) {
  followTrace(trace.statuses, url, interval, (statuses) => trace.statuses = statuses, () => {
    page.querySelector('#pb-live')?.remove();
    page.dispatchEvent(new Event('pb-resized'));
  });
}

// pinListMenus keeps the file list's branch and CI repo menus under their button while the list scrolls on its own,
// and closes them when the list or the page scrolls away from it. It returns that close, for when the list moves.
function pinListMenus(list: HTMLElement) {
  new MutationObserver(() => {
    for (const menu of list.querySelectorAll<HTMLElement>('.ui.dropdown > .menu.visible')) {
      const r = menu.parentElement!.getBoundingClientRect(), below = window.innerHeight - r.bottom;
      const top = menu.offsetHeight > below && r.top > below ? Math.max(0, r.top - menu.offsetHeight) : r.bottom; // opens upward when that has more room
      Object.assign(menu.style, {top: `${top}px`, left: `${r.left}px`, bottom: 'auto', right: 'auto'});
    }
  }).observe(list, {subtree: true, attributes: true, attributeFilter: ['class']});
  const close = () => {
    if (list.querySelector('.ui.dropdown > .menu.visible')) document.body.click(); // both menu kinds close on an outside click
  };
  list.addEventListener('scroll', close, {passive: true});
  window.addEventListener('scroll', close, {passive: true});
  return close;
}

// initRepoPipelinesVersions is History: Clone opens the box beside the list, and picking a pipeline filters at once
export async function initRepoPipelinesVersions() {
  const page = document.querySelector<HTMLElement>('.pipelines-versions-page');
  if (!page) return;
  initStoreClone(page);
  const filter = page.querySelector<HTMLSelectElement>('[data-versions-filter]');
  filter?.addEventListener('change', () => filter.form!.requestSubmit());
  const restore = page.querySelector<HTMLElement>('#pb-restore');
  if (restore) { // people who save drafts here restore, or ask to
    const {default: PipelineRestore} = await import('../components/PipelineRestore.vue');
    createApp(PipelineRestore, {data: JSON.parse(restore.getAttribute('data-restore')!)}).mount(restore);
  }
}

// initStoreClone opens the Clone box with the repository's addresses, closed again by Escape or a click outside
export function initStoreClone(page: HTMLElement) {
  const button = page.querySelector<HTMLButtonElement>('[data-store-clone]');
  const box = page.querySelector<HTMLElement>('#pb-store-clone');
  if (!button || !box) return;
  const show = (open: boolean) => {
    box.classList.toggle('tw-hidden', !open);
    button.setAttribute('aria-expanded', String(open));
  };
  button.addEventListener('click', () => show(box.classList.contains('tw-hidden')));
  document.addEventListener('click', (e) => {
    if (!box.contains(e.target as Node) && !button.contains(e.target as Node)) show(false);
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') show(false);
  });
}
