import type {SvgName} from '../../svg.ts';

// The artifacts a task published as its chat cards and side panel
// show them, each linking to its page beside the Drive (routers/web/repo/anorak_artifacts.go).

export type TaskArtifact = {doc_id: number, path: string, title: string, media_type: string, size: number, revisions: number, updated: string, url: string};

const kinds: Record<string, {icon: SvgName, type: string}> = {
  'text/markdown': {icon: 'octicon-markdown', type: 'markdown'},
  'text/html': {icon: 'octicon-globe', type: 'html'},
  'text/plain': {icon: 'octicon-file', type: 'text'},
  'application/pdf': {icon: 'octicon-file', type: 'pdf'},
  'image/png': {icon: 'octicon-image', type: 'png'},
  'image/jpeg': {icon: 'octicon-image', type: 'jpeg'},
  'image/gif': {icon: 'octicon-image', type: 'gif'},
  'image/webp': {icon: 'octicon-image', type: 'webp'},
  'image/svg+xml': {icon: 'octicon-image', type: 'svg'},
};

// artifactKind is an artifact's icon and the name of its type under artifact_type_<type>, empty for one without a name
export function artifactKind(mediaType: string): {icon: SvgName, type: string} {
  return kinds[mediaType] ?? {icon: 'octicon-file', type: ''};
}

// images a card previews; SVG stays an icon, as its page serves it sandboxed
const previewed = new Set(['image/png', 'image/jpeg', 'image/gif', 'image/webp']);
export const artifactPreviewed = (mediaType: string) => previewed.has(mediaType);

export const artifactName = (path: string, title: string) => title || path.slice(path.lastIndexOf('/') + 1);

// artifactLink is an artifact's page, or with a view its ?raw download or ?inline content; rev names a revision that
// isn't the latest any more
export function artifactLink(base: string, path: string, view: '' | 'raw' | 'inline' = '', rev = 0): string {
  const query = [view, rev ? `rev=${rev}` : ''].filter(Boolean).join('&');
  return `${base}/${path.split('/').map(encodeURIComponent).join('/')}${query ? `?${query}` : ''}`;
}
