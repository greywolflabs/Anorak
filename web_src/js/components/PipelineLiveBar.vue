<script setup lang="ts">
import {computed, nextTick, onMounted, ref, watchEffect} from 'vue';
import {POST} from '../modules/fetch.ts';
import PipelinePromoteDialog from './PipelinePromoteDialog.vue';
import PipelineTryDialog from './PipelineTryDialog.vue';
import {format, lineDiff} from './PipelineNodeEditor.utils.ts';
import {leavePage, type DraftReview, type PipelineDraft, type ProposalFile, type ProposalFinding} from './pipelineDraft.ts';
import {byBranch, keepToast, listed as listedNames, resolveMoved, takeToast, type AskWaiting, type HeadMoved, type LiveToast, type OldDraft, type OlderCopy} from './pipelineLive.ts';

// the save bar of a page on production for a person whose Save puts changes live: their unsaved changes kept on the
// server, Save (or Save and ask), Discard, Try first, Undo right after a save, and what else waits for them here
const props = defineProps<{
  d: PipelineDraft; file: string; texts: Record<string, string>;
  blocked: string; // why the changes can't go out now, '' when they can
  node?: string;
  nodeLink?: string;
  filesLink?: string; // another file's page, its path appended
}>();
const t = props.texts;
const d = props.d;
const cs = d.cs;
const live = cs.live!;
const sync = cs.sync!;
const {findings, proposeError, proposal, saving, checking, frozen} = d;
const {total, fileCount, older} = cs;
const {failed, conflicts, overlaps, pending} = sync;
const more = live.more ?? [];

const toast = ref<LiveToast | null>(takeToast(live.repo));
const refused = ref(''); // Save was refused: the reason, while the bar offers Save and ask
const askMode = computed(() => !live.can_save || Boolean(refused.value));
const working = ref(false); // a request of this bar's runs
const busy = computed(() => frozen.value || working.value);
const unkept = computed(() => pending.value || Object.keys(failed.value).length > 0);
const held = computed(() => conflicts.value.length > 0 || overlaps.value.length > 0 || older.value.length > 0);
const why = computed(() => (unkept.value ? t.live_unkept_wait : held.value ? t.live_pick_first : props.blocked));
const allFiles = computed(() => [...Object.keys(cs.files.value), ...more.flatMap((r) => r.files.map((f) => f.path))]);
const count = computed(() => total.value + more.reduce((n, r) => n + r.files.length, 0));
const files = computed(() => fileCount.value + more.reduce((n, r) => n + r.files.length, 0));
const unsavedText = computed(() => {
  if (files.value > 1) return format(t.unsaved_files, count.value, files.value);
  return count.value === 1 ? t.unsaved_one : t.unsaved_many.replace('%d', String(count.value));
});
const showFiles = ref(false);
const picks = () => [...sync.picks(), ...more.map((r) => ({path: r.path, version: r.version}))];
const iso = (unix?: number) => new Date((unix ?? 0) * 1000).toISOString();
const fileLink = (p: string) => (props.filesLink ? props.filesLink + encodeURIComponent(p) : '');
function findingLink(f: ProposalFinding): string {
  if (f.file && f.file !== props.file) return fileLink(f.file);
  return f.node && f.node !== props.node && props.nodeLink ? props.nodeLink.replace('{node}', f.node) : '';
}
function reviewText(r?: DraftReview | null): string {
  if (!r) return t.review_waiting_none;
  if (r.state === 'changes') return format(t.review_changes, r.names.join(', '));
  if (r.state === 'blocked') return format(t.review_blocked, r.why ?? '');
  if (r.state === 'approved') return t.review_approved;
  if (!r.names.length) return t.review_waiting_none;
  if (r.names.length === 1) return format(t.review_waiting_one, r.names[0]);
  if (r.names.length === 2) return format(t.review_waiting_two, r.names[0], r.names[1]);
  return format(t.review_waiting_many, r.names[0], r.names.length - 1);
}
const listed = (names: string[]) => listedNames(names, t.and_more);
const [hintBefore, hintAfter] = t.live_linked_hint.split('%s');

