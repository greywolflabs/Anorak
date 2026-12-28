import {GET, POST} from '../modules/fetch.ts';
import {onUserEvent} from '../modules/worker.ts';
import {showErrorToast} from '../modules/toast.ts';

type UpgradeStatus = {state: string, version: string, outcome: string, steps: string[], html: string}; // routers/web/admin/upgrade.go UpgradeStatusJSON

// the install script's milestones in their order (docs/anorak/install.md "The upgrade helper"); a later one means the
// earlier ones happened, even from a release whose script writes fewer of them
const milestones = ['downloaded', 'waiting-for-agents', 'stopping', 'stopped', 'backed-up', 'switched', 'started'];

export const upgradeTiming = {poll: 2000, away: 3000, giveUp: 30 * 60 * 1000};

// The are-you-sure question (templates/admin/upgrade_question.tmpl): any [data-upgrade-version] button opens it for
// that version, drawn by the server so it counts the agent tasks working right now.
export function initAdminUpgrade() {
  const dialog = document.querySelector<HTMLDialogElement>('#admin-upgrade');
  if (!dialog) return;

  const open = async (version: string) => {
    let html: string;
    try {
      const resp = await GET(`${dialog.getAttribute('data-url')}?version=${encodeURIComponent(version)}`);
      if (!resp.ok) {
        showErrorToast((await resp.json()).errorMessage ?? dialog.getAttribute('data-failed')!);
        return;
      }
      html = await resp.text();
    } catch {
      showErrorToast(dialog.getAttribute('data-failed')!);
      return;
    }
    document.querySelector<HTMLDialogElement>('#admin-panel')!.close(); // both come with base/admin_panel.tmpl
    dialog.innerHTML = html;
    dialog.showModal();
  };

  const confirm = async (button: HTMLButtonElement) => {
    const error = dialog.querySelector<HTMLElement>('.admin-upgrade-error')!;
    button.disabled = true;
    try {
      const resp = await POST(dialog.getAttribute('data-start')!, {data: new URLSearchParams({version: button.getAttribute('data-version')!})});
      const json = await resp.json();
      if (json.redirect) {
        window.location.assign(json.redirect);
        return;
      }
      error.textContent = json.errorMessage;
    } catch {
      error.textContent = dialog.getAttribute('data-failed');
    }
    error.classList.remove('tw-hidden');
    button.disabled = false;
  };

  document.addEventListener('click', (e) => {
    const version = (e.target as Element).closest?.('[data-upgrade-version]')?.getAttribute('data-upgrade-version');
    if (version) open(version);
  });
  for (const type of ['keydown', 'keyup', 'keypress']) dialog.addEventListener(type, (e) => e.stopPropagation()); // the page's keys rest
  dialog.addEventListener('click', (e) => {
    const target = e.target as Element;
    const confirmButton = target.closest<HTMLButtonElement>('.admin-upgrade-confirm');
    if (confirmButton) confirm(confirmButton);
    else if (target === dialog || target.closest('.admin-upgrade-cancel')) dialog.close(); // the dialog itself is its backdrop
  });
}

// The progress page (templates/admin/upgrade.tmpl): polls the helper's steps; while Anorak is away it says so and keeps
// trying, for up to 30 minutes from the first failure in a row.
export function initUpgradeProgress() {
  const page = document.querySelector<HTMLElement>('.admin-upgrade-progress');
  if (!page?.querySelector('.admin-upgrade-steps')) return;
  const away = page.querySelector<HTMLElement>('.admin-upgrade-away')!;
  const gone = page.querySelector<HTMLElement>('.admin-upgrade-gone')!;
  const message = page.querySelector<HTMLElement>('.admin-upgrade-message')!;
  let awaySince = 0;
  let last: UpgradeStatus | null = null;

  const poll = async () => {
    let status: UpgradeStatus | null = null;
    try {
      const resp = await GET(page.getAttribute('data-url')!, {cache: 'no-store'});
      if (resp.ok && resp.headers.get('content-type')?.includes('json')) status = await resp.json();
    } catch {
      status = null; // Anorak is away: a refused connection, or a proxy's error page
    }
    if (!status) {
      awaySince ||= Date.now();
      if (last?.steps.includes('stopping')) showProgress(page, {...last, steps: [...last.steps, 'stopped']}); // away after stopping = stopped
      const givenUp = Date.now() - awaySince >= upgradeTiming.giveUp;
      away.classList.toggle('tw-hidden', givenUp);
      gone.classList.toggle('tw-hidden', !givenUp);
      if (!givenUp) setTimeout(poll, upgradeTiming.away);
      return;
    }
    awaySince = 0;
    last = status;
    away.classList.add('tw-hidden');
    gone.classList.add('tw-hidden');
    showProgress(page, status);
    if (message.getAttribute('data-html') !== status.html) {
      message.innerHTML = status.html; // drawn by the server's templates
      message.setAttribute('data-html', status.html);
    }
    if (['waiting', 'stuck', 'running'].includes(status.state)) setTimeout(poll, upgradeTiming.poll);
  };
  poll();
}

export function showProgress(page: HTMLElement, status: UpgradeStatus) {
  page.setAttribute('data-state', status.state);
  page.querySelector('.admin-upgrade-intro')?.classList.toggle('tw-hidden', !['waiting', 'stuck', 'running'].includes(status.state));
  const reached = new Set(status.steps);
  const latest = Math.max(-1, ...status.steps.map((s) => milestones.indexOf(s)));
  const upgraded = status.state === 'ended' && status.outcome === 'upgraded';
  const restoring = reached.has('restoring'); // the upgrade's own steps stop there
  let nowShown = status.state !== 'running';
  for (const li of page.querySelectorAll<HTMLElement>('.admin-upgrade-steps li')) {
    const from = li.getAttribute('data-from'), doneAt = li.getAttribute('data-done')!;
    const restore = li.hasAttribute('data-only-from');
    li.classList.toggle('tw-hidden', restore && !reached.has(from!));
    const done = restore ? reached.has(doneAt) : upgraded || reached.has(doneAt) || latest >= milestones.indexOf(doneAt);
    const now = !done && !nowShown && !li.classList.contains('tw-hidden') && (restore || !restoring);
    if (now) nowShown = true;
    li.classList.toggle('done', done);
    li.classList.toggle('now', now);
    const label = li.querySelector('span')!;
    label.textContent = done ? label.getAttribute('data-past') : `${label.getAttribute('data-now')}${now ? '…' : ''}`;
  }
}

// The line at the top of every signed-in page while Anorak upgrades (templates/base/head_upgrade_line.tmpl), kept up
// to date from the page's socket, whose every (re)connect says where it stands.
export function initUpgradeLine() {
  const line = document.querySelector<HTMLElement>('.upgrade-line[data-live]');
  if (!line) return;
  const text = line.querySelector<HTMLElement>('.upgrade-line-text')!;
  onUserEvent('upgrading', (msg) => {
    const version = msg.eventData.version;
    line.classList.toggle('tw-hidden', !version);
    if (version) text.textContent = text.getAttribute('data-format')!.replace('%s', () => version);
  });
}
