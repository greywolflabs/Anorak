// The preview's proxy adds this script to the HTML pages of a task's app (docs/anorak/agents.md, "The proxy"): it tells
// the task page where the app is, and draws the page when asked. It lives in the app's page, so it patches nothing there.
import {drawPage} from './features/agents/preview-picture.ts';
import type {FromPage, ToPage} from './features/agents/preview-messages.ts';

const script = document.currentScript as HTMLScriptElement;
const anorak = script.getAttribute('data-anorak')!;
script.remove(); // the app's scripts find their own page

const lookEvery = 500; // for a new title, and a new address in a browser without the Navigation API

function followPage() {
  const tell = (message: FromPage) => window.parent.postMessage(message, anorak);
  const path = () => location.pathname + location.search + location.hash;
  let nonce = ''; // of the task page's last "follow"
  let told = '';

  const at = () => {
    const now = JSON.stringify([path(), document.title]);
    if (!nonce || now === told) return;
    told = now;
    tell({anorakPreview: 'at', nonce, path: path(), title: document.title});
  };
  const leaveFor = (url: string) => { // the next page may have no helper to say where it is, as a PDF
    const to = new URL(url);
    if (nonce && to.origin === location.origin) tell({anorakPreview: 'leaving', nonce, path: to.pathname + to.search + to.hash});
  };
  window.addEventListener('message', async (e) => {
    if (e.source !== window.parent || e.origin !== anorak) return;
    const asked: ToPage = e.data;
    if (asked?.anorakPreview === 'follow') {
      nonce = asked.nonce;
      told = '';
      at();
    } else if (asked?.anorakPreview === 'picture') {
      tell({anorakPreview: 'drawing', nonce: asked.nonce});
      let drawn = '', picture: Blob | null = null;
      for (let i = 0; i < 2 && drawn !== path(); i++) { // the app moved while it was drawn: once more, where it is now
        drawn = path();
        try {
          picture = await drawPage();
        } catch {
          picture = null; // the task page says there is none
        }
      }
      if (drawn !== path()) picture = null;
      tell({anorakPreview: 'picture', nonce: asked.nonce, path: path(), picture});
    }
  });

  window.addEventListener('popstate', at);
  window.addEventListener('hashchange', at);
  setInterval(at, lookEvery);
  if ('navigation' in window) {
    navigation.addEventListener('currententrychange', at);
    navigation.addEventListener('navigate', (e) => {
      if (!e.destination.sameDocument && e.downloadRequest === null) leaveFor(e.destination.url);
    });
  }
  // before the link is followed, as Enter follows the focused one: a message still on its way when this page goes has lost
  // its sender, and is refused
  const mayFollow = (e: Event) => {
    const goes = e.target instanceof Element ? e.target.closest('a, form') : null;
    if (goes instanceof HTMLFormElement) leaveFor(location.href); // no longer to a link looked at before
    if (goes instanceof HTMLAnchorElement && goes.href && !goes.download && ['', '_self'].includes(goes.target)) leaveFor(goes.href);
  };
  window.addEventListener('pointerdown', mayFollow, {capture: true, passive: true});
  window.addEventListener('focusin', mayFollow, {capture: true, passive: true});
  window.addEventListener('pageshow', (e) => {
    if (e.persisted) tell({anorakPreview: 'ready'});
  });
  tell({anorakPreview: 'ready'});
}

if (window.parent !== window && window.parent === window.top) followPage(); // only in the Preview tab's own frame
