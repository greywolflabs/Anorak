<script setup lang="ts">
import {computed, nextTick, ref, watch} from 'vue';
import {lineDiff, type DiffRow} from './PipelineNodeEditor.utils.ts';
import {capitalize, promoteBoxes, promoteLabel, promoteReady, type FleetCheck} from './FleetEditor.utils.ts';

// the Promote dialog: what changes, what applying it here needs confirmed, and the version it becomes
const props = defineProps<{check: FleetCheck | null; texts: Record<string, string>; sending: boolean; error: string; title?: string}>();
const emit = defineEmits<{send: [{note: string; confirm: string[]; reviewers: number[]; teams: number[]}]; close: []}>();
const t = props.texts;

const dialog = ref<HTMLDialogElement | null>(null);
const note = ref('');
const ticked = ref<Record<string, boolean>>({});
const asked = ref<Record<string, boolean>>({});
watch(() => props.check, async (c, was) => {
  if (!c) {
    dialog.value?.close();
    return;
  }
  if (!was) { // a new dialog asks again; a refreshed check keeps only what it still shows
    note.value = '';
    ticked.value = {};
    asked.value = {};
  }
  ticked.value = Object.fromEntries(promoteBoxes(c).map((b) => [b, ticked.value[b] ?? false]));
  const shown = new Set((c.review?.candidates ?? []).map(key));
  asked.value = Object.fromEntries(Object.entries(asked.value).filter(([k]) => shown.has(k)));
  await nextTick();
  if (dialog.value && !dialog.value.open) dialog.value.showModal(); // gone when the page left meanwhile
});

const fmt = (s: string, ...args: (string | number)[]) => args.reduce<string>((r, a) => r.replace(/%[sd]/, () => String(a)), s);
const diffPrefix = (row: DiffRow) => ({c: '  ', a: '+ ', r: '- ', gap: '', nonl: ''})[row.kind];
const files = computed(() => (props.check?.files ?? []).map((f) => ({...f, rows: f.binary ? null : lineDiff(f.old, f.op === 'delete' ? '' : f.new)})));
const askedKeys = computed(() => Object.keys(asked.value).filter((k) => asked.value[k]));
const ready = computed(() => props.check !== null && promoteReady(props.check, ticked.value, askedKeys.value.length));
const label = computed(() => props.check ? t[promoteLabel(props.check)] : '');
const key = (c: {id: number; team?: boolean}) => `${c.team ? 't' : 'u'}${c.id}`;

function send() {
  if (!ready.value || props.sending) return;
  const ids = (prefix: string) => askedKeys.value.filter((k) => k.startsWith(prefix)).map((k) => Number(k.slice(1)));
  emit('send', {note: note.value, confirm: props.check!.confirms.map((c) => c.need), reviewers: ids('u'), teams: ids('t')});
}
function close() {
  if (!props.sending) emit('close');
}
</script>

<template>
  <dialog ref="dialog" class="fl-mbox fl-promote" aria-labelledby="fl-promote-h" data-testid="fleet-promote" @cancel.prevent="close">
    <template v-if="check">
      <div id="fl-promote-h" class="fl-mh">{{ title || t.promote_title }}</div>
      <div class="fl-mb">
        <div>
          <label class="fl-lbl" for="fl-promote-note">{{ t.promote_note }}</label>
          <input id="fl-promote-note" v-model="note" class="fl-in" :placeholder="check.note" :disabled="sending">
        </div>
        <div class="fl-diff" data-testid="fleet-diff">
          <template v-for="f in files" :key="f.path">
            <div class="fl-dh">
              {{ f.path }}
              <span v-if="f.op === 'create'" class="fl-tag fl-tag-new">{{ t.new_tag }}</span>
              <span v-else-if="f.op === 'delete'" class="fl-faint">{{ t.deleted_file }}</span>
            </div>
            <div v-if="f.binary" class="fl-dc">{{ t.binary }}</div>
            <template v-else-if="f.rows">
              <div v-for="(row, i) in f.rows" :key="i" :class="`fl-d${row.kind}`">{{ row.kind === 'nonl' ? '' : diffPrefix(row) + row.text }}</div>
            </template>
            <div v-else class="fl-dc">{{ t.too_many }}</div>
          </template>
        </div>
        <div v-if="!check.runs_here" class="fl-warnbox" data-testid="fleet-not-here">{{ capitalize(check.not_here ?? '') }}</div>
        <template v-for="c in check.confirms" :key="c.need">
          <div class="fl-warnbox">{{ capitalize(c.text) }}.</div>
          <label class="fl-cb">
            <input v-model="ticked[`need:${c.need}`]" type="checkbox" :disabled="sending">
            <span>{{ c.need === 'capacity' ? t.capacity_ok : t.limits_ok }}</span>
          </label>
        </template>
        <label v-for="(n, i) in check.notes ?? []" :key="n" class="fl-cb">
          <input v-model="ticked[`note:${i}`]" type="checkbox" :disabled="sending">
          <span>{{ n }}</span>
        </label>
        <template v-if="check.review">
          <div class="fl-warnbox">{{ check.review.approvals === 1 ? t.review_one : fmt(t.review_many, check.review.approvals) }}</div>
          <div v-if="check.review.candidates.length" class="fl-evs" data-testid="fleet-promote-ask">
            <label v-for="c in check.review.candidates" :key="key(c)" class="fl-cb">
              <input v-model="asked[key(c)]" type="checkbox" :disabled="sending">
              <span>{{ c.name }}</span>
            </label>
          </div>
          <div v-else class="fl-pnote">{{ t.review_none }}</div>
        </template>
        <div class="fl-faint">{{ check.version > 1 ? `${fmt(t.becomes, check.version)} ${fmt(t.restore_hint, check.version - 1)}` : fmt(t.becomes, check.version) }}</div>
        <div v-if="error" class="fl-err">{{ error }}</div>
      </div>
      <div class="fl-mf">
        <button type="button" class="fl-btn" :disabled="sending" @click="close">{{ t.cancel }}</button>
        <button type="button" class="fl-btn fl-bg" :disabled="!ready || sending" data-testid="fleet-promote-go" @click="send">{{ sending ? t.promoting : label }}</button>
      </div>
    </template>
  </dialog>
</template>
