<script setup lang="ts">
import {computed, nextTick, onMounted, ref, watchEffect} from 'vue';
import SvgIcon from './SvgIcon.vue';
import PipelineFileNotes from './PipelineFileNotes.vue';
import PipelinePromoteDialog from './PipelinePromoteDialog.vue';
import PipelineTryDialog from './PipelineTryDialog.vue';
import PipelineLiveBar from './PipelineLiveBar.vue';
import {format, isPipelinePath, type Changeset, type DiffRow} from './PipelineNodeEditor.utils.ts';
import {leavePage, type PipelineDraft, type ProposalFinding} from './pipelineDraft.ts';

const props = defineProps<{
  d: PipelineDraft; file: string; texts: Record<string, string>;
  blocked: string; // why Propose can't run now, '' when it can
  node?: string; // the page's node, whose findings show on its own fields
  nodeLink?: string;
  filesLink?: string; // another file's page, its path appended
}>();
const emit = defineEmits<{discard: []}>();
const t = props.texts;
const d = props.d;
const {busy, frozen, proposal, findings, proposeError, opened, saving, draftExists} = d;
const {total, fileCount} = d.cs;
const bar = d.bar; // a draft saver's: production or their draft

const dialog = ref<HTMLDialogElement | null>(null); // opened modal: the browser keeps focus in it and the page inert
const promoteDialog = ref<InstanceType<typeof PipelinePromoteDialog> | null>(null);
const promoteState = {proposal, suggested: d.suggested}; // refs, which the dialog reads and fills
const unsaved = computed(() => {
  if (fileCount.value > 1) return format(t.unsaved_files, total.value, fileCount.value);
  return total.value === 1 ? t.unsaved_one : t.unsaved_many.replace('%d', String(total.value));
});
const several = computed(() => (proposal.value?.files.length ?? 0) > 1);
const dialogTitle = computed(() => {
  return several.value ? format(t.propose_title_files, proposal.value!.files.length) : format(t.propose_title, proposal.value!.files[0].path.split('/').pop()!);
});
// reviewText is the waiting bar's words
const reviewText = computed(() => {
  const r = bar?.review;
  if (!r) return '';
  if (r.state === 'changes') return format(t.review_changes, r.names.join(', '));
  if (r.state === 'blocked') return format(t.review_blocked, r.why ?? '');
  if (r.state === 'approved') return t.review_approved;
  if (!r.names.length) return t.review_waiting_none;
  if (r.names.length === 1) return format(t.review_waiting_one, r.names[0]);
  if (r.names.length === 2) return format(t.review_waiting_two, r.names[0], r.names[1]);
  return format(t.review_waiting_many, r.names[0], r.names.length - 1);
});
function findingLink(f: ProposalFinding): string {
  if (f.file && f.file !== props.file) return props.filesLink ? props.filesLink + encodeURIComponent(f.file) : '';
  return f.node && f.node !== props.node && props.nodeLink ? props.nodeLink.replace('{node}', f.node) : '';
}

