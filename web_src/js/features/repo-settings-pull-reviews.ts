import {fomanticQuery} from '../modules/fomantic/base.ts';

// Settings → Agents → Host, Pull request reviews: the approval option and reviewers shown are the picked person's, and
// only the person looking can tick theirs, so a takeover is one save
export function initRepoSettingsPullReviews() {
  const form = document.querySelector<HTMLFormElement>('form.repo-pull-reviews');
  if (!form) return;
  const runAs = form.querySelector<HTMLInputElement>('input[name="run_as"]')!;
  const show = () => {
    for (const block of form.querySelectorAll<HTMLElement>('.repo-pull-reviews-person')) {
      const shown = block.getAttribute('data-person') === runAs.value;
      block.classList.toggle('tw-hidden', !shown);
      for (const input of block.querySelectorAll('input')) input.disabled = !shown || !block.hasAttribute('data-mine');
    }
  };
  runAs.addEventListener('change', show);
  // only the person looking switches reviews on: anyone else's switch-on would take them over without reviewers
  form.querySelector<HTMLInputElement>('input[name="enabled"]')!.addEventListener('change', (e) => {
    const mine = form.querySelector('.repo-pull-reviews-person[data-mine]')?.getAttribute('data-person');
    if (!(e.target as HTMLInputElement).checked || form.getAttribute('data-was-on') === 'true' || !mine || runAs.value === mine) return;
    fomanticQuery(runAs.closest('.ui.dropdown')!).dropdown('set selected', mine);
  });
}
