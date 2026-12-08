import {fomanticQuery} from '../../modules/fomantic/base.ts';
import {toggleElem} from '../../utils/dom.ts';
import {htmlEscape} from '../../utils/html.ts';
import {effortOptions, modelEfforts, modelOptions, type EngineChoices, type PickOption, type PickTexts} from './model-choices.ts';

// pickers of templates/shared/anorak/model_picker.tmpl, in .agent-model-group, under a [data-model-choices] container

function setOptions(el: HTMLElement, options: PickOption[], value: string) {
  const $dropdown = fomanticQuery(el);
  $dropdown.dropdown('change values', options.map((o) => ({name: htmlEscape(o.label), value: o.value}))); // name is raw HTML
  $dropdown.dropdown('set selected', value, undefined, true);
}

function initGroup(group: HTMLElement, choices: EngineChoices[], texts: PickTexts) {
  const modelPick = group.querySelector<HTMLElement>('.agent-model-pick')!;
  const effortPick = group.querySelector<HTMLElement>('.agent-effort-pick'); // none where a pick runs at the engine's effort
  const modelInput = modelPick.querySelector<HTMLInputElement>('input[type=hidden]')!;
  const effortInput = effortPick?.querySelector<HTMLInputElement>('input[type=hidden]');
  const engineField = group.querySelector<HTMLInputElement | HTMLSelectElement>('[name$=engine]');
  const required = modelPick.hasAttribute('data-required');
  const engine = () => group.getAttribute('data-engine') ?? engineField?.value ?? '';
  const choicesOf = () => choices.find((c) => c.name === engine());

  const fillEffort = (keepUnlisted: boolean) => {
    if (!effortPick || !effortInput) return;
    const efforts = modelEfforts(choicesOf(), modelInput.value);
    if (!keepUnlisted && !efforts.includes(effortInput.value)) effortInput.value = '';
    const options = effortOptions(efforts, effortInput.value, texts);
    if (options.length) setOptions(effortPick, options, effortInput.value);
    toggleElem(effortPick.closest('.field')!, options.length > 0);
  };
  const fillModel = (current: string) => {
    const options = modelOptions(choicesOf(), current, texts, required);
    modelInput.value = options.some((o) => o.value === current) ? current : options[0]?.value ?? '';
    setOptions(modelPick, options, modelInput.value);
  };

  const [savedModel, savedEffort] = [modelInput.value, effortInput?.value ?? '']; // before the dropdowns, whose empty menus hold neither
  fomanticQuery(modelPick).dropdown({fullTextSearch: true, allowAdditions: false, forceSelection: false});
  if (effortPick) fomanticQuery(effortPick).dropdown();
  const search = modelPick.querySelector('input.search');
  search?.setAttribute('aria-labelledby', modelPick.getAttribute('aria-labelledby')!);
  let filling = false;
  const fill = (f: () => void) => { // "change values" clears a dropdown, which fires its change
    if (filling) return;
    filling = true;
    try {
      f();
    } finally {
      filling = false;
    }
  };
  modelInput.addEventListener('change', () => fill(() => fillEffort(false)));
  engineField?.addEventListener('change', () => fill(() => {
    fillModel('');
    fillEffort(false);
  }));
  if (effortInput) effortInput.value = savedEffort;
  fill(() => {
    fillModel(savedModel);
    fillEffort(true);
  });
}

function containerPicks(container: HTMLElement): [EngineChoices[], PickTexts] {
  return [JSON.parse(container.getAttribute('data-model-choices')!), JSON.parse(container.getAttribute('data-model-texts')!)];
}

export function initAgentModelPickers() {
  for (const container of document.querySelectorAll<HTMLElement>('[data-model-choices]')) {
    const [choices, texts] = containerPicks(container);
    const groups = container.matches('.agent-model-group') ? [container] : container.querySelectorAll<HTMLElement>('.agent-model-group');
    for (const group of groups) initGroup(group, choices, texts);
  }
}