// jsonOf reads an answer; a failed one that isn't JSON (a server error's page) reads as its status
async function jsonOf(resp: Response): Promise<Record<string, any>> {
  try {
    return await resp.json();
  } catch (err) {
    if (resp.ok) throw err; // no answer to act on: never taken for a save
    return {errorMessage: `${resp.status} ${resp.statusText}`, unread: true};
  }
}

// ready waits for every edit to be kept on the server; false, with the reason shown, when one isn't
async function ready(): Promise<boolean> {
  proposeError.value = '';
  if (await cs.drain()) return true;
  proposeError.value = unkept.value ? t.live_unkept_wait : t.live_pick_first;
  return false;
}

// answer handles what Save, Save and ask and Try answer when the changes can't go out as they are; true when handled
const moved = ref<HeadMoved | null>(null);
const movedPicks = ref<Record<string, 'mine' | 'live'>>({});
const movedBox = ref<HTMLDialogElement | null>(null);
async function answer(resp: Response, json: Record<string, any>): Promise<boolean> {
  if (resp.status === 409 && json.changed) {
    sync.conflict(json.path, json.current ?? null);
  } else if (resp.status === 409 && json.head_moved) {
    moved.value = json.head_moved;
    movedPicks.value = {};
    await nextTick();
    movedBox.value!.showModal();
  } else if (resp.status === 403 && json.can_ask !== undefined) {
    refused.value = json.errorMessage;
    if (!json.can_ask) proposeError.value = json.errorMessage;
  } else if (json.errors) {
    findings.value = json.errors;
  } else {
    return false;
  }
  return true;
}

async function save() {
  if (busy.value || why.value) return;
  saving.value = true;
  findings.value = [];
  try {
    if (!await ready()) return;
    const resp = await POST(`${live.unsaved_link}/save`, {data: {rows: picks()}});
    const json = await jsonOf(resp);
    if (resp.ok) {
      // the page's own pipeline only: another saved file's start rule says nothing about this one
      keepToast(live.repo, {
        kind: 'saved', version: json.version, previous: json.version ? json.version - 1 : 0, commit: json.commit,
        next_push: json.next_push?.[props.file], next_push_in: json.next_push_in?.[props.file],
      });
      leavePage();
      return;
    }
    if (!await answer(resp, json)) proposeError.value = json.errorMessage ?? resp.statusText;
  } catch (err) {
    proposeError.value = String(err);
  } finally {
    saving.value = false;
  }
}

// applyMoved takes the person's picks, then Save goes again
async function applyMoved() {
  const m = moved.value!;
  const {files: next, touched, dropped} = resolveMoved(cs.files.value, m, movedPicks.value);
  for (const row of new Set(touched.map((p) => sync.rowOf(p)))) sync.rebase(row, m.head);
  cs.set(next);
  movedBox.value?.close();
  moved.value = null;
  if (dropped && !await ready()) return;
  if (dropped) leavePage(); // the page shows the live version of what was dropped
  else await save();
}

