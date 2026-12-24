import {domToForeignObjectSvg} from 'modern-screenshot';
import {maxPicture} from './preview-messages.ts';

const fetchTimeout = 5000; // for one picture or font of the page's

// onScreen leaves out what has nothing on screen, which keeps a long page quick to draw
function onScreen(): (node: Node) => boolean {
  const seen = new Set<Element>([document.body]);
  const holds = new Set<Element>([document.body]);
  for (const el of document.body.querySelectorAll('*')) {
    const r = el.getBoundingClientRect();
    if (r.bottom < 0 || r.right < 0 || r.top > window.innerHeight || r.left > window.innerWidth) continue;
    seen.add(el);
    for (let e: Element | null = el; e && !holds.has(e); e = e.parentElement) holds.add(e);
  }
  return (node) => !(node instanceof Element) || !node.parentElement || holds.has(node) || seen.has(node.parentElement);
}

// keepField writes what a form field holds now into its copy's markup: the library leaves it at its first value
function keepField(copy: Node) {
  if (copy instanceof HTMLTextAreaElement) {
    copy.textContent = copy.getAttribute('value');
  } else if (copy instanceof HTMLSelectElement) {
    for (const option of copy.options) option.toggleAttribute('selected', option.value === copy.getAttribute('value'));
  } else if (copy instanceof HTMLInputElement && ['checkbox', 'radio'].includes(copy.type)) {
    copy.toggleAttribute('checked', copy.checked);
  }
}

function background(): string {
  for (const el of [document.documentElement, document.body]) {
    const color = getComputedStyle(el).backgroundColor;
    if (!['transparent', 'rgba(0, 0, 0, 0)'].includes(color)) return color;
  }
  return '#fff';
}

async function loadImage(src: string): Promise<HTMLImageElement> {
  const img = new Image();
  await new Promise((resolve, reject) => {
    img.addEventListener('load', resolve);
    img.addEventListener('error', () => reject(new Error("the page's own rules block the picture")));
    img.src = src;
  });
  return img;
}

const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

// drawPage draws what this page shows now, where it is scrolled to, as a PNG that fits a message
export async function drawPage(): Promise<Blob> {
  const at = document.body.getBoundingClientRect();
  const [width, height] = [window.innerWidth, window.innerHeight];
  const svg = await domToForeignObjectSvg(document.body, {
    width, height, timeout: fetchTimeout, filter: onScreen(), onCloneEachNode: keepField,
    features: {restoreScrollPosition: document.compatMode === 'CSS1Compat'}, // else the body scrolls, and is moved already
    style: {width: `${at.width}px`, height: `${at.height}px`, marginTop: `${at.top}px`, marginLeft: `${at.left}px`},
  });
  const xml = new XMLSerializer().serializeToString(svg).replace(/[\0-\x08\v\f\x0e-\x1f]/g, ''); // what XML can't hold
  const img = await loadImage(`data:image/svg+xml;charset=utf-8,${encodeURIComponent(xml)}`);
  const redraws = /<img|url\(/.test(xml) && !('chrome' in window) ? 2 : 0; // Firefox and Safari paint the pictures inside late
  const canvas = document.createElement('canvas');
  const ctx = canvas.getContext('2d')!;
  for (let scale = Math.min(window.devicePixelRatio, 2); scale > 0.2; scale /= 1.5) {
    canvas.width = Math.round(width * scale);
    canvas.height = Math.round(height * scale);
    for (let i = 0; i <= redraws; i++) {
      if (i) await sleep(100);
      ctx.fillStyle = background();
      ctx.fillRect(0, 0, canvas.width, canvas.height);
      ctx.drawImage(img, 0, 0, canvas.width, canvas.height);
    }
    const png = await new Promise<Blob | null>((resolve) => { canvas.toBlob(resolve, 'image/png') });
    if (png && png.size <= maxPicture) return png;
  }
  throw new Error('the picture is too large');
}
