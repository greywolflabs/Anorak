import {html, htmlRaw} from '../utils/html.ts';
import {svg} from '../svg.ts';
import {engineName} from './agents/agent-profiles.ts';

// The repository's Publish card, drawn from the publish state
// the page embeds and /settings/publish/state answers, so the first draw and every live update are the same.

export type PublishFinding = {rule: string, rule_name: string, path: string, line: number, commit: string};

export type PublishBranch = {
  name: string,
  ours: string,
  theirs: string,
  commits?: Array<{sha: string, summary: string, author: string}>,
  commit_count?: number,
  compare_url?: string,
  fetch_failed?: boolean,
  not_merged?: string,
  not_merged_message?: string,
  conflicts?: string[],
};

export type PublishBeforePipeline = {id: number, name: string, ci_repo: string, file: string, url: string, problem?: string};
export type PublishBeforePush = {kind: string, engine?: string, model?: string, effort?: string, prompt?: string, mode?: string, runs_as?: string, warning?: string, pipeline?: PublishBeforePipeline};

// beforeText is a card text as the choice words it: about the pipeline when one runs before each push
export function beforeText(state: PublishState | undefined, texts: Record<string, string>, key: string): string {
  return state?.before_push?.kind === 'pipeline' ? texts[`${key}_pipeline`] ?? texts[key] : texts[key];
}

export type PublishAttempt = {
  ref: string,
  name: string,
  attempt: string,
  object: string,
  commit: string,
  state: string,
  reason?: string,
  message?: string,
  run_url?: string,
  commit_count?: number,
  started_at?: string,
  decision?: string,
  decided_by?: string,
  decided_at?: string,
  waiting_to_send?: boolean,
  task?: number, // the agent's task when it may add commits
  branch?: string,
  landed?: string,
};

export type PublishState = {
  published: boolean,
  host?: string,
  base_url?: string,
  host_name?: string, // GitHub, GitLab or Bitbucket
  address?: string, // github.com, gitlab.com or a self-hosted GitLab's host
  owner?: string,
  name?: string,
  url?: string,
  private?: boolean,
  sync?: string,
  state?: string,
  reason?: string,
  message?: string,
  branches?: PublishBranch[],
  tags_not_moved?: string[],
  not_sent?: string[],
  findings?: PublishFinding[],
  more_findings?: number,
  skipped_changes?: number,
  last_push?: string,
  next_try?: string,
  pushes_as?: string,
  pushes_with?: string,
  pushes_for?: string,
  skipped_check_by?: string,
  skipped_check_at?: string,
  skip_check_pending?: boolean,
  publish_again_allowed?: boolean,
  take_over_allowed?: boolean,
  before_push?: PublishBeforePush,
  attempts?: PublishAttempt[],
};

export type PublishCardOptions = {texts: Record<string, string>, me: string, defaultBranch: string, settingsUrl?: string};

const transient = new Set(['queued', 'pushing', 'retrying', 'stopping']);
const checking = new Set(['starting', 'running', 'retry']); // an attempt the agent is on, or is about to be

// publishBusy is whether the state is about to change by itself, so it is worth asking again soon.
export function publishBusy(state: PublishState): boolean {
  return state.published && (transient.has(state.state!) || Boolean(state.attempts?.some((a) => checking.has(a.state))));
}

// publishShownState is the state the card's header and the dot show: a push the agent holds, or is checking, says so
// while publishing itself has nothing more pressing to say.
export function publishShownState(state: PublishState): string {
  const st = state.state ?? 'queued';
  if (st !== 'published' && st !== 'queued') return st;
  if (state.attempts?.some((a) => a.state === 'held')) return 'held';
  if (state.attempts?.some((a) => checking.has(a.state))) return 'getting_ready';
  return st;
}

// publishDotClass colours the status dot: green when pushed, amber when paused or held, grey while it works.
export function publishDotClass(state: string): string {
  if (state === 'published') return 'tw-text-green';
  if (state === 'paused' || state === 'held') return 'tw-text-yellow';
  return 'tw-text-text-light-2';
}

