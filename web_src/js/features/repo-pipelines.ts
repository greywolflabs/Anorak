import {ignoreAreYouSure} from '../modules/are-you-sure.ts';
import {addDelegatedEventListener, toggleElem} from '../utils/dom.ts';

export function initRepoPipelineTriggerForm() {
  const form = document.querySelector<HTMLFormElement>('.pipeline-trigger-form');
  if (!form) return;

  const setEventSelected = (name: string, selected: boolean) => {
    const card = form.querySelector<HTMLElement>(`.pipeline-event-card[data-event="${CSS.escape(name)}"]`)!;
    const toggle = form.querySelector<HTMLElement>(`.pipeline-event-toggle[data-event="${CSS.escape(name)}"]`)!;
    card.querySelector<HTMLInputElement>('input[name="events"]')!.checked = selected;
    toggleElem(card, selected);
    toggle.classList.toggle('primary', selected);
    toggle.classList.toggle('basic', !selected);
    toggle.setAttribute('aria-pressed', String(selected));
  };

  addDelegatedEventListener(form, 'click', '.pipeline-event-toggle', (el: HTMLElement) => {
    setEventSelected(el.getAttribute('data-event')!, el.getAttribute('aria-pressed') !== 'true');
  });
  addDelegatedEventListener(form, 'click', '.pipeline-event-remove', (el: HTMLElement) => {
    setEventSelected(el.closest('.pipeline-event-card')!.getAttribute('data-event')!, false);
  });
  addDelegatedEventListener(form, 'click', '.pipeline-filter-add', (el: HTMLElement) => {
    const list = el.closest('.pipeline-filter-list')!;
    const row = list.querySelector('template')!.content.firstElementChild!.cloneNode(true) as HTMLElement;
    list.querySelector('.pipeline-filter-rows')!.append(row);
    row.querySelector('input')!.focus();
  });
  // the server renders the params of the selected files and the refs of the selected CI repo, and saves nothing on a refresh
  addDelegatedEventListener(form, 'change', '.pipeline-source-refresh', (el: HTMLElement) => {
    if (el.id === 'ci_repo' || el.id === 'ci_ref_type') {
      for (const ref of form.querySelectorAll<HTMLInputElement | HTMLSelectElement>('[name="ci_ref"]')) ref.disabled = true; // its ref is not one of the new repo's or type's, so the server picks the default
    }
    const refresh = document.createElement('input');
    refresh.type = 'hidden';
    refresh.name = 'refresh';
    refresh.value = '1';
    form.append(refresh);
    ignoreAreYouSure(form); // submit() fires no submit event, so the unsaved-changes prompt would block the refresh
    form.submit();
  });
  addDelegatedEventListener(form, 'change', '.pipeline-event-card input[type="checkbox"][value$="labeled"]', (el: HTMLElement) => {
    const card = el.closest('.pipeline-event-card')!;
    const ticked = card.querySelector('input[type="checkbox"][value="labeled"]:checked, input[type="checkbox"][value="unlabeled"]:checked');
    toggleElem(card.querySelector('.pipeline-labels-filter')!, Boolean(ticked));
  });
  addDelegatedEventListener(form, 'click', '.pipeline-filter-remove', (el: HTMLElement) => {
    el.closest('.pipeline-filter-row')!.remove();
  });
}