// Save and ask for review: the check first, then who to ask
const promoteDialog = ref<InstanceType<typeof PipelinePromoteDialog> | null>(null);
const suggested = ref('');
const promoteState = {proposal, suggested};
// askRows are the rows a Save and ask sends: one too large to open with the page, or else all of the page's
const askRows = ref<{path: string; version: number}[] | null>(null);
async function ask(rows: {path: string; version: number}[] | null = null) {
  if (busy.value || why.value || !live.can_ask) return;
  checking.value = true;
  findings.value = [];
  askRows.value = rows;
  try {
    if (!rows && !await ready()) return;
    const resp = await POST(`${live.unsaved_link}/check`, {data: {rows: rows ?? picks()}});
    const json = await jsonOf(resp);
    if (!resp.ok) {
      if (!await (rows ? rowAnswer : answer)(resp, json)) proposeError.value = json.errorMessage ?? resp.statusText;
      return;
    }
    const snap = cs.files.value;
    const pfs: ProposalFile[] = (json.files as (Omit<ProposalFile, 'rows'> & {original?: string; content?: string})[]).map(({original, content, ...f}) => {
      const s = askRows.value ? undefined : snap[f.path]; // a row the page didn't open shows as the check read it
      if (s) return {...f, rows: lineDiff(s.original, s.op === 'delete' ? '' : s.content)};
      return {...f, rows: original !== undefined || content !== undefined ? lineDiff(original ?? '', content ?? '') : null};
    });
    proposal.value = {
      snap: {}, branch: json.branch, base: live.branch, title: '', files: pfs, oks: json.others_oks, pull: null, fork: null, save: null, pullsOff: false,
      draftBranch: '', draftLink: '', mode: 'new', fromDraft: true, promote: true, head: json.head, review: json.review ?? {approvals: 0, candidates: []},
      asked: [], ask: true, error: '', fields: {}, sending: false,
    };
    suggested.value = json.title;
    await nextTick();
    promoteDialog.value!.open();
  } catch (err) {
    proposeError.value = String(err);
  } finally {
    checking.value = false;
  }
}
async function sendAsk() {
  const p = proposal.value!;
  p.sending = true;
  p.error = '';
  p.fields = {};
  try {
    const resp = await POST(`${live.unsaved_link}/ask`, {data: {
      rows: askRows.value ?? picks(), head: p.head, note: p.title, reviewers: p.asked.filter((c) => !c.team).map((c) => c.id), teams: p.asked.filter((c) => c.team).map((c) => c.id),
    }});
    const json = await jsonOf(resp);
    if (resp.ok) {
      leavePage(); // the bar then says who it waits for
      return;
    }
    if (json.stale) {
      closeAsk();
      await ask(askRows.value); // production changed since the check: check again
    } else if (json.field) {
      p.fields = {[json.field === 'ask' ? 'ask' : 'title']: json.errorMessage};
    } else if (await (askRows.value ? rowAnswer : answer)(resp, json)) {
      closeAsk();
    } else {
      p.error = json.errorMessage ?? resp.statusText;
    }
  } catch (err) {
    p.error = String(err);
  } finally {
    if (proposal.value) proposal.value.sending = false;
  }
}
function closeAsk() {
  promoteDialog.value?.close();
  proposal.value = null;
}

const discardBox = ref<HTMLDialogElement | null>(null);
async function discardAll() {
  working.value = true;
  proposeError.value = '';
  try {
    sync.release();
    cs.discard();
    let ok = await cs.drain();
    for (const r of more) {
      const resp = await POST(`${live.unsaved_link}/discard`, {data: {path: r.path, version: r.version}});
      ok &&= resp.ok;
    }
    if (ok) leavePage();
    else proposeError.value = t.live_discard_partly;
  } catch (err) {
    proposeError.value = String(err);
  } finally {
    working.value = false;
  }
}

// a row too large to open with the page goes out, or away, by itself
async function rowAction(path: string, version: number, what: 'save' | 'discard') {
  if (busy.value) return;
  working.value = true;
  proposeError.value = '';
  try {
    const resp = what === 'save' ?
      await POST(`${live.unsaved_link}/save`, {data: {rows: [{path, version}]}}) :
      await POST(`${live.unsaved_link}/discard`, {data: {path, version}});
    const json = await jsonOf(resp);
    if (resp.ok) {
      if (what === 'save') keepToast(live.repo, {kind: 'saved', version: json.version, previous: json.version ? json.version - 1 : 0, commit: json.commit});
      leavePage();
    } else if (!await rowAnswer(resp, json)) {
      proposeError.value = json.errorMessage ?? resp.statusText;
    }
  } catch (err) {
    proposeError.value = String(err);
  } finally {
    working.value = false;
  }
}
// rowAnswer is answer for a row the page didn't open, which nothing here can pick over: a newer copy of it reloads the
// page, and production changing its files says so
async function rowAnswer(resp: Response, json: Record<string, any>): Promise<boolean> {
  if (resp.status === 409 && json.changed) {
    leavePage();
  } else if (resp.status === 409 && json.head_moved) {
    proposeError.value = json.errorMessage;
  } else {
    return answer(resp, json);
  }
  return true;
}