// hostName is what the card calls the host the repository is published on.
export const hostName = (state: PublishState | undefined) => state?.host_name ?? 'GitHub';

// fill puts the values into a text's %s and %d in turn.
export function fill(text: string, ...values: string[]): string {
  let i = 0;
  return text.replace(/%[sd]/g, () => values[i++] ?? '');
}

function time(at: string): string {
  return html`<relative-time datetime="${at}"></relative-time>`;
}

// sentence turns the server's message ("github refused the push: …") into one for the card.
function sentence(s: string): string {
  const out = s.charAt(0).toUpperCase() + s.slice(1);
  return /[.!?]$/.test(out) ? out : `${out}.`;
}

function esc(s: string | number): string {
  return html`${s}`;
}

function button(action: string, label: string, extra = ''): string {
  return html`<button type="button" class="ui small ${extra} button" data-action="${action}">${label}</button>`;
}

function syncText(state: PublishState, opts: PublishCardOptions): string {
  const t = opts.texts;
  if (state.sync === 'all') return esc(t.sync_all);
  if (state.sync === 'manual') return esc(t.sync_manual);
  return fill(esc(t.sync_default), esc(opts.defaultBranch));
}

function pushesAs(state: PublishState, opts: PublishCardOptions): string {
  const t = opts.texts;
  if (!state.pushes_as) return '';
  const login = esc(state.pushes_as);
  if (state.pushes_with === 'repository') return fill(esc(t.pushes_as_repository), login);
  if (state.pushes_for === opts.me) return fill(esc(t.pushes_as_you), login, esc(hostName(state)));
  return fill(esc(t.pushes_as_user), login, esc(state.pushes_for ?? ''), esc(hostName(state)));
}

function beforeLine(state: PublishState, opts: PublishCardOptions): string {
  const b = state.before_push;
  if (b?.kind === 'pipeline') return fill(esc(opts.texts.before_line_pipeline), esc(b.pipeline?.file ?? ''));
  if (!b || b.kind !== 'agent') return '';
  const model = b.model ? `${engineName(b.engine!)} · ${b.model}` : fill(opts.texts.before_default_model, engineName(b.engine!));
  return fill(esc(opts.texts[b.mode === 'commits' ? 'before_line_commits' : 'before_line']), esc(model), esc(b.runs_as ?? ''));
}

function attemptButton(action: string, label: string, a: PublishAttempt, extra: string, disabled: boolean): string {
  return html`<button type="button" class="ui small ${extra} button" data-action="${action}" data-ref="${a.ref}" data-attempt="${a.attempt}"${htmlRaw(disabled ? ' disabled' : '')}>${label}</button>`;
}

function runLink(url: string, label: string, extra = 'basic'): string {
  return html`<a class="ui small ${extra} button" href="${url}">${label}</a>`;
}

// quoted ends the agent's reason as a sentence inside its quotes
function quoted(s: string): string {
  return /[.!?]$/.test(s) ? s : `${s}.`;
}

