import {registerGlobalInitFunc} from '../modules/observer.ts';

// typing a letter picks the next theme whose name starts with it, as a select does; the arrow keys are the radios' own
export function bindThemePicker(group: HTMLElement) {
  group.addEventListener('keydown', (e) => {
    if (!(e.target as Element).matches('input[type="radio"]')) return;
    if (e.key.length !== 1 || e.key === ' ' || e.ctrlKey || e.altKey || e.metaKey || e.isComposing) return;
    const radios = Array.from(group.querySelectorAll<HTMLInputElement>('input[type="radio"]'));
    const from = radios.indexOf(e.target as HTMLInputElement);
    const letter = e.key.toLowerCase();
    for (let offset = 1; offset <= radios.length; offset++) {
      const radio = radios[(from + offset) % radios.length];
      if (!radio.getAttribute('data-theme-name')!.toLowerCase().startsWith(letter)) continue;
      radio.focus();
      radio.checked = true;
      e.preventDefault(); // Firefox's search as you type
      return;
    }
  });
}

export function initThemePicker() {
  registerGlobalInitFunc('initThemePicker', bindThemePicker);
}
