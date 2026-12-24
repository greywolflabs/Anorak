<script setup lang="ts">
import {computed, ref} from 'vue';
import {format} from './PipelineNodeEditor.utils.ts';
import type {EventCondRow, EventSetting, EventSpec, OnEvent, OnOp} from './PipelineOnEvents.vue';

// an event's Only if and Settings for this event: which of its events start the pipeline, and what of the event fills
// the pipeline's settings; below says their usual values are set further down the page
const props = defineProps<{spec: EventSpec; event: OnEvent; settings: EventSetting[]; below: boolean; texts: Record<string, string>; editable: boolean}>();
const emit = defineEmits<{edit: [ops: OnOp[]]}>();
const t = props.texts;

const rows = computed(() => props.event.if_rows ?? []);
const kindOf = (key: string) => props.spec.cond!.find((f) => f.key === key)!.kind;
const opsOf = {text: ['is', 'is_not', 'contains'], list: ['contains'], yesno: ['is'], who: ['can', 'cannot']};
const setRows = (next: EventCondRow[]) => emit('edit', [{op: 'set_if', event: props.event.name, rows: next}]);
const setExpr = (value: string) => emit('edit', [{op: 'set_if', event: props.event.name, rows: [], value}]);
const changeRow = (i: number, change: Partial<EventCondRow>) => setRows(rows.value.map((r, j) => (j === i ? {...r, ...change} : r)));
const newRow = (key: string): EventCondRow => {
  const kind = kindOf(key);
  return {field: key, op: opsOf[kind][0], value: {text: '', list: '', yesno: 'true', who: 'write'}[kind]};
};
function changeField(i: number, key: string) {
  const row = newRow(key);
  const old = rows.value[i];
  if (['text', 'list'].includes(kindOf(key)) && ['text', 'list'].includes(kindOf(old.field))) row.value = old.value; // the text typed stays
  setRows(rows.value.map((r, j) => (j === i ? row : r)));
}

// a setting's value is its usual one, one of the event's fields, a fixed one or an expression; picked holds the last two
// until there is something to save
const picked = ref<Record<string, 'fixed' | 'own'>>({});
const valueOf = (name: string) => props.event.settings?.find((s) => s.name === name)?.value ?? '';
const fieldOf = (value: string) => {
  const expr = /^\$\{\{\s*(.*?)\s*\}\}$/.exec(value)?.[1];
  return props.spec.from?.find((f) => f.expr === expr);
};
function modeOf(name: string) {
  const value = valueOf(name);
  if (picked.value[name]) return picked.value[name];
  if (!value) return '';
  return fieldOf(value)?.expr ?? (value.includes('${{') ? 'own' : 'fixed');
}
const list = computed<EventSetting[]>(() => {
  const gone = (props.event.settings ?? []).filter((s) => !props.settings.some((d) => d.name === s.name));
  return [...props.settings, ...gone.map((s) => ({name: s.name, type: 'string', value: ''}))];
});
const typedValue = (name: string) => {
  const value = valueOf(name);
  return picked.value[name] === 'fixed' && value.includes('${{') ? '' : value;
};
function save(name: string, value: string) {
  delete picked.value[name];
  emit('edit', [{op: 'set_setting', event: props.event.name, name, value}]);
}
function pick(name: string, mode: string) {
  if (mode === 'fixed' || mode === 'own') picked.value[name] = mode;
  else save(name, mode && `\${{ ${mode} }}`);
}

// only the commenter's own comment is sure to be written by whoever a can row lets through
const vouched = computed(() => props.event.name === 'issue_comment' && props.event.fields?.types?.join() === 'created' && rows.value.some((r) => r.op === 'can'));
const warnings = computed(() => {
  const from = (props.event.settings ?? []).flatMap((s) => props.spec.from!.filter((f) => f.warn && s.value.includes(f.expr)).map((f) => f.warn!));
  return [...new Set(from)].filter((w) => !(w === 'comment' && vouched.value));
});
</script>

