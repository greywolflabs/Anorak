<script setup lang="ts">
import {computed, ref, type Ref} from 'vue';
import {format, isPipelinePath, type DiffRow} from './PipelineNodeEditor.utils.ts';
import PipelineFileNotes from './PipelineFileNotes.vue';
import type {Proposal} from './pipelineDraft.ts';

// the dialog of a change going live, Promote's and Restore's: each file with its diff and what starts it, who to ask
// when production asks for a review or the person may not promote, and the note for the history
const props = defineProps<{
  state: {proposal: Ref<Proposal | null>; suggested: Ref<string>};
  texts: Record<string, string>;
  heading: string;
  labels: {go: string; going: string; ask: string}; // the button: goes live now, while sending, and asks people who can
}>();
const emit = defineEmits<{send: []; close: []}>();
const t = props.texts;
const {proposal, suggested} = props.state;

const dialog = ref<HTMLDialogElement | null>(null);
defineExpose({open: () => dialog.value!.showModal(), close: () => dialog.value?.close()});

// promoteName is how Promote heads a file: a pipeline by its name, other files by their path
function promoteName(path: string): string {
  return isPipelinePath(path) ? path.split('/').pop()!.replace(/\.ya?ml$/, '') : path;
}
function promoteCount(pf: {changed: string[]}): string {
  const n = Math.max(1, pf.changed?.length ?? 0);
  return n === 1 ? t.promote_change_one : format(t.promote_changes, n);
}
const diffPrefix = (row: DiffRow) => ({c: '  ', a: '+ ', r: '- ', gap: '', nonl: ''})[row.kind];
const sentences: Record<string, string> = {same_branch: t.promote_same_branch, other_branch: t.propose_other_branch, tag: t.propose_tag, newest_tag: t.propose_newest_tag, version: t.propose_version, version_ask: t.propose_version_ask};

const askOpen = ref(false);
const askable = computed(() => proposal.value?.review?.candidates.filter((c) => !proposal.value!.asked.some((a) => a.id === c.id && a.team === c.team)) ?? []);
function clearField(name: string) {
  const p = proposal.value!;
  p.fields = Object.fromEntries(Object.entries(p.fields).filter(([k]) => k !== name));
}
function ask(e: Event) {
  const sel = e.target as HTMLSelectElement;
  const c = askable.value.find((x) => `${x.team ? 't' : 'u'}${x.id}` === sel.value);
  if (c) proposal.value!.asked = [...proposal.value!.asked, c];
  clearField('ask');
  askOpen.value = false;
}
function unask(c: {id: number; team?: boolean}) {
  proposal.value!.asked = proposal.value!.asked.filter((a) => !(a.id === c.id && a.team === c.team));
}
const untilWaiting = computed(() => {
  const names = proposal.value?.asked.map((c) => c.name) ?? [];
  if (names.length === 1) return format(t.review_waiting_one, names[0]);
  if (names.length === 2) return format(t.review_waiting_two, names[0], names[1]);
  if (names.length > 2) return format(t.review_waiting_many, names[0], names.length - 1);
  return t.review_waiting_none;
});
function close() {
  if (proposal.value && !proposal.value.sending) emit('close');
}
</script>