async function propose() {
  if (!await d.check(() => props.blocked)) return;
  await nextTick();
  dialog.value!.showModal();
}
async function proposeDraft() {
  if (!await d.checkDraft()) return;
  await nextTick();
  promoteDialog.value!.open();
}
const iso = (unix?: number) => new Date((unix ?? 0) * 1000).toISOString();
const savedChanges = computed(() => {
  const n = bar?.count ?? 0;
  return n === 1 ? t.draft_changes_one : format(t.draft_changes_many, n);
});
const lost = computed(() => {
  const names = bar?.changes ?? [];
  const shown = names.slice(0, 5).join(', ');
  return format(t.discard_draft_lost, names.length > 5 ? format(t.and_more, shown, names.length - 5) : shown);
});
const discardBox = ref<HTMLDialogElement | null>(null);
const discarding = ref(false);
function askDiscard() {
  discardBox.value!.showModal();
}
const tryDialog = ref<InstanceType<typeof PipelineTryDialog> | null>(null);
const triedUnsaved = ref(false); // Save and try saved on this page, which shows the draft only once it reloads
async function saveAndTry() {
  if (!await d.save(true)) return;
  triedUnsaved.value = true;
  tryDialog.value!.open();
}
function tryClosed() {
  if (triedUnsaved.value) leavePage(bar!.on === 'draft' ? undefined : bar!.draft_link);
}
// the page's ▶ Run menu takes Try my unsaved changes: unsaved edits are saved first, else the saved draft runs
const runTrySlot = document.querySelector<HTMLElement>('#pb-run-try-slot');
// Save and Discard sit in the page's top bar, where they're seen without scrolling; pages without one keep them here
const subnavSave = document.querySelector<HTMLElement>('#pipelines-subnav-save');
const subnavErrs = document.querySelector<HTMLElement>('#pipelines-subnav-errs');
const runMenu = runTrySlot?.closest<HTMLElement>('.pb-run-menu');
const tryNow = computed<'' | 'unsaved' | 'draft'>(() => {
  if (!bar?.try_link) return '';
  if (total.value > 0) return 'unsaved';
  const waits = bar.head && bar.pull && (bar.on === 'others' || bar.review);
  return bar.head && !waits ? 'draft' : '';
});
if (!d.cs.live) watchEffect(() => runMenu?.classList.toggle('tw-hidden', !Number(runMenu.getAttribute('data-run-now')) && !tryNow.value)); // live: the live bar's
function tryFromMenu() {
  if (frozen.value) return;
  if (tryNow.value === 'unsaved') saveAndTry();
  else tryDialog.value!.open();
}
const conflictBox = ref<HTMLDialogElement | null>(null);
const conflicts = ref<string[]>([]);
const picks = ref<Record<string, string>>({});
async function update() {
  const files = await d.updateDraft();
  if (!files.length) return;
  conflicts.value = files;
  picks.value = {};
  await nextTick();
  conflictBox.value!.showModal();
}
async function resolve() {
  const files = await d.updateDraft(picks.value);
  if (files.length) conflicts.value = files; // more than the dialog had: production moved again
}
async function confirmDiscard() {
  discarding.value = true;
  try {
    if (await d.discardDraft()) discardBox.value?.close();
  } finally {
    discarding.value = false;
  }
}
function end() {
  dialog.value?.close(); // gives focus back to Propose changes
  promoteDialog.value?.close();
  proposal.value = null;
}
function close() {
  if (proposal.value && !proposal.value.sending) end();
}
async function send() {
  if (proposal.value!.promote) {
    if (await d.promote()) end();
    return;
  }
  const snap = proposal.value!.snap;
  if (!await d.send()) return;
  end();
  if (opened.value?.added || opened.value?.saved) afterAdd(snap);
}
// afterAdd shows the branch as the added or saved commit left it: the page again, or where its own file went
function afterAdd(snap: Changeset) {
  const to = Object.keys(snap).find((p) => snap[p].from === props.file);
  if (props.filesLink && to && isPipelinePath(to)) leavePage(props.filesLink + encodeURIComponent(to));
  else if (props.filesLink && (to || snap[props.file]?.op === 'delete')) leavePage(props.filesLink);
  else leavePage();
}
function clearField(name: string) {
  const p = proposal.value!;
  p.fields = Object.fromEntries(Object.entries(p.fields).filter(([k]) => k !== name));
}
const diffPrefix = (row: DiffRow) => ({c: '  ', a: '+ ', r: '- ', gap: '', nonl: ''})[row.kind];
const triggerSentences: Record<string, string> = {same_branch: t.propose_same_branch, other_branch: t.propose_other_branch, tag: t.propose_tag, newest_tag: t.propose_newest_tag, version: t.propose_version, version_ask: t.propose_version_ask};
const addSentences: Record<string, string> = {...triggerSentences, same_branch: t.propose_add_same_branch, newest_tag: t.propose_add_newest_tag}; // no merge first
const adding = computed(() => proposal.value?.mode === 'add' || proposal.value?.mode === 'save'); // a commit onto the page's branch, no merge first
// try=1 or promote=1, from a task draft's card in the chat, opens that dialog once
onMounted(() => {
  const url = new URL(window.location.href);
  const want = url.searchParams.get('try') === '1' ? 'try' : url.searchParams.get('promote') === '1' ? 'promote' : '';
  if (!want) return;
  url.searchParams.delete('try');
  url.searchParams.delete('promote');
  window.history.replaceState(window.history.state, '', url);
  if (!bar?.head || bar.on !== 'draft' || total.value > 0) return;
  if (want === 'try' && bar.try_link) tryDialog.value?.open();
  if (want === 'promote' && bar.changes.length) proposeDraft();
});
</script>

