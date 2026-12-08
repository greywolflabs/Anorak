import {registerGlobalInitFunc} from '../modules/observer.ts';

const phone = window.matchMedia('(max-width: 767.98px)');

// while folded on a phone, the current page's group stays open: closing it would leave only the header
function lockedGroups(nav: HTMLElement): HTMLDetailsElement[] {
  if (nav.classList.contains('expanded') || !phone.matches) return [];
  return Array.from(nav.querySelectorAll<HTMLDetailsElement>('details:has(.active)'));
}

function sync(nav: HTMLElement, toggle: HTMLButtonElement) {
  toggle.setAttribute('aria-expanded', String(nav.classList.contains('expanded')));
  const locked = lockedGroups(nav);
  for (const group of nav.querySelectorAll<HTMLDetailsElement>('details')) {
    const summary = group.querySelector('summary')!;
    if (locked.includes(group)) {
      group.open = true;
      summary.setAttribute('aria-disabled', 'true');
    } else {
      summary.removeAttribute('aria-disabled');
    }
  }
}

export function initSettingsNav() {
  registerGlobalInitFunc('initSettingsNav', (nav: HTMLElement) => {
    const toggle = nav.querySelector<HTMLButtonElement>('.settings-nav-toggle')!;
    toggle.addEventListener('click', () => {
      nav.classList.toggle('expanded');
      sync(nav, toggle);
    });
    nav.addEventListener('click', (e) => { // Enter and Space on a summary arrive as a click too
      const group = (e.target as Element).closest('summary')?.parentElement;
      if (group && lockedGroups(nav).includes(group as HTMLDetailsElement)) e.preventDefault();
    });
    for (const group of nav.querySelectorAll<HTMLDetailsElement>('details')) {
      group.addEventListener('toggle', () => {
        if (!group.open && lockedGroups(nav).includes(group)) group.open = true;
      });
    }
    phone.addEventListener('change', () => sync(nav, toggle));
    sync(nav, toggle);
    nav.classList.add('foldable');
  });
}
