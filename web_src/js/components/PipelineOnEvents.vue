<script setup lang="ts">
import {computed, ref} from 'vue';
import PipelineEventValues from './PipelineEventValues.vue';
import {format} from './PipelineNodeEditor.utils.ts';

export type OnInput = {name: string; type?: string; description?: string; required?: boolean; default?: string; options?: string[]; locked?: boolean};
export type OnEvent = {name: string; fields?: Record<string, string[]>; locked?: string[]; inputs?: OnInput[]; if?: string; if_rows?: EventCondRow[]; if_raw?: boolean; settings?: {name: string; value: string}[]};
export type EventCondRow = {field: string; op: string; value: string};
// a pipeline's setting that an event may fill, with the value it has when none does
export type EventSetting = {name: string; type: string; choices?: string[] | null; value: string};
export type OnView = {events: OnEvent[]; by_hand?: boolean; kept?: string[]; locked?: string; text: string; params?: {name: string; type: string; choices: string[] | null; default: string}[]};
export type EventSpec = {name: string; label: string; fields: {key: string; label: string; empty: string; options?: string[]}[] | null; activities?: string[]; cond?: {key: string; label: string; kind: 'text' | 'yesno' | 'list' | 'who'}[]; from?: {expr: string; label: string; warn?: string}[]};
export type OnOp = {op: string; event?: string; field?: string; values?: string[]; input?: OnInput; name?: string; status?: string; cancel_older?: boolean; runs_here?: boolean; rows?: EventCondRow[]; value?: string};

// the event cards of a Starts on form: a pipeline's start rule, a workflow's on: or a shared pipeline's events here;
// grid lays them out two by two with + Add an event under them, as a pipeline's page does; only shows one card alone;
// settings are a shared pipeline's, with the values set below, else the file's own
const props = defineProps<{view: OnView; events: EventSpec[]; texts: Record<string, string>; editable: boolean; grid: boolean; keepOne: boolean; only?: string; settings?: EventSetting[]}>();
const emit = defineEmits<{edit: [ops: OnOp[]]}>();
const t = props.texts;
const adding = ref(false);

const shown = computed(() => props.events.filter((e) => (!props.only || e.name === props.only) && props.view.events.some((v) => v.name === e.name)));
const absent = computed(() => props.events.filter((e) => !props.view.events.some((v) => v.name === e.name)));
const eventOf = (name: string) => props.view.events.find((e) => e.name === name)!;
const values = (ev: string, field: string) => eventOf(ev).fields?.[field] ?? [];
const isLocked = (ev: string, field: string) => eventOf(ev).locked?.includes(field) ?? false;
const setField = (ev: string, field: string, next: string[]) => emit('edit', [{op: 'set_field', event: ev, field, values: next}]);
function addValue(ev: string, field: string, e: Event) {
  const input = e.target as HTMLInputElement;
  const v = input.value.trim();
  input.value = '';
  if (v && !values(ev, field).includes(v)) setField(ev, field, [...values(ev, field), v]);
}
const removeValue = (ev: string, field: string, v: string) => setField(ev, field, values(ev, field).filter((x) => x !== v));
const settings = computed<EventSetting[]>(() => props.settings ?? (props.view.params ?? []).map((p) => ({name: p.name, type: p.type, choices: p.choices, value: p.default})));
const pickList = (spec: EventSpec, key: string) => (key === 'types' ? spec.activities : spec.fields?.find((x) => x.key === key)?.options);
</script>

<template>
  <div :class="grid ? 'pb-cmp pb-on-cards' : 'tw-contents'">
    <div v-for="spec in shown" :key="spec.name" class="pb-card" :data-event="spec.name">
      <div class="pb-card-h pb-row">
        {{ spec.label }}
        <span v-if="spec.name === 'workflow_dispatch'" class="pb-card-hint">· {{ t.manual_hint }}</span>
        <span class="tw-flex-1"/>
        <button v-if="editable && (!keepOne || view.events.length > 1)" type="button" class="pb-x" :aria-label="format(t.remove_x, spec.label)" @click="emit('edit', [{op: 'remove_event', event: spec.name}])">×</button>
      </div>
      <div class="pb-card-b">
        <div v-for="fld in spec.fields ?? []" :key="fld.key">
          <div class="pb-lbl">{{ fld.label }}</div>
          <div class="pb-chips">
            <span v-for="v in values(spec.name, fld.key)" :key="v" class="pb-chip tw-font-mono">{{ v }}<button v-if="editable && !isLocked(spec.name, fld.key)" type="button" class="pb-x" :aria-label="format(t.remove_x, v)" @click="removeValue(spec.name, fld.key, v)">×</button></span>
            <span v-if="!values(spec.name, fld.key).length" class="pb-faint">{{ isLocked(spec.name, fld.key) ? t.locked_field : fld.empty }}</span>
            <input
              v-if="editable && !isLocked(spec.name, fld.key)" class="pb-in pb-chip-in tw-font-mono" :placeholder="t.add" :aria-label="`${spec.label} ${fld.label}`"
              :list="pickList(spec, fld.key) ? `pb-acts-${spec.name}-${fld.key}` : undefined" @keydown.enter.prevent="addValue(spec.name, fld.key, $event)" @change="addValue(spec.name, fld.key, $event)"
            >
          </div>
          <div v-if="isLocked(spec.name, fld.key) && values(spec.name, fld.key).length" class="pb-note">{{ t.locked_field }}</div>
          <datalist v-if="pickList(spec, fld.key)" :id="`pb-acts-${spec.name}-${fld.key}`"><option v-for="a in pickList(spec, fld.key)" :key="a" :value="a"/></datalist>
        </div>
        <PipelineEventValues v-if="spec.cond" :spec="spec" :event="eventOf(spec.name)" :settings="settings" :below="Boolean(props.settings)" :texts="t" :editable="editable" @edit="(ops: OnOp[]) => emit('edit', ops)"/>
        <slot v-if="spec.name === 'workflow_dispatch'" name="dispatch"/>
      </div>
    </div>
  </div>
  <template v-if="only"/>
  <template v-else-if="grid">
    <div v-if="editable && absent.length" class="pb-row">
      <button type="button" class="pb-btn" :aria-expanded="adding" @click="adding = !adding">{{ t.add_an_event }}</button>
      <span class="pb-note">{{ absent.slice(0, 6).map((a) => a.label).join(', ') }}{{ absent.length > 6 ? `, ${t.add_note}` : '' }}</span>
    </div>
    <div v-if="adding && editable && absent.length" class="pb-row tw-flex-wrap">
      <button v-for="spec in absent" :key="spec.name" type="button" class="pb-chip tw-whitespace-nowrap" @click="adding = false; emit('edit', [{op: 'add_event', event: spec.name}])">{{ spec.label }}</button>
    </div>
  </template>
  <div v-else-if="editable && absent.length" class="pb-row tw-flex-wrap">
    <span class="pb-faint tw-whitespace-nowrap">{{ t.add_event }}</span>
    <button v-for="spec in absent" :key="spec.name" type="button" class="pb-chip tw-whitespace-nowrap" @click="emit('edit', [{op: 'add_event', event: spec.name}])">{{ spec.label }}</button>
  </div>
</template>