async function undo() {
  const tst = toast.value!;
  if (busy.value || !tst.commit) return;
  working.value = true;
  proposeError.value = '';
  try {
    const resp = await POST(live.undo_link, {data: {commit: tst.commit}});
    const json = await jsonOf(resp);
    if (resp.ok && json.waiting) {
      toast.value = {kind: 'undo_waiting', url: json.url};
    } else if (resp.ok) {
      keepToast(live.repo, {kind: 'note', text: format(t.live_undone, tst.previous ?? 0)});
      leavePage();
    } else {
      toast.value = {...tst, commit: '', text: json.errorMessage ?? resp.statusText}; // the save stays; History can still put it back
    }
  } catch (err) {
    proposeError.value = String(err);
  } finally {
    working.value = false;
  }
}

async function takeBack(a: AskWaiting) {
  if (busy.value) return;
  working.value = true;
  try {
    if (!await ready()) return;
    const resp = await POST(`${live.unsaved_link}/take-back`, {data: {pull: a.number, head: a.head}});
    const json = await jsonOf(resp);
    if (resp.ok || (resp.status === 404 && !json.unread)) { // the server's 404: the request is gone already
      if (json.problem) keepToast(live.repo, {kind: 'note', text: json.problem});
      leavePage();
    } else {
      proposeError.value = json.errorMessage ?? resp.statusText;
    }
  } catch (err) {
    proposeError.value = String(err);
  } finally {
    working.value = false;
  }
}

async function oldDraft(o: OldDraft, what: 'import' | 'discard') {
  if (busy.value) return;
  working.value = true;
  proposeError.value = '';
  try {
    if (what === 'import' && !await ready()) return;
    const resp = await POST(`${live.unsaved_link}/old-draft/${what}`, {data: {branch: o.branch, head: o.head}});
    const json = await jsonOf(resp);
    if (resp.ok) leavePage();
    else proposeError.value = json.errorMessage ?? resp.statusText;
  } catch (err) {
    proposeError.value = String(err);
  } finally {
    working.value = false;
  }
}
const oldChanges = (o: OldDraft) => {
  const n = o.changes.reduce((s, c) => s + Math.max(1, c.changes), 0);
  return format(n === 1 ? t.live_changes_in_one : t.live_changes_in, n, listed(o.changes.map((c) => c.path)));
};

async function keepBoth(o: OlderCopy) {
  if (busy.value) return;
  working.value = true;
  try {
    proposeError.value = await cs.keepBoth(o);
  } catch (err) {
    proposeError.value = String(err);
  } finally {
    working.value = false;
  }
}

function keepMine(row: string) {
  sync.keepMine(row);
}
function takeTheirs(row: string) {
  sync.adopt(row);
  leavePage(); // the page opens with their copy
}
const conflictText = (c: {row: string; files: string[]; current: unknown}) => format(c.current ? t.live_changed_newer : t.live_changed_gone, listed(c.files.length ? c.files : [c.row]));

// Try first: the Run menu's Try my unsaved changes, or the bar's button on pages without that menu
const tryDialog = ref<InstanceType<typeof PipelineTryDialog> | null>(null);
// Save and Discard sit in the page's top bar, where they're seen without scrolling; pages without one keep them here
const subnavSave = document.querySelector<HTMLElement>('#pipelines-subnav-save');
const subnavErrs = document.querySelector<HTMLElement>('#pipelines-subnav-errs');
const runTrySlot = document.querySelector<HTMLElement>('#pb-run-try-slot');
const runMenu = runTrySlot?.closest<HTMLElement>('.pb-run-menu');
const canTry = computed(() => Boolean(live.try_link) && count.value > 0);
watchEffect(() => runMenu?.classList.toggle('tw-hidden', !Number(runMenu.getAttribute('data-run-now')) && !canTry.value));
async function tryFirst() {
  if (busy.value || why.value) return;
  if (await ready()) tryDialog.value!.open();
}

onMounted(() => {
  if (toast.value?.kind === 'saved' && count.value > 0) toast.value = null; // edits made since show the editing bar
});
</script>