<template>
  <dialog ref="dialog" class="pb-mbox" aria-labelledby="pb-promote-h" @cancel.prevent="close">
    <div v-if="proposal">
      <div id="pb-promote-h" class="pb-mbox-h">{{ heading }}</div>
      <div class="pb-mbox-b">
        <template v-for="pf in proposal.files" :key="pf.path">
          <div class="pb-dh">
            <span><b :class="{'tw-font-mono': !isPipelinePath(pf.path)}">{{ promoteName(pf.path) }}</b> · {{ promoteCount(pf) }}</span>
            <span v-if="pf.op === 'create'" class="pb-ftag pb-ftag-new">{{ t.propose_new_file }}</span>
            <span v-else-if="pf.op === 'rename'" class="pb-ftag pb-ftag-ren">{{ format(t.propose_renamed_from, pf.from!) }}</span>
            <span v-else-if="pf.op === 'delete'" class="pb-ftag pb-ftag-del">{{ t.propose_deleted }}</span>
          </div>
          <div v-if="pf.rows && !pf.rows.some((r) => r.kind === 'a' || r.kind === 'r')" class="pb-note">{{ t.propose_no_change_inside }}</div>
          <div v-else-if="pf.rows" class="pb-diff" data-testid="propose-diff">
            <div v-for="(row, i) in pf.rows" :key="i" :class="'pb-diff-' + row.kind">{{ row.kind === 'nonl' ? t.propose_no_newline : diffPrefix(row) + row.text }}</div>
          </div>
          <div v-else class="pb-note">{{ t.propose_too_many }}</div>
          <PipelineFileNotes :pf="pf" :texts="t" :sentences="sentences"/>
        </template>
        <template v-if="proposal.review">
          <div class="pb-warn">{{ proposal.review.approvals === 0 ? t.promote_ask_only : proposal.review.approvals === 1 ? t.promote_review_one : format(t.promote_review_many, proposal.review.approvals) }}</div>
          <div>
            <div class="pb-lbl">{{ t.promote_ask }}</div>
            <div class="pb-chips tw-flex" data-testid="promote-ask">
              <span v-for="c in proposal.asked" :key="(c.team ? 't' : 'u') + c.id" class="pb-chip">
                <img v-if="c.avatar" :src="c.avatar" class="pb-chip-ava" alt="">{{ c.name }}
                <button type="button" class="pb-x" :aria-label="t.remove" :disabled="proposal.sending" @click="unask(c)">×</button>
              </span>
              <select v-if="askOpen" class="pb-in pb-ask-in" :aria-label="t.promote_ask" @change="ask">
                <option value="" disabled selected>{{ t.promote_ask_add }}</option>
                <option v-for="c in askable" :key="(c.team ? 't' : 'u') + c.id" :value="(c.team ? 't' : 'u') + c.id">{{ c.name }}</option>
              </select>
              <button v-else-if="askable.length" type="button" class="pb-addl" :disabled="proposal.sending" @click="askOpen = true">{{ t.promote_ask_add }}</button>
              <span v-else-if="!proposal.review.candidates.length" class="pb-note">{{ t.promote_ask_none }}</span>
            </div>
            <div v-if="proposal.fields.ask" class="pb-err">{{ proposal.fields.ask }}</div>
          </div>
        </template>
        <div v-if="!proposal.review" class="pb-okb">{{ t.promote_live }}</div>
        <div>
          <label class="pb-lbl" for="pb-promote-note">{{ t.promote_note }}</label>
          <input id="pb-promote-note" v-model="proposal.title" class="pb-in" :placeholder="suggested" :disabled="proposal.sending" @input="clearField('title')">
          <div v-if="proposal.fields.title" class="pb-err">{{ proposal.fields.title }}</div>
        </div>
        <div v-if="proposal.review" class="pb-note">{{ t.promote_until }} <b class="tw-text-text">{{ untilWaiting }}</b> · <span class="pb-lk">{{ t.open_review }}</span> · {{ t.take_back }}</div>
        <div v-if="proposal.oks" class="pb-note">{{ format(t.promote_oks, proposal.oks) }}</div>
        <div v-if="proposal.error" class="pb-err">{{ proposal.error }}</div>
        <div class="pb-row">
          <span class="tw-flex-1"/>
          <button type="button" class="pb-btn" :disabled="proposal.sending" @click="close">{{ t.cancel }}</button>
          <button v-if="proposal.review" type="button" class="pb-btn go" :disabled="proposal.sending || !proposal.asked.length" data-testid="promote-ask-go" @click="emit('send')">{{ proposal.sending ? t.promote_asking : proposal.ask ? labels.ask : t.promote_ask_go }}</button>
          <button v-else type="button" class="pb-btn go" :disabled="proposal.sending" data-testid="promote-go" @click="emit('send')">{{ proposal.sending ? labels.going : labels.go }}</button>
        </div>
      </div>
    </div>
  </dialog>
</template>
