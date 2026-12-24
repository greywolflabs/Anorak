import {GET, POST} from '../../modules/fetch.ts';
import {showErrorToast} from '../../modules/toast.ts';
import {askComposer} from './compose.ts';
import type {StartRepo} from '../agents-home-composer.ts';

const typingWait = 150; // ms after the last key before asking for the address

export const projectMadeEvent = 'agent-project-made'; // on window, with the StartRepo made: Home takes it, any other page leaves for Home

let back: HTMLElement | null = null; // what gets the focus when the popup closes with nothing made
let opening = 0;

const popup = () => document.querySelector<HTMLDialogElement>('#new-project');

// initNewProject opens the New project popup (templates/base/new_project_box.tmpl) from every [data-new-project].
export function initNewProject() {
  const box = popup();
  if (!box) return;
  document.addEventListener('click', (e) => {
    const from = (e.target as Element).closest<HTMLElement>('[data-new-project]');
    if (from) openNewProject(from.closest<HTMLElement>('.ui.dropdown') ?? from); // a menu's entry is hidden by then
  }, {capture: true});
  box.addEventListener('close', () => back?.focus({preventScroll: true}));
  box.addEventListener('pointerdown', (e) => {
    if (e.target === box) box.close(); // the backdrop: the popup has no padding of its own
  });
  for (const type of ['keydown', 'keyup', 'keypress']) box.addEventListener(type, (e) => e.stopPropagation()); // the page's keys rest
}

export async function openNewProject(from: HTMLElement) {
  const box = popup();
  if (!box || box.open) return;
  const mine = ++opening;
  let html = '';
  try {
    const resp = await GET(box.getAttribute('data-url')!);
    if (resp.ok && !resp.redirected) html = await resp.text();
  } catch {} // told below
  if (mine !== opening) return;
  if (!html) {
    showErrorToast(box.getAttribute('data-failed')!);
    return;
  }
  back = from;
  box.innerHTML = html;
  initForm(box);
  box.showModal();
  followRoom(box);
  box.querySelector<HTMLInputElement>('.new-project-name')!.focus();
}

// fitRoom keeps the popup inside what the keyboard leaves of the screen while it is open; only a phone's sheet uses it.
function fitRoom() {
  const viewport = window.visualViewport!;
  const box = popup()!;
  box.style.setProperty('--new-project-room', `${viewport.height}px`);
  box.style.setProperty('--new-project-top', `${viewport.offsetTop}px`);
}

function followRoom(box: HTMLDialogElement) {
  fitRoom();
  window.visualViewport!.addEventListener('resize', fitRoom); // eslint-disable-line unicorn/prefer-observer-apis -- no observer sees the keyboard
  window.visualViewport!.addEventListener('scroll', fitRoom); // eslint-disable-line unicorn/prefer-observer-apis -- no observer sees the keyboard
  box.addEventListener('close', () => {
    window.visualViewport!.removeEventListener('resize', fitRoom);
    window.visualViewport!.removeEventListener('scroll', fitRoom);
  }, {once: true});
}

function initForm(box: HTMLDialogElement) {
  const form = box.querySelector('form')!;
  const name = form.querySelector<HTMLInputElement>('.new-project-name')!;
  const line = form.querySelector<HTMLElement>('.new-project-hint')!;
  const create = form.querySelector<HTMLButtonElement>('.new-project-create')!;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let asked = 0; // only the answer about the name as it is now counts
  let sending = false;

  const show = (text: string, refused: boolean) => {
    line.textContent = text;
    line.classList.toggle('refused', refused);
    name.ariaInvalid = refused ? 'true' : null;
  };
  name.addEventListener('input', () => {
    clearTimeout(timer);
    const mine = ++asked;
    const typed = name.value.trim();
    create.disabled = !typed || sending;
    show('', false); // it was about the last name
    if (!typed) return;
    timer = setTimeout(async () => {
      let answer: {line?: string, refused?: string} = {line: ''}; // unanswered: no line, and Create says what is wrong
      try {
        const resp = await GET(`${box.getAttribute('data-address-url')}?${new URLSearchParams({name: typed})}`);
        if (resp.ok) answer = await resp.json();
      } catch {}
      if (mine !== asked) return;
      show(answer.refused ?? answer.line!, Boolean(answer.refused));
      create.disabled = Boolean(answer.refused) || sending;
    }, typingWait);
  });
  form.addEventListener('change', (e) => {
    const radio = e.target as HTMLInputElement;
    if (radio.name === 'color') form.querySelector('.new-project-icons')!.className = `new-project-icons repo-c-${radio.value}`;
  });
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    if (sending || create.disabled) return;
    sending = create.disabled = true;
    clearTimeout(timer);
    const mine = ++asked;
    let refused = box.getAttribute('data-failed')!;
    let again = true;
    try {
      const resp = await POST(box.getAttribute('data-url')!, {data: new FormData(form)});
      const answer: {link: string, repo: StartRepo | null, refused?: string} = await resp.json();
      if (resp.ok) {
        const shown = form.isConnected && box.open;
        if (shown) {
          back = null;
          box.close();
        }
        const taken = answer.repo && !window.dispatchEvent(new CustomEvent<StartRepo>(projectMadeEvent, {detail: answer.repo, cancelable: true}));
        if (taken || !shown) return; // closed on another page meanwhile: it stays there
        askComposer();
        window.location.assign(answer.link);
        return;
      }
      if (answer.refused) {
        refused = answer.refused;
        again = false;
      }
    } catch {} // the server's page for an error, or none
    sending = false;
    if (mine === asked) show(refused, true); // else the name was changed on the way
    create.disabled = mine === asked ? !again : !name.value.trim();
  });
}