<template>
  <div class="pb-ev" data-testid="event-if">
    <div class="pb-lbl">{{ t.cond }}</div>
    <div v-if="event.if_raw" class="pb-row">
      <input class="pb-in tw-font-mono" :value="event.if" :disabled="!editable" :aria-label="`${spec.label} ${t.cond}`" @change="setExpr(($event.target as HTMLInputElement).value.trim())">
      <button v-if="editable" type="button" class="pb-x" :aria-label="t.cond_remove" @click="setRows([])">×</button>
    </div>
    <template v-else>
      <div v-for="(r, i) in rows" :key="i" class="pb-cond">
        <select class="pb-in" :disabled="!editable" :value="r.field" :aria-label="`${spec.label} ${t.cond} ${i + 1}`" @change="changeField(i, ($event.target as HTMLSelectElement).value)">
          <option v-for="f in spec.cond" :key="f.key" :value="f.key">{{ f.label }}</option>
        </select>
        <select class="pb-in" :disabled="!editable" :value="r.op" :aria-label="`${spec.label} ${t.cond} ${i + 1}: ${t[`cond_${r.op}`]}`" @change="changeRow(i, {op: ($event.target as HTMLSelectElement).value})">
          <option v-for="op in opsOf[kindOf(r.field)]" :key="op" :value="op">{{ t[`cond_${op}`] }}</option>
        </select>
        <select v-if="kindOf(r.field) === 'who'" class="pb-in" :disabled="!editable" :value="r.value" :aria-label="t[`cond_${r.op}`]" @change="changeRow(i, {value: ($event.target as HTMLSelectElement).value})">
          <option value="write">{{ t.cond_write }}</option>
          <option value="admin">{{ t.cond_admin }}</option>
        </select>
        <select v-else-if="kindOf(r.field) === 'yesno'" class="pb-in" :disabled="!editable" :value="r.value" :aria-label="t[`cond_${r.op}`]" @change="changeRow(i, {value: ($event.target as HTMLSelectElement).value})">
          <option value="true">{{ t.cond_yes }}</option>
          <option value="false">{{ t.cond_no }}</option>
        </select>
        <input v-else class="pb-in" :disabled="!editable" :value="r.value" :aria-label="t[`cond_${r.op}`]" @change="changeRow(i, {value: ($event.target as HTMLInputElement).value})">
        <button v-if="editable" type="button" class="pb-x" :aria-label="t.cond_remove" @click="setRows(rows.filter((_, j) => j !== i))">×</button>
      </div>
      <span v-if="!rows.length" class="pb-faint">{{ t.cond_always }}</span>
      <button v-if="editable" type="button" class="pb-addl tw-self-start" @click="setRows([...rows, newRow(spec.cond![0].key)])">{{ t.cond_add }}</button>
    </template>
    <div v-if="event.if" class="pb-note">{{ t.cond_note }}</div>
  </div>
  <div v-if="list.length" class="pb-ev" data-testid="event-settings">
    <div class="pb-lbl">{{ t.set }}</div>
    <div v-for="s in list" :key="s.name" class="pb-ev-set">
      <label class="pb-lbl tw-font-mono gt-ellipsis" :for="`pb-ev-${event.name}-${s.name}`" :title="s.name">{{ s.name }}</label>
      <div class="pb-ev-val">
        <select :id="`pb-ev-${event.name}-${s.name}`" class="pb-in" :disabled="!editable" :value="modeOf(s.name)" @change="pick(s.name, ($event.target as HTMLSelectElement).value)">
          <option value="">{{ format(below ? t.set_below : t.set_default, s.value || t.set_empty) }}</option>
          <option v-for="f in spec.from" :key="f.expr" :value="f.expr">{{ f.label }}</option>
          <option value="fixed">{{ t.set_fixed }}</option>
          <option value="own">{{ t.set_own }}</option>
        </select>
        <select
          v-if="modeOf(s.name) === 'fixed' && (s.type === 'choice' || s.type === 'boolean')" class="pb-in tw-font-mono" :disabled="!editable" :value="typedValue(s.name)"
          :aria-label="`${s.name}: ${t.set_fixed}`" @change="save(s.name, ($event.target as HTMLSelectElement).value)"
        >
          <option value=""/>
          <option v-for="c in s.type === 'boolean' ? ['true', 'false'] : s.choices ?? []" :key="c" :value="c">{{ c }}</option>
        </select>
        <input
          v-else-if="modeOf(s.name) === 'fixed' || modeOf(s.name) === 'own'" class="pb-in tw-font-mono" :disabled="!editable" :value="typedValue(s.name)"
          :type="modeOf(s.name) === 'fixed' && s.type === 'number' ? 'number' : 'text'" :placeholder="modeOf(s.name) === 'own' ? '${{ github.event… }}' : ''"
          :aria-label="`${s.name}: ${modeOf(s.name) === 'own' ? t.set_own : t.set_fixed}`" @change="save(s.name, ($event.target as HTMLInputElement).value.trim())"
        >
      </div>
    </div>
    <div v-for="w in warnings" :key="w" class="pb-note">{{ t[`set_warn_${w}`] }}</div>
  </div>
</template>