// attemptLines are, per branch or tag the agent has an attempt on, what it is doing or why it holds the push, with
// what an admin can do about it: for that attempt and its commit only.
function attemptLines(state: PublishState, opts: PublishCardOptions, pressing: string): string {
  const t = opts.texts;
  const bt = (key: string) => beforeText(state, t, key);
  const busy = Boolean(pressing);
  const parts: string[] = [];
  for (const a of state.attempts ?? []) {
    const name = esc(a.name);
    if (checking.has(a.state)) {
      const since = a.started_at ? time(a.started_at) : '';
      let line: string;
      if (a.state !== 'running') {
        line = fill(esc(bt('attempt_starting')), name);
      } else if (a.ref.startsWith('refs/heads/') && a.commit_count) {
        line = fill(esc(a.task ? t.attempt_running_task : bt('attempt_running')), esc(a.commit_count), name, since);
      } else {
        line = fill(esc(bt('attempt_running_tag')), name, since);
      }
      const buttons = [a.run_url ? runLink(a.run_url, t.watch_it) : '', attemptButton('skip', t.skip_this_time, a, 'basic', busy)];
      parts.push(`<div class="tw-flex tw-flex-col tw-gap-2 repo-publish-attempt"><div class="tw-text-text-light">${line}</div><div class="flex-text-block tw-flex-wrap">${buttons.join('')}</div></div>`);
      continue;
    }
    if (a.state === 'held') {
      const saidNo = a.reason === 'said_no';
      const line = saidNo ? fill(esc(t.attempt_said_no), name, esc(quoted(a.message ?? ''))) : fill(esc(t.attempt_held), name, esc(sentence(a.message ?? a.reason ?? '')));
      const buttons: string[] = [];
      if (a.run_url) buttons.push(runLink(a.run_url, saidNo ? t.see_what_it_said : a.task ? t.see_its_task : t.see_the_run, saidNo ? 'primary' : 'basic'));
      if (a.reason === 'runs_as' && state.before_push?.runs_as !== opts.me) buttons.push(html`<button type="button" class="ui small primary button" data-action="run-as-me"${htmlRaw(busy ? ' disabled' : '')}>${t.run_it_as_me}</button>`);
      if (a.reason === 'actions_off') buttons.push(runLink(opts.settingsUrl ?? '', t.actions_settings));
      buttons.push(attemptButton('push-anyway', t.push_anyway, a, 'basic', busy), attemptButton('check-again', t.check_again_attempt, a, 'basic', busy));
      const kept = a.branch && (a.reason === 'protected' || a.reason === 'rewritten') ? html`<div class="help tw-break-anywhere">${fill(t.attempt_branch_kept, a.branch)}</div>` : '';
      parts.push(`<div class="tw-flex tw-flex-col tw-gap-2 repo-publish-attempt"><div class="ui warning message tw-m-0 tw-break-anywhere">${line}</div>${kept}<div class="flex-text-block tw-flex-wrap">${buttons.join('')}</div></div>`);
      continue;
    }
    if (a.landed && a.task && a.run_url) {
      parts.push(`<div class="help repo-publish-landed">${fill(esc(t.attempt_landed), name, html`<a href="${a.run_url}">#${a.task}</a>`)}</div>`);
    }
    if (a.decision && a.decided_by && a.decided_at) {
      parts.push(html`<div class="help">${htmlRaw(fill(esc(bt('attempt_skipped')), name, esc(a.decided_by), time(a.decided_at)))}</div>`);
    } else if (a.waiting_to_send) {
      parts.push(html`<div class="help">${htmlRaw(fill(esc(bt('attempt_waiting')), name))}</div>`);
    }
  }
  return parts.join('');
}

// shellArg quotes a value for a POSIX shell unless it is plain: a branch name may hold ; $ ` & and the like.
export function shellArg(value: string): string {
  return /^[\w@%+=:,./-]+$/.test(value) ? value : `'${value.replaceAll("'", "'\\''")}'`;
}

function handCommands(state: PublishState, branches: PublishBranch[]): string {
  const address = `${state.url}.git`;
  return branches.map((b) => {
    const branch = shellArg(b.name);
    return `git switch ${branch}\ngit pull ${shellArg(address)} ${branch}\ngit push origin ${branch}`;
  }).join('\n\n');
}

function byHand(state: PublishState, opts: PublishCardOptions, branches: PublishBranch[]): string {
  const t = opts.texts;
  return html`
    <pre class="tw-m-0 tw-whitespace-pre-wrap tw-break-anywhere">${handCommands(state, branches)}</pre>
    ${htmlRaw(state.private ? html`<div class="help">${fill(t.diverged_private, hostName(state))}</div>` : '')}
    <div>${t.diverged_after}</div>
  `;
}

function branchCommits(state: PublishState, b: PublishBranch, opts: PublishCardOptions): string {
  const t = opts.texts;
  if (b.fetch_failed) return html`<div>${fill(t.commits_unreadable, hostName(state), b.name)}</div>`;
  const rows = (b.commits ?? []).map((c) => html`
    <div class="item">
      <div class="item-main">
        <div class="item-title tw-break-anywhere">${c.summary}</div>
        <div class="item-body"><span class="tw-font-mono">${c.sha.substring(0, 10)}</span> · ${c.author}</div>
      </div>
    </div>
  `);
  const shown = b.commits?.length ?? 0;
  const count = b.commit_count ?? shown;
  const more = count > shown ? html`<div class="help">${fill(t.more_commits, String(count - shown))}</div>` : '';
  return `${html`<div>${fill(t.branch_commits, b.name, hostName(state), String(count))}</div>`}<div class="flex-divided-list items-with-main">${rows.join('')}</div>${more}`;
}

function notMerged(state: PublishState, b: PublishBranch, opts: PublishCardOptions): string {
  const t = opts.texts;
  const reason = (b.not_merged_message ?? b.not_merged ?? '').replace(/[.!?]$/, '');
  const conflicts = b.conflicts?.length ? html`<div class="help">${fill(t.conflict_files, b.conflicts.join(', '))}</div>` : '';
  return html`
    <div class="ui warning message tw-flex tw-flex-col tw-gap-2">
      <div>${fill(t.not_merged, reason)}</div>
      ${htmlRaw(conflicts)}
      ${htmlRaw(byHand(state, opts, [b]))}
    </div>
  `;
}

// diverged is, for each branch GitHub has commits on that Anorak doesn't, those commits with Bring them in and a
// link to them on GitHub; the commands to do it by hand fold away below.
function diverged(state: PublishState, opts: PublishCardOptions, pressing: string): string {
  const t = opts.texts;
  const branches = state.branches ?? [];
  const parts = branches.map((b) => {
    const label = pressing === b.name ? t.bringing_in : t.bring_in;
    const bring = html`<button type="button" class="ui small primary button" data-action="bring-in" data-branch="${b.name}" data-theirs="${b.theirs}"${htmlRaw(pressing ? ' disabled' : '')}>${label}</button>`;
    const see = b.compare_url ? html`<a class="ui small basic button" href="${b.compare_url}" target="_blank" rel="noopener noreferrer">${t.see_commits} ${htmlRaw(svg('octicon-link-external', 14))}</a>` : '';
    return html`
      <div class="tw-flex tw-flex-col tw-gap-2 repo-publish-branch">
        ${htmlRaw(branchCommits(state, b, opts))}
        ${htmlRaw(b.not_merged ? notMerged(state, b, opts) : '')}
        <div class="flex-text-block tw-flex-wrap">${htmlRaw(bring)}${htmlRaw(see)}</div>
      </div>
    `;
  });
  const hand = html`
    <details>
      <summary>${t.by_hand}</summary>
      <div class="tw-flex tw-flex-col tw-gap-2 tw-mt-2">
        <div>${fill(t.diverged_how, hostName(state))}</div>
        ${htmlRaw(byHand(state, opts, branches))}
      </div>
    </details>
  `;
  return `${parts.join('')}${hand}`;
}

function findingsList(state: PublishState, opts: PublishCardOptions): string {
  const t = opts.texts;
  const rows = (state.findings ?? []).map((f, i) => {
    const where = f.path ? `${f.path}:${f.line}` : t.commit_message;
    return html`
      <div class="item">
        <div class="item-main">
          <div class="item-title">${f.rule_name || f.rule}</div>
          <div class="item-body tw-break-anywhere"><span class="tw-font-mono">${where}</span> · <span class="tw-font-mono">${f.commit.substring(0, 10)}</span></div>
        </div>
        <div class="item-trailing">${htmlRaw(html`<button type="button" class="ui tiny basic button" data-action="not-secret" data-index="${i}">${t.not_secret}</button>`)}</div>
      </div>
    `;
  });
  const more = state.more_findings ? html`<div class="help">${htmlRaw(fill(esc(t.more_findings), esc(state.more_findings)))}</div>` : '';
  return `<div class="flex-divided-list items-with-main">${rows.join('')}</div>${more}`;
}

// renderPublishCard is the card's inner HTML for a published repository; pressing names the branch whose Bring them in
// is under way, or is '-' while another button's answer is awaited.
export function renderPublishCard(state: PublishState, opts: PublishCardOptions, pressing = ''): string {
  const t = opts.texts;
  const st = state.state ?? 'queued';
  const shown = publishShownState(state);
  const parts: string[] = [];

  const lastPush = st === 'pushing' ? '' : (state.last_push ? fill(esc(t.last_push), time(state.last_push)) : esc(t.never_pushed));
  parts.push(
    html`<div class="flex-text-block repo-publish-state"><span class="${publishDotClass(shown)}">${htmlRaw(svg('octicon-dot-fill', 16))}</span><strong>${t[`state_${shown}`] ?? shown}</strong></div>`,
    html`<div><a href="${state.url}" target="_blank" rel="noopener noreferrer">${state.address ?? 'github.com'}/${state.owner}/${state.name} ${htmlRaw(svg('octicon-link-external', 14))}</a></div>`,
    `<div class="tw-text-text-light">${[syncText(state, opts), lastPush, pushesAs(state, opts), beforeLine(state, opts)].filter(Boolean).join(' · ')}</div>`,
  );
  if (state.before_push?.warning) parts.push(html`<div class="help tw-break-anywhere repo-publish-warning">${state.before_push.warning}</div>`);
  if (st !== 'stopping') parts.push(attemptLines(state, opts, pressing));

  if (st === 'retrying' && state.message) {
    const next = state.next_try ? ` ${fill(esc(t.next_try), time(state.next_try))}` : '';
    parts.push(`<div class="ui warning message">${esc(sentence(state.message))}${next}</div>`);
  }

  if (st === 'paused') {
    parts.push(html`<div class="ui warning message">${sentence(state.message ?? '')}</div>`);
    if (state.reason === 'diverged') {
      parts.push(diverged(state, opts, pressing));
    } else if (state.reason === 'secrets') {
      parts.push(findingsList(state, opts));
    }
  }

  if (state.tags_not_moved?.length) parts.push(html`<div class="help">${htmlRaw(fill(esc(t.tags_not_moved), esc(hostName(state)), esc(state.tags_not_moved.join(', '))))}</div>`);
  if (state.not_sent?.length) parts.push(html`<div class="help">${htmlRaw(fill(esc(t.not_sent), esc(state.not_sent.join(', '))))}</div>`);
  if (state.skipped_changes) parts.push(html`<div class="help">${htmlRaw(fill(esc(t.skipped_changes), esc(state.skipped_changes)))}</div>`);
  if (state.skip_check_pending) {
    parts.push(html`<div class="help">${t.skip_check_pending}</div>`);
  } else if (state.skipped_check_by && state.skipped_check_at) {
    parts.push(html`<div class="help">${htmlRaw(fill(esc(t.skipped_check), esc(state.skipped_check_by), time(state.skipped_check_at)))}</div>`);
  }

  if (st !== 'stopping') {
    const buttons: string[] = [];
    if (state.take_over_allowed) buttons.push(button('take-over', t.take_over, 'primary'));
    if (state.publish_again_allowed) buttons.push(button('publish-again', t.publish_again, state.take_over_allowed ? 'basic' : 'primary'));
    if (state.reason !== 'host_gone' || st !== 'paused') buttons.push(button('push', t.push_now, 'basic'));
    if (st === 'paused' && state.reason === 'check_failed') buttons.push(button('push-without-check', t.push_without_check, 'basic'));
    buttons.push(button('change', t.change, 'basic'));
    parts.push(`<div class="flex-text-block tw-flex-wrap">${buttons.join('')}<span class="tw-flex-1"></span>${button('stop', t.stop, 'red basic')}</div>`);
    if (state.take_over_allowed) parts.push(html`<div class="help">${state.pushes_with === 'repository' ? t.take_over_hint_repository : fill(t.take_over_hint, hostName(state))}</div>`);
    parts.push(html`<div class="help">${t.stop_hint}</div>`);
  }
  return `<div class="flex-relaxed-list tw-gap-3">${parts.join('')}</div>`;
}