<template>
  <div>
    <Teleport v-if="findings.length || proposeError" :to="subnavErrs ?? 'body'" :disabled="!subnavErrs">
      <div class="pb-warn pb-propose-errs">
        <div v-if="proposeError">{{ proposeError }}</div>
        <template v-if="findings.length">
          <div>{{ t.propose_fix_first }}</div>
          <div v-for="f in findings" :key="f.file + f.field + f.message">
            <a v-if="findingLink(f)" :href="findingLink(f)" class="tw-font-mono">{{ f.file && f.file !== file ? `${f.file} › ` : '' }}{{ f.field || f.file }}</a>
            <span v-else class="tw-font-mono">{{ f.field }}</span>: {{ f.message }}
          </div>
        </template>
      </div>
    </Teleport>
    <div v-for="(why_, row) in failed" :key="'f' + row" class="pb-warn pb-row" data-testid="live-unkept">
      <span class="tw-flex-1">{{ format(t.live_unkept, listed(sync.rowPaths(String(row)).length ? sync.rowPaths(String(row)) : [String(row)]), why_) }}</span>
      <button type="button" class="pb-btn" @click="sync.retry(String(row))">{{ t.live_retry }}</button>
    </div>
    <div v-for="c in conflicts" :key="'c' + c.row" class="pb-warn pb-row" data-testid="live-conflict">
      <span class="tw-flex-1">{{ conflictText(c) }}</span>
      <button type="button" class="pb-btn" :disabled="busy" @click="keepMine(c.row)">{{ t.keep_mine }}</button>
      <button type="button" class="pb-btn" :disabled="busy" @click="takeTheirs(c.row)">{{ t.live_take_theirs }}</button>
    </div>
    <div v-for="o in older" :key="'b' + o.branch + o.path" class="pb-warn pb-row" data-testid="live-browser-copy">
      <span class="tw-flex-1">{{ format(t.live_browser_copy, o.path) }}</span>
      <button type="button" class="pb-btn" :disabled="busy" data-testid="live-keep-both" @click="keepBoth(o)">{{ t.live_keep_both }}</button>
      <button type="button" class="pb-btn" :disabled="busy" @click="cs.dropOlder(o)">{{ t.live_discard_it }}</button>
    </div>
    <div v-for="o in overlaps" :key="'o' + o.file" class="pb-warn pb-row" data-testid="live-overlap">
      <span class="tw-flex-1">{{ format(t.live_overlap, o.file) }}</span>
      <button v-for="r in o.rows" :key="r" type="button" class="pb-btn" :disabled="busy" @click="cs.pick(o.file, r)">{{ format(t.live_overlap_keep, r) }}</button>
    </div>
    <div v-for="o in live.old_drafts" :key="'d' + o.branch" class="pb-note-line pb-row" data-testid="live-old-draft">
      <span class="tw-flex-1">
        {{ o.pull ? format(t.live_taken_back, o.pull, oldChanges(o)) : format(t.live_old_draft, oldChanges(o)) }}
        <span v-if="o.problem" class="pb-err">{{ o.problem }}</span>
      </span>
      <button type="button" class="pb-btn" :disabled="busy || Boolean(o.problem) || unkept" @click="oldDraft(o, 'import')">{{ t.live_take_in }}</button>
      <button type="button" class="pb-btn" :disabled="busy" @click="oldDraft(o, 'discard')">{{ t.live_discard_it }}</button>
    </div>
    <div v-if="more.length" class="pb-warn" data-testid="live-more">
      <div>{{ t.live_too_large }}</div>
      <div v-for="r in more" :key="r.path" class="pb-row">
        <span class="tw-flex-1 tw-font-mono">{{ listed(r.files.map((f) => f.path)) }}</span>
        <button type="button" class="pb-btn" :disabled="busy" @click="rowAction(r.path, r.version, 'discard')">{{ t.discard }}</button>
        <button v-if="!askMode" type="button" class="pb-btn on" :disabled="busy" @click="rowAction(r.path, r.version, 'save')">{{ t.live_save }}</button>
        <button v-else type="button" class="pb-btn go" :disabled="busy || !live.can_ask" :title="live.can_ask ? '' : t.live_pulls_off" @click="ask([{path: r.path, version: r.version}])">{{ t.live_save_ask }}</button>
      </div>
    </div>
    <div v-if="count > 0 && live.linked > 1" class="pb-warn" data-testid="live-linked">
      {{ format(t.live_linked, live.linked) }} {{ hintBefore }}<a :href="live.settings_link"><b>{{ t.live_needs_review }}</b></a>{{ hintAfter }}
    </div>

    <div v-for="a in live.asks" :key="'a' + a.number" class="pb-save" data-testid="live-asks">
      <span class="pb-dot" :class="a.review?.state === 'changes' || a.review?.state === 'blocked' ? 'd-fail' : 'd-wait'"/>
      <span class="pb-save-info"><b>{{ reviewText(a.review) }}</b> · <span class="tw-font-mono">{{ listed(a.files) }}</span></span>
      <a class="pb-btn" :href="a.url">{{ t.live_open_pull }}</a>
      <button type="button" class="pb-btn" :disabled="busy || unkept" data-testid="live-take-back" @click="takeBack(a)">{{ t.take_back }}</button>
    </div>
    <div v-if="toast && count === 0" class="pb-toast" data-testid="live-toast">
      <template v-if="toast.kind === 'saved'">
        <b>{{ toast.version ? format(t.live_saved_n, toast.version) : t.live_saved }}</b>
        <span v-if="toast.next_push">{{ format(t.promote_next_push, toast.next_push) }}</span>
        <span v-for="g in byBranch(toast.next_push_in ?? [])" :key="g.branch" data-testid="live-next-push-in">{{ format(t.live_next_push_in, g.branch, listed(g.repos)) }}</span>
        <span class="tw-flex-1"/>
        <span v-if="toast.text" class="pb-err">{{ toast.text }} <a :href="live.history_link">{{ t.history }}</a></span>
        <span v-else-if="toast.commit" class="tw-flex tw-items-center tw-gap-2 tw-whitespace-nowrap">
          <button type="button" class="pb-lk" :disabled="busy" data-testid="live-undo" @click="undo">{{ t.live_undo }}</button>
          <span v-if="toast.previous" class="pb-faint">{{ format(t.live_undo_back, toast.previous) }}</span>
        </span>
      </template>
      <template v-else-if="toast.kind === 'undo_waiting'">
        <b>{{ t.live_undo_waiting }}</b><span class="tw-flex-1"/><a class="pb-lk" :href="toast.url">{{ t.live_open_pull }}</a>
      </template>
      <span v-else>{{ toast.text }}</span>
    </div>
    <Teleport v-if="count > 0" :to="subnavSave ?? 'body'" :disabled="!subnavSave">
      <div class="pb-save" data-testid="live-bar-unsaved">
        <span class="pb-dot d-wait"/>
        <span class="pb-save-info">
          <button v-if="files > 1" type="button" class="pb-lk" :aria-expanded="showFiles" @click="showFiles = !showFiles">{{ unsavedText }}</button>
          <span v-else>{{ unsavedText }}</span>
          <span v-if="unkept" class="pb-faint"> · {{ t.live_saving_copy }}</span>
          <span v-if="refused" class="pb-note"> · {{ refused }}</span>
          <span v-else-if="!live.can_save && live.why" class="pb-note"> · {{ live.why }}</span>
        </span>
        <button type="button" class="pb-btn" :disabled="busy" data-testid="live-discard" @click="discardBox!.showModal()">{{ t.discard }}</button>
        <button v-if="canTry && !runTrySlot" type="button" class="pb-btn" :disabled="busy || Boolean(why)" :title="why" data-testid="live-try" @click="tryFirst">▶ {{ t.live_try_first }}</button>
        <button
          v-if="askMode" type="button" class="pb-btn go" :disabled="busy || Boolean(why) || !live.can_ask" :title="live.can_ask ? why : t.live_pulls_off"
          data-testid="live-save-ask" @click="ask()"
        >
          {{ checking ? t.live_checking : t.live_save_ask }}
        </button>
        <button v-else type="button" class="pb-btn go" :disabled="busy || Boolean(why)" :title="why" data-testid="live-save" @click="save">{{ saving ? t.live_saving : t.live_save }}</button>
        <ul v-if="showFiles" class="pb-live-files tw-w-full">
          <li v-for="p in allFiles" :key="p"><a v-if="fileLink(p)" :href="fileLink(p)" class="tw-font-mono">{{ p }}</a><span v-else class="tw-font-mono">{{ p }}</span></li>
        </ul>
      </div>
    </Teleport>
    <div v-else-if="!toast || toast.kind !== 'saved' || toast.text" class="pb-save" data-testid="live-bar-live">
      <span class="pb-dot d-ok"/>
      <span class="pb-save-info">
        <b>{{ t.live_label }}</b>{{ live.version ? ` · ${format(t.version_n, live.version)}` : '' }}
        <template v-if="live.saved_unix"> · {{ t.live_saved_word }} <relative-time :datetime="iso(live.saved_unix)" prefix=""/>{{ live.saved_by_you ? ` ${t.promoted_by_you}` : live.saved_by ? ` ${format(t.promoted_by, live.saved_by)}` : '' }}</template>
      </span>
      <a class="pb-btn" :href="live.history_link" data-testid="live-history">{{ t.history }}</a>
    </div>

    <dialog ref="discardBox" class="pb-mbox" aria-labelledby="pb-live-discard-h" @cancel.prevent="!working && discardBox?.close()">
      <div>
        <div id="pb-live-discard-h" class="pb-mbox-h">{{ t.live_discard_title }}</div>
        <div class="pb-mbox-b">
          <div>{{ format(t.discard_draft_lost, listed(allFiles)) }}</div>
          <div v-if="proposeError" class="pb-err">{{ proposeError }}</div>
          <div class="pb-row">
            <span class="tw-flex-1"/>
            <button type="button" class="pb-btn" :disabled="working" @click="discardBox?.close()">{{ t.cancel }}</button>
            <button type="button" class="pb-btn pb-btn-danger" :disabled="working" data-testid="live-discard-go" @click="discardAll">{{ t.discard }}</button>
          </div>
        </div>
      </div>
    </dialog>

    <dialog ref="movedBox" class="pb-mbox" aria-labelledby="pb-live-moved-h" @cancel.prevent="movedBox?.close()">
      <div v-if="moved">
        <div id="pb-live-moved-h" class="pb-mbox-h">{{ t.live_moved_title }}</div>
        <div class="pb-mbox-b">
          <div>{{ t.live_moved_pick }}</div>
          <fieldset v-for="f in moved.files" :key="f.path" class="pb-radios">
            <legend class="tw-font-mono">{{ f.path }}{{ f.gone ? ` · ${t.live_moved_gone}` : '' }}</legend>
            <div v-if="f.folder">{{ t.live_moved_folder }}</div>
            <template v-else>
              <label><input v-model="movedPicks[f.path]" type="radio" :name="`pb-moved-${f.path}`" value="mine"> <span>{{ t.keep_mine }}</span></label>
              <label><input v-model="movedPicks[f.path]" type="radio" :name="`pb-moved-${f.path}`" value="live"> <span>{{ t.live_take_live }}</span></label>
            </template>
          </fieldset>
          <div class="pb-row">
            <span class="tw-flex-1"/>
            <button type="button" class="pb-btn" @click="movedBox?.close()">{{ t.cancel }}</button>
            <button type="button" class="pb-btn on" :disabled="moved.files.some((f) => !movedPicks[f.path])" data-testid="live-moved-go" @click="applyMoved">{{ t.live_save }}</button>
          </div>
        </div>
      </div>
    </dialog>

    <Teleport v-if="runTrySlot && canTry" :to="runTrySlot">
      <a class="item" :class="{disabled: busy || why}" href="#" data-testid="run-try" @click.prevent="tryFirst"><b>▶ {{ t.try_unsaved }}</b><small class="pb-mi-desc">{{ t.try_unsaved_desc }}</small></a>
    </Teleport>
    <PipelineTryDialog v-if="live.try_link" ref="tryDialog" :link="live.try_link" :page="file" :branch="live.branch" :rows="picks" :texts="t"/>
    <PipelinePromoteDialog
      v-if="proposal?.promote" ref="promoteDialog" :state="promoteState" :texts="t" :heading="t.live_save_ask"
      :labels="{go: t.promote_ask_go, going: t.promote_asking, ask: t.promote_ask_go}" @send="sendAsk" @close="closeAsk"
    />
  </div>
</template>