<template>
  <PipelineLiveBar v-if="d.cs.live" :d="d" :file="file" :texts="t" :blocked="blocked" :node="node" :node-link="nodeLink" :files-link="filesLink"/>
  <div v-else>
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
    <div v-if="draftExists" class="pb-warn">
      {{ t.draft_exists }} <a :href="draftExists" @click.prevent="leavePage(draftExists)">{{ t.open_draft }}</a>
    </div>
    <div v-if="bar?.head && bar.production_moved" class="pb-warn pb-row" data-testid="draft-production-moved">
      <span class="tw-flex-1">{{ t.production_moved }}</span>
      <button type="button" class="pb-btn" :disabled="frozen || total > 0" :title="total > 0 ? t.update_save_first : ''" @click="update">{{ t.update_draft }}</button>
    </div>
    <Teleport v-if="total > 0" :to="subnavSave ?? 'body'" :disabled="!subnavSave">
      <div class="pb-save" data-testid="draft-bar-unsaved">
        <span class="pb-dot" :class="{'d-wait': !bar}"/><span class="tw-whitespace-nowrap">{{ unsaved }}</span>
        <span v-if="d.fork" class="pb-note" data-testid="propose-fork">{{ format(d.forkNew ? t.propose_fork_new : t.propose_fork, d.fork) }}</span>
        <span class="tw-flex-1"/>
        <button type="button" class="pb-btn" :disabled="busy > 0 || frozen" @click="emit('discard')">{{ t.discard }}</button>
        <button v-if="bar?.try_link && !runTrySlot" type="button" class="pb-btn" :disabled="frozen" data-testid="draft-save-try" @click="saveAndTry">▶ {{ t.save_and_try }}</button>
        <button v-if="bar" type="button" class="pb-btn on" :disabled="frozen" @click="d.save()">{{ saving ? t.saving_draft : t.save_draft }}</button>
        <button v-else type="button" class="pb-btn on" :disabled="Boolean(blocked) || frozen" :title="blocked" @click="propose">{{ t.propose }}</button>
      </div>
    </Teleport>
    <div v-else-if="bar?.on === 'others' && bar.head && bar.pull" class="pb-save" data-testid="draft-bar-ask">
      <span class="pb-dot d-wait"/>
      <span class="pb-save-info"><b>{{ format(t.others_ask, bar.owner_name!) }}</b> · {{ savedChanges }}</span>
      <a class="pb-btn" :href="bar.pull.url">{{ t.open_review }}</a>
      <button type="button" class="pb-btn go" :disabled="frozen" data-testid="draft-promote" @click="proposeDraft">{{ t.promote }}</button>
    </div>
    <div v-else-if="bar?.head && bar.pull && bar.review" class="pb-save" data-testid="draft-bar-waiting">
      <span class="pb-dot" :class="bar.review.state === 'changes' || bar.review.state === 'blocked' ? 'd-fail' : 'd-wait'"/>
      <span class="pb-save-info"><b>{{ reviewText }}</b> · {{ savedChanges }}</span>
      <a class="pb-btn" :href="bar.pull.url">{{ t.open_review }}</a>
      <button type="button" class="pb-btn" :disabled="frozen" data-testid="draft-take-back" @click="d.takeBack()">{{ t.take_back }}</button>
    </div>
    <div v-else-if="bar?.head" class="pb-save" data-testid="draft-bar-saved">
      <span class="pb-dot d-wait"/>
      <span class="pb-save-info"><b v-if="bar.task"><a :href="bar.task.link">{{ format(t.task_draft_label, bar.task.agent, bar.task.title) }}</a></b><b v-else>{{ t.draft_label }}</b> · {{ t.draft_saved }} <relative-time :datetime="iso(bar.saved_unix)" prefix=""/> · {{ savedChanges }}</span>
      <button v-if="bar.try_link && !runTrySlot" type="button" class="pb-btn" :disabled="frozen" data-testid="draft-try" @click="tryDialog!.open()">▶ {{ t.try_draft }}</button>
      <button type="button" class="pb-btn" :disabled="frozen" @click="askDiscard">{{ t.discard_draft }}</button>
      <a v-if="bar.pull" :href="bar.pull.url">#{{ bar.pull.number }}</a>
      <button type="button" class="pb-btn go" :disabled="Boolean(blocked) || frozen || !bar.changes.length" :title="blocked" data-testid="draft-promote" @click="proposeDraft">{{ bar.can_promote ? bar.task ? t.apply : t.promote : t.ask_to_promote }}</button>
    </div>
    <div v-else-if="opened" class="pb-save">
      <span class="pb-dot d-ok"/><a :href="opened.url">{{ opened.saved ? format(t.propose_saved, opened.saved) : format(opened.added ? t.propose_added : t.propose_opened, opened.number) }}</a>
      <span v-if="opened.warn" class="pb-err">{{ opened.warn }}</span>
    </div>
    <div v-else-if="bar" class="pb-save" data-testid="draft-bar-production">
      <span class="pb-dot d-ok"/>
      <span class="pb-save-info"><b>{{ t.in_production }}</b>{{ bar.version ? ` · ${format(t.version_n, bar.version)}` : '' }} · {{ t.promoted }} <relative-time :datetime="iso(bar.promoted_unix)" prefix=""/>{{ bar.promoted_by_you ? ` ${t.promoted_by_you}` : bar.promoted_by ? ` ${format(t.promoted_by, bar.promoted_by)}` : '' }}</span>
      <a v-if="bar.history_link" class="pb-btn" :href="bar.history_link" data-testid="draft-bar-history">{{ t.history }}</a>
    </div>

    <dialog v-if="bar?.head" ref="conflictBox" class="pb-mbox" aria-labelledby="pb-conflict-h" @cancel.prevent="!saving && conflictBox?.close()">
      <div>
        <div id="pb-conflict-h" class="pb-mbox-h">{{ t.update_title }}</div>
        <div class="pb-mbox-b">
          <div>{{ t.update_pick }}</div>
          <fieldset v-for="f in conflicts" :key="f" class="pb-radios" :disabled="saving">
            <legend class="tw-font-mono">{{ f }}</legend>
            <label><input v-model="picks[f]" type="radio" :name="`pb-pick-${f}`" value="mine"> <span>{{ t.keep_mine }}</span></label>
            <label><input v-model="picks[f]" type="radio" :name="`pb-pick-${f}`" value="production"> <span>{{ t.use_production }}</span></label>
          </fieldset>
          <div v-if="proposeError" class="pb-err">{{ proposeError }}</div>
          <div class="pb-row">
            <span class="tw-flex-1"/>
            <button type="button" class="pb-btn" :disabled="saving" @click="conflictBox?.close()">{{ t.cancel }}</button>
            <button type="button" class="pb-btn on" :disabled="saving || conflicts.some((f) => !picks[f])" @click="resolve">{{ t.update_draft }}</button>
          </div>
        </div>
      </div>
    </dialog>

    <dialog v-if="bar?.head" ref="discardBox" class="pb-mbox" aria-labelledby="pb-discard-h" @cancel.prevent="!discarding && discardBox?.close()">
      <div>
        <div id="pb-discard-h" class="pb-mbox-h">{{ t.discard_draft_title }}</div>
        <div class="pb-mbox-b">
          <div>{{ lost }}</div>
          <div v-if="bar.task" class="pb-note">{{ format(t.discard_task_draft, bar.task.agent) }}</div>
          <div v-if="bar.pull" class="pb-note">{{ format(t.discard_draft_pull, bar.pull.number) }}</div>
          <div v-if="proposeError" class="pb-err">{{ proposeError }}</div>
          <div class="pb-row">
            <span class="tw-flex-1"/>
            <button type="button" class="pb-btn" :disabled="discarding" @click="discardBox?.close()">{{ t.cancel }}</button>
            <button type="button" class="pb-btn pb-btn-danger" :disabled="discarding" @click="confirmDiscard">{{ t.discard_draft }}</button>
          </div>
        </div>
      </div>
    </dialog>

    <Teleport v-if="runTrySlot && tryNow" :to="runTrySlot">
      <a class="item" :class="{disabled: frozen}" href="#" data-testid="run-try" @click.prevent="tryFromMenu"><b>▶ {{ tryNow === 'unsaved' ? t.try_unsaved : t.try_my_draft }}</b><small class="pb-mi-desc">{{ t.try_unsaved_desc }}</small></a>
    </Teleport>
    <PipelineTryDialog v-if="bar?.try_link" ref="tryDialog" :link="bar.try_link" :page="file" :branch="bar.branch" :texts="t" @close="tryClosed"/>
    <PipelinePromoteDialog
      v-if="proposal?.promote" ref="promoteDialog" :state="promoteState" :texts="t" :heading="t.promote"
      :labels="{go: t.promote_go, going: t.promoting, ask: t.ask_to_promote}" @send="send" @close="close"
    />
    <dialog v-if="proposal && !proposal.promote" ref="dialog" class="pb-mbox" aria-labelledby="pb-propose-h" @cancel.prevent="close">
      <div>
        <div id="pb-propose-h" class="pb-mbox-h">{{ dialogTitle }}</div>
        <div class="pb-mbox-b">
          <fieldset v-if="proposal.pull || proposal.save" class="pb-radios pb-propose-where" :disabled="proposal.sending">
            <legend class="tw-sr-only">{{ t.propose_where }}</legend>
            <template v-if="proposal.save">
              <label :class="{off: !proposal.save.can_save}" data-testid="propose-save">
                <input v-model="proposal.mode" type="radio" name="pb-propose-where" value="save" :disabled="!proposal.save.can_save">
                <span>{{ format(t.propose_save_to, proposal.base) }}</span>
              </label>
              <div class="pb-note">{{ proposal.save.why || format(t.propose_save_note, proposal.base) }}</div>
            </template>
            <div v-if="proposal.pull" class="pb-propose-pull">
              <label :class="{off: !proposal.pull.can_push}">
                <input v-model="proposal.mode" type="radio" name="pb-propose-where" value="add" :disabled="!proposal.pull.can_push">
                <span>{{ format(t.propose_add_to, proposal.pull.number, proposal.pull.title) }}</span>
              </label>
              <a :href="proposal.pull.url" target="_blank" rel="noopener" :title="'#' + proposal.pull.number" :aria-label="'#' + proposal.pull.number"><SvgIcon name="octicon-link-external" :size="12"/></a>
            </div>
            <div v-if="proposal.pull?.why" class="pb-note">{{ proposal.pull.why }}</div>
            <label v-if="!proposal.pullsOff">
              <input v-model="proposal.mode" type="radio" name="pb-propose-where" value="new">
              <span>{{ format(t.propose_new_into, proposal.base) }}</span>
            </label>
          </fieldset>
          <div v-if="proposal.fromDraft" class="pb-note">{{ format(t.propose_from_draft, proposal.draftBranch) }}</div>
          <div v-else-if="!adding && proposal.mode && !proposal.fromDraft">
            <label class="pb-lbl" for="pb-propose-branch">{{ t.propose_branch }}</label>
            <input id="pb-propose-branch" v-model="proposal.branch" class="pb-in tw-font-mono" :disabled="proposal.sending || Boolean(proposal.draftBranch)" @input="clearField('branch')">
            <div v-if="proposal.draftLink" class="pb-note">{{ t.propose_draft_exists }} <a :href="proposal.draftLink">{{ proposal.draftBranch }}</a></div>
            <div v-else-if="proposal.draftBranch" class="pb-note">{{ t.propose_draft_branch }}</div>
            <div v-if="proposal.fields.branch" class="pb-err">{{ proposal.fields.branch }}</div>
          </div>
          <div v-if="proposal.mode">
            <label class="pb-lbl" for="pb-propose-title">{{ adding ? t.propose_commit_message : t.propose_pr_title }}</label>
            <input id="pb-propose-title" v-model="proposal.title" class="pb-in" :disabled="proposal.sending" @input="clearField('title')">
            <div v-if="proposal.fields.title" class="pb-err">{{ proposal.fields.title }}</div>
          </div>
          <div class="pb-lbl pb-diff-lbl">{{ t.propose_changes }}</div>
          <template v-for="pf in proposal.files" :key="pf.path">
            <div v-if="several || pf.op !== 'update'" class="pb-dh">
              <b class="tw-font-mono">{{ pf.path }}</b>
              <span v-if="pf.op === 'create'" class="pb-ftag pb-ftag-new">{{ t.propose_new_file }}</span>
              <span v-else-if="pf.op === 'rename'" class="pb-ftag pb-ftag-ren">{{ format(t.propose_renamed_from, pf.from!) }}</span>
              <span v-else-if="pf.op === 'delete'" class="pb-ftag pb-ftag-del">{{ t.propose_deleted }}</span>
            </div>
            <div v-if="pf.rows && !pf.rows.some((r) => r.kind === 'a' || r.kind === 'r')" class="pb-note">{{ t.propose_no_change_inside }}</div>
            <div v-else-if="pf.rows" class="pb-diff" data-testid="propose-diff">
              <div v-for="(row, i) in pf.rows" :key="i" :class="'pb-diff-' + row.kind">{{ row.kind === 'nonl' ? t.propose_no_newline : diffPrefix(row) + row.text }}</div>
            </div>
            <div v-else class="pb-note">{{ t.propose_too_many }}</div>
            <PipelineFileNotes :pf="pf" :texts="t" :sentences="adding ? addSentences : triggerSentences"/>
          </template>
          <div v-if="proposal.fork" class="pb-note">{{ format(proposal.fork.exists ? t.propose_fork_from : t.propose_fork_from_new, proposal.fork.repo, `${d.repo}:${proposal.base}`) }}</div>
          <div v-if="proposal.oks" class="pb-note">{{ format(adding ? t.propose_add_oks : proposal.fork ? t.propose_fork_oks : t.propose_oks, proposal.oks) }}</div>
          <div v-if="proposal.error" class="pb-err">{{ proposal.error }}</div>
          <div class="pb-row">
            <span class="tw-flex-1"/>
            <button type="button" class="pb-btn" :disabled="proposal.sending" @click="close">{{ t.cancel }}</button>
            <button type="button" class="pb-btn on" :disabled="proposal.sending || !proposal.mode || (!adding && Boolean(proposal.draftLink))" @click="send">
              <template v-if="proposal.mode === 'save'">{{ proposal.sending ? t.propose_saving : t.propose_save }}</template>
              <template v-else-if="adding">{{ proposal.sending ? t.propose_adding : t.propose_add }}</template>
              <template v-else>{{ proposal.sending ? t.propose_opening : t.propose_open }}</template>
            </button>
          </div>
        </div>
      </div>
    </dialog>
  </div>
</template>
