import {codePath, fromPage, maxPicture, namedPath, pictureThumb, pngSize, shownName, takesPng} from './preview-messages.ts';
import {drawPage} from './preview-picture.ts';

const frame = {}, origin = 'https://anorak.example.com:47100', nonces = {follow: 'f1', picture: 'p1'};
const read = (data: any, change: {origin?: string, source?: unknown} = {}) => fromPage({data, origin, source: frame, ...change}, frame, origin, nonces);

test('fromPage takes only what the frame says with the nonce it was asked with', () => {
  const at = {anorakPreview: 'at', nonce: 'f1', path: '/settings?tab=2#a', title: 'Settings'};
  expect(read(at)).toEqual(at);
  expect(read({anorakPreview: 'leaving', nonce: 'f1', path: '/a.pdf'})).toEqual({anorakPreview: 'leaving', nonce: 'f1', path: '/a.pdf'});
  expect(read({anorakPreview: 'ready', path: '/x'})).toEqual({anorakPreview: 'ready'});
  expect(read({anorakPreview: 'drawing', nonce: 'p1'})).toEqual({anorakPreview: 'drawing', nonce: 'p1'});
  expect(read({...at, title: 'x'.repeat(300)})).toEqual({...at, title: 'x'.repeat(200)});
  expect(read({...at, title: {}})).toEqual({...at, title: ''});
  expect(read(at, {origin: 'https://anorak.example.com'})).toBeNull();
  expect(read(at, {source: window})).toBeNull();
  expect(fromPage({data: at, origin, source: null}, null, origin, nonces)).toBeNull(); // the frame is gone
  for (const nonce of ['p1', 'f0', '', undefined]) expect(read({...at, nonce})).toBeNull();
  expect(fromPage({data: {...at, nonce: ''}, origin, source: frame}, frame, origin, {follow: '', picture: ''})).toBeNull(); // nothing was asked
  for (const path of ['', 'x', '//evil.example', '/__anorak/enter', '/a\nb', '/a‮b', `/${'a'.repeat(2048)}`, 5, undefined]) expect(read({...at, path})).toBeNull();
  for (const data of [null, 'at', 5, {}, {anorakPreview: 'other', nonce: 'p1', path: '/'}]) expect(read(data)).toBeNull();
  expect(read({anorakPreview: 'picture', nonce: 'p1', path: '/', picture: 'data:image/png;base64,'})).toEqual({anorakPreview: 'picture', nonce: 'p1', path: '/', picture: null});
});

test('pictureThumb takes only a PNG of a usual size', async () => {
  const canvas = document.createElement('canvas');
  canvas.width = 300;
  canvas.height = 200;
  const png = await new Promise<Blob>((resolve) => { canvas.toBlob((b) => resolve(b!)) });
  const bytes = new Uint8Array(await png.arrayBuffer());
  expect(pngSize(bytes)).toEqual([300, 200]);
  expect(await pictureThumb(png, 88, 60)).toMatch(/^data:image\/png;base64,/);

  const wide = bytes.slice();
  new DataView(wide.buffer).setUint32(16, 9000);
  const broken = bytes.slice();
  broken[25] = 9; // no such colour type
  for (const bad of [wide, bytes.slice(0, 20), broken, new TextEncoder().encode('<svg xmlns="http://www.w3.org/2000/svg"/>')]) {
    expect(await pictureThumb(new Blob([bad], {type: 'image/png'}), 88, 60)).toBe('');
  }
  expect(await pictureThumb(new Blob([bytes, new Uint8Array(maxPicture)]), 88, 60)).toBe('');
  expect(await pictureThumb(null, 88, 60)).toBe('');
});

test('a path in the message and in the file name', () => {
  expect(codePath('/a`b')).toBe('/a%60b');
  expect(namedPath('/settings/look?x=/')).toBe('∕settings∕look?x=∕');
  expect(shownName('Preview · ∕settings.png')).toBe('Preview · /settings.png');
  expect(namedPath(`/${'a'.repeat(100)}`)).toBe(`∕${'a'.repeat(59)}…`);
  expect(['', '.txt, .PNG', 'image/*', '*/*', '.txt,.jpeg'].map(takesPng)).toEqual([true, true, true, true, false]);
});

test('drawPage draws what is on screen, with form fields as they are now', async () => {
  const before = document.body.innerHTML;
  document.body.innerHTML = `<style>body { margin: 0; background: rgb(0, 128, 0); }</style>
    <div style="height: 100px; background: rgb(255, 0, 0)"></div>
    <textarea style="display: block; box-sizing: border-box; width: 200px; height: 100px; padding: 0; border: 0; font: 60px/60px monospace; color: rgb(0, 0, 255); background: rgb(255, 255, 255)"></textarea>
    <div style="height: 5000px"></div>`;
  try {
    document.querySelector('textarea')!.value = '████';
    window.scrollTo(0, 50);
    const bitmap = await createImageBitmap(await drawPage());
    const scale = bitmap.width / window.innerWidth;
    expect(bitmap.height).toBe(Math.round(window.innerHeight * scale));
    const canvas = document.createElement('canvas');
    canvas.width = bitmap.width;
    canvas.height = bitmap.height;
    const ctx = canvas.getContext('2d')!;
    ctx.drawImage(bitmap, 0, 0);
    const color = (x: number, y: number) => Array.from(ctx.getImageData(x * scale, y * scale, 1, 1).data.slice(0, 3));
    expect(color(10, 25)).toEqual([255, 0, 0]); // half of it is scrolled away
    expect(color(20, 80)).toEqual([0, 0, 255]);
    expect(color(10, 145)).toEqual([255, 255, 255]);
    expect(color(300, 200)).toEqual([0, 128, 0]);
  } finally {
    window.scrollTo(0, 0);
    document.body.innerHTML = before;
  }
});
