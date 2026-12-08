<script setup lang="ts">
import {nextTick, onBeforeUnmount, onMounted, ref} from 'vue';
import {POST} from '../modules/fetch.ts';
import {format, withEntries, type FileEntry} from './PipelineNodeEditor.utils.ts';
import {focusFirstItem, joinNames, menuKeydown} from './PipelineGraph.utils.ts';
import type {PipelineDraft} from './pipelineDraft.ts';
import {readyFor} from './pipelineNodeFile.ts';

const props = defineProps<{
  d: PipelineDraft; file: string; branch?: string; filesPost: string; texts: Record<string, string>;
  callers: string[]; // the files whose nodes call or use this one, which a rename rewrites
  triggers?: string[]; // the triggers running it by its name, which a rename or delete leaves behind
  copy?: boolean; // offers Make a copy…
  nothing?: string; // what the delete dialog says when nothing refuses it
  blocked?: () => string; // why the page's own edits keep it from renaming or deleting now, read once they're applied
}>();
const emit = defineEmits<{renamed: [to: string]; deleted: [created: boolean]; copy: []}>();
const t = props.texts;
const {draft, frozen, locked} = props.d;

const open = ref(false);
const menuEl = ref<HTMLElement | null>(null);
const more = ref<HTMLButtonElement | null>(null);
async function toggle() {
  open.value = !open.value;
  if (!open.value) return;
  await nextTick();
  focusFirstItem(menuEl.value);
}
function leave(refocus: boolean) {
  open.value = false;
  if (refocus) more.value?.focus();
}
function makeCopy() {
  open.value = false;
  emit('copy');
}

// Rename and Delete answer the changes to the changeset, in the page's queue; delete's answer is asked for when its
// dialog opens, so the dialog can say which nodes refuse it
type FileOpAnswer = {entries: Record<string, FileEntry | null>; callers: {file: string; node: string}[]};
type Ask = {kind: 'rename' | 'delete'; to: string; answer: FileOpAnswer | null; error: string; sending: boolean; blocked: boolean};
const ask = ref<Ask | null>(null);
const dialog = ref<HTMLDialogElement | null>(null);
const triggerNames = joinNames(props.triggers ?? [], t.and);
function fileOp(op: 'rename' | 'delete', to: string): Promise<FileOpAnswer | string> {
  return new Promise((resolve) => {
    props.d.queue(async (live) => {
      try {
        const drafts = Object.fromEntries(Object.entries(props.d.cs.files.value).map(([p, f]) => [p, {op: f.op, from: f.from, content: f.content, original: f.original, blob: f.blob}]));
        const resp = await POST(props.filesPost, {data: {branch: props.branch, op, path: props.file, to, drafts}});
        const json = await resp.json();
        resolve(!live() ? '' : resp.ok ? json as FileOpAnswer : json.errorMessage ?? resp.statusText);
      } catch (err) {
        resolve(String(err));
      }
    });
  });
}
async function openAsk(kind: Ask['kind']) {
  open.value = false;
  if (frozen.value) return; // its request queues behind the page's edits
  ask.value = {kind, to: props.file, answer: null, error: '', sending: true, blocked: false};
  await nextTick();
  dialog.value!.showModal();
  const a = ask.value;
  if (await refused(a)) return;
  if (kind !== 'delete') {
    a.sending = false;
    return;
  }
  const answer = await fileOp('delete', '');
  a.sending = false;
  if (typeof answer === 'string') a.error = answer;
  else a.answer = answer;
}
function closeAsk() {
  if (ask.value?.kind === 'rename' && ask.value.sending) return;
  dialog.value?.close();
  ask.value = null;
}
// refused says the dialog's action can't go, and why, until the page's own edits apply
async function refused(a: Ask): Promise<boolean> {
  const why = await readyFor(props.d.drain, props.blocked);
  a.blocked = why !== '';
  if (a.blocked) {
    a.error = why;
    a.sending = false;
  }
  return a.blocked;
}
async function confirmAsk() {
  const a = ask.value!;
  let answer = a.answer;
  if (a.kind === 'rename') {
    a.sending = true;
    a.error = '';
    if (await refused(a)) return;
    const got = await fileOp('rename', a.to.trim());
    a.sending = false;
    if (typeof got === 'string') {
      a.error = got;
      return;
    }
    answer = got;
  }
  if (!answer || await refused(a)) return;
  const created = draft.value.op === 'create';
  props.d.cs.set(withEntries(props.d.cs.files.value, answer.entries));
  closeAsk();
  if (a.kind === 'rename') emit('renamed', a.to.trim());
  else emit('deleted', created);
}

