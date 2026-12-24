import {validPath} from './task-preview.ts';

// what the Preview tab and the helper in the app's page (preview-helper.ts) tell each other (docs/anorak/agents.md,
// "The proxy"). The app's own scripts can speak as the helper, so the tab checks everything it is told

export const maxPicture = 5 * 1024 * 1024;
const maxSide = 8192;
const maxTitle = 200;
const maxNamedPath = 60;
const fileSlash = '∕'; // U+2215

export type ToPage = {anorakPreview: 'follow' | 'picture', nonce: string};
export type FromPage = {anorakPreview: 'ready'} |
  {anorakPreview: 'at', nonce: string, path: string, title: string} |
  {anorakPreview: 'leaving', nonce: string, path: string} |
  {anorakPreview: 'drawing', nonce: string} |
  {anorakPreview: 'picture', nonce: string, path: string, picture: Blob | null};

// PageQuestion is what Ask about this page puts in the reply box; without a picture none could be taken
export type PageQuestion = {text: string, picture?: {file: File, thumb: string}};

// fromPage reads a message as the helper's: from the frame's own window, at the preview's origin, with the nonce of
// what was asked last, and a path a preview may open
export function fromPage(e: {data: any, origin: string, source: unknown}, frame: unknown, origin: string, nonces: {follow: string, picture: string}): FromPage | null {
  if (!frame || !origin || e.source !== frame || e.origin !== origin || !e.data || typeof e.data !== 'object') return null;
  const {anorakPreview: kind, nonce, path, title, picture} = e.data;
  if (kind === 'ready') return {anorakPreview: 'ready'};
  const asked = ['at', 'leaving'].includes(kind) ? nonces.follow : nonces.picture;
  if (!asked || nonce !== asked) return null;
  if (kind === 'drawing') return {anorakPreview: 'drawing', nonce};
  if (typeof path !== 'string' || !/^[\x20-\x7e]+$/.test(path) || !validPath(path)) return null;
  if (kind === 'at') return {anorakPreview: 'at', nonce, path, title: typeof title === 'string' ? title.slice(0, maxTitle) : ''};
  if (kind === 'leaving') return {anorakPreview: 'leaving', nonce, path};
  if (kind === 'picture') return {anorakPreview: 'picture', nonce, path, picture: picture instanceof Blob ? picture : null};
  return null;
}

// pngSize is a picture's width and height as its first bytes give them, or null when it isn't a PNG of a usual size
export function pngSize(head: Uint8Array): [width: number, height: number] | null {
  const start = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 13, 0x49, 0x48, 0x44, 0x52];
  if (head.length < 24 || start.some((b, i) => head[i] !== b)) return null;
  const view = new DataView(head.buffer, head.byteOffset);
  const size: [number, number] = [view.getUint32(16), view.getUint32(20)];
  return size.every((n) => n > 0 && n <= maxSide) ? size : null;
}

// pictureThumb is a small copy of a picture that really is one, or '' for anything else
export async function pictureThumb(picture: Blob | null, width: number, height: number): Promise<string> {
  try {
    if (!picture || picture.size > maxPicture || !pngSize(new Uint8Array(await picture.slice(0, 24).arrayBuffer()))) return '';
    const bitmap = await createImageBitmap(picture);
    const canvas = document.createElement('canvas');
    canvas.width = width;
    canvas.height = height;
    const scale = Math.max(width / bitmap.width, height / bitmap.height); // its top, filling the box
    const ctx = canvas.getContext('2d')!;
    ctx.imageSmoothingQuality = 'high';
    ctx.drawImage(bitmap, (width - bitmap.width * scale) / 2, 0, bitmap.width * scale, bitmap.height * scale);
    bitmap.close();
    return canvas.toDataURL();
  } catch {
    return '';
  }
}

// codePath is a path to type between backticks
export const codePath = (path: string) => path.replaceAll('`', '%60');

// namedPath is a path inside a file's name, where a real slash would start a folder
export function namedPath(path: string): string {
  const short = path.length > maxNamedPath ? `${path.slice(0, maxNamedPath)}…` : path;
  return short.replaceAll('/', () => fileSlash);
}

// shownName is such a file's name as the page shows it
export const shownName = (name: string) => name.replaceAll(fileSlash, '/');

// takesPng says whether the attachments' file types, as a file input's accept, include a PNG picture
export const takesPng = (accept: string) => !accept.trim() ||
  accept.split(',').some((t) => ['.png', 'image/png', 'image/*', '*/*'].includes(t.trim().toLowerCase()));
