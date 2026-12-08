import AgentTaskArtifactCard from './AgentTaskArtifactCard.vue';
import AgentTaskArtifacts from './AgentTaskArtifacts.vue';
import {createApp, type Component} from 'vue';
import type {ArtifactItem} from '../features/agents/chat-model.ts';

const texts = {
  artifacts: 'Artifacts', artifacts_all: "This task's artifacts in the Drive →", artifact_open: 'Open', artifact_download: 'Download', artifact_revision: 'revision %[1]d',
  artifact_deleted: 'Deleted', artifact_deleted_by: 'Deleted by %[1]s', artifact_type_markdown: 'Markdown', artifact_type_png: 'PNG image', artifact_type_svg: 'SVG image',
};
const path = 'plans/Q1 plän <b>.md';
const escaped = 'plans/Q1%20pl%C3%A4n%20%3Cb%3E.md';
const base = '/o/r/drive/-/artifacts/3';

function mount(component: Component, props: Record<string, any>) {
  const root = document.createElement('div');
  document.body.append(root);
  const app = createApp(component, {texts, ...props});
  app.mount(root);
  return {root, unmount: () => { app.unmount(); root.remove() }};
}
const card = (more: Partial<ArtifactItem>) => mount(AgentTaskArtifactCard, {base, deletedBy: '', item: {
  type: 'artifact', key: 'e1', time: '', docId: 1, revisionId: 10, number: 1, path, title: '', mediaType: 'text/markdown', size: 2048, latest: true, gone: false, deletedBy: 0, ...more,
}});
const hrefs = (root: HTMLElement) => [...root.querySelectorAll('a')].map((a) => a.getAttribute('href'));

test('a card shows its path as text, escapes its links, names an older revision, and previews only raster images', () => {
  const older = card({latest: false});
  expect(older.root.querySelector('.agent-artifact-title')!.textContent).toBe('Q1 plän <b>.md');
  expect(older.root.querySelector('b')).toBeNull();
  expect(older.root.querySelector('.agent-artifact-meta')!.textContent).toBe(`${path} · Markdown · 2.0 KiB`);
  expect(hrefs(older.root)).toEqual([`${base}/${escaped}?rev=10`, `${base}/${escaped}?raw&rev=10`]);
  older.unmount();

  const svg = card({path: 'flow.svg', mediaType: 'image/svg+xml', number: 2});
  expect(svg.root.querySelector('img'), 'SVG keeps its icon').toBeNull();
  expect(svg.root.querySelector('.agent-artifact-meta')!.textContent).toBe('flow.svg · SVG image · 2.0 KiB · revision 2');
  expect(hrefs(svg.root)).toEqual([`${base}/flow.svg`, `${base}/flow.svg?raw`]);
  svg.unmount();

  const png = card({path: 'a b.png', mediaType: 'image/png'});
  expect(png.root.querySelector('img')!.getAttribute('src')).toBe(`${base}/a%20b.png?inline`);
  png.unmount();

  const gone = card({gone: true, deletedBy: 4});
  expect(gone.root.querySelectorAll('a, img')).toHaveLength(0);
  expect(gone.root.querySelector('.agent-artifact-meta')!.textContent).toBe(`Deleted · ${path}`);
  gone.unmount();
});

test('the panel lists each artifact by its page and links to the Drive', () => {
  const {root, unmount} = mount(AgentTaskArtifacts, {allUrl: '/o/r/drive/-/artifacts?task=3', artifacts: [
    {doc_id: 2, path, title: '', media_type: 'text/markdown', size: 9, revisions: 2, updated: '2026-12-05T10:00:00Z', url: `${base}/${escaped}`},
    {doc_id: 1, path: 'flow.png', title: 'Flow', media_type: 'image/png', size: 9, revisions: 1, updated: '2026-12-05T09:00:00Z', url: `${base}/flow.png`},
  ]});
  expect([...root.querySelectorAll('.agent-artifacts-name')].map((a) => a.textContent)).toEqual(['Q1 plän <b>.md', 'Flow']);
  expect(hrefs(root)).toEqual([`${base}/${escaped}`, `${base}/flow.png`, '/o/r/drive/-/artifacts?task=3']);
  expect(root.querySelector('.agent-artifacts-meta')!.textContent).toContain(`${path} · revision 2 ·`);
  expect(root.querySelector('.agent-artifacts-count')!.textContent).toBe('2');
  unmount();
});