const close = () => open.value = false;
onMounted(() => document.addEventListener('click', close));
onBeforeUnmount(() => document.removeEventListener('click', close));
</script>

<template>
  <button ref="more" type="button" class="pb-btn" :aria-label="t.file_menu" :title="t.file_menu" aria-haspopup="menu" :aria-expanded="open" :disabled="frozen" @click.stop="toggle">⋯</button>
  <div v-if="open" ref="menuEl" class="pb-dd pb-file-dd" role="menu" @click.stop @keydown="menuKeydown($event, leave)">
    <button type="button" role="menuitem" :disabled="locked" @click="openAsk('rename')">{{ t.rename_file }}</button>
    <button v-if="copy" type="button" role="menuitem" :disabled="locked" @click="makeCopy">{{ t.make_copy }}</button>
    <button type="button" role="menuitem" class="pb-del" :disabled="locked" @click="openAsk('delete')">{{ t.delete_file }}</button>
  </div>
  <dialog v-if="ask" ref="dialog" class="pb-mbox" aria-labelledby="pb-file-ask-h" @cancel.prevent="closeAsk">
    <form @submit.prevent="confirmAsk">
      <div id="pb-file-ask-h" class="pb-mbox-h">{{ format(ask.kind === 'delete' ? t.delete_file_title : t.rename_file_title, file.split('/').pop()!) }}</div>
      <div class="pb-mbox-b">
        <template v-if="ask.kind === 'rename'">
          <div>
            <label class="pb-lbl" for="pb-file-to">{{ t.rename_file_label }}</label>
            <input id="pb-file-to" v-model="ask.to" class="pb-in tw-font-mono" :disabled="ask.sending" required>
          </div>
          <div v-if="callers.length" class="pb-note">{{ format(t.rename_callers, joinNames(callers, t.and)) }}</div>
          <div v-if="triggerNames" class="pb-warn">{{ format(t.file_triggers_rename, triggerNames) }}</div>
        </template>
        <template v-else>
          <div v-if="ask.sending">{{ t.checking }}</div>
          <div v-else-if="ask.answer && draft.op === 'create'">{{ t.delete_file_new }}</div>
          <template v-else-if="ask.answer">
            <div>{{ nothing ?? t.delete_file_nothing }}</div>
            <div v-if="triggerNames" class="pb-warn">{{ format(t.file_triggers_delete, triggerNames) }}</div>
          </template>
        </template>
        <div v-if="ask.error" :class="ask.kind === 'delete' ? 'pb-warn' : 'pb-err'">{{ ask.error }}</div>
        <div class="pb-row">
          <span class="tw-flex-1"/>
          <button type="button" class="pb-btn" :disabled="ask.kind === 'rename' && ask.sending" @click="closeAsk">{{ t.cancel }}</button>
          <button
            type="submit" :class="['pb-btn', ask.kind === 'delete' ? 'pb-btn-danger' : 'on']"
            :disabled="ask.sending || ask.blocked || ask.kind === 'delete' && !ask.answer"
          >
            {{ ask.kind === 'delete' ? t.delete_file : t.rename }}
          </button>
        </div>
      </div>
    </form>
  </dialog>
</template>
