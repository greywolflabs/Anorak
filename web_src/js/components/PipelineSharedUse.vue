<script setup lang="ts">
import {computed, reactive, ref} from 'vue';
import {POST} from '../modules/fetch.ts';
import {format} from './PipelineNodeEditor.utils.ts';
import PipelineOnEvents, {type EventSpec, type OnOp, type OnView} from './PipelineOnEvents.vue';

type Param = {name: string; type: string; description?: string; required?: boolean; choices?: string[]; value: string};
type Card = {
  version: number; on_link: string; save_link: string; can_edit: boolean; events_editable: boolean; view: OnView; events: EventSpec[];
  name: string; cancel_older: boolean; ref_type: string; ref: string; ref_types: {value: string; label: string}[]; default_branch: string;
  branches: string[]; tags: string[]; params: Param[]; params_known: boolean; params_hidden: boolean; on: boolean; switch_link: string; texts: Record<string, string>;
};

// the card In this repo it starts on of a shared pipeline's page: its events save as each changes, its version,
// settings and name with Save; they belong to this repo, so no draft or promote
const props = defineProps<{data: Card; title: string}>();
const t = props.data.texts;
const editable = props.data.can_edit;
const version = ref(props.data.version);
const view = ref<OnView>(props.data.view);
const error = ref('');
const busy = ref(false);
const open = ref('');
const adding = ref(false);
const saved = reactive({name: props.data.name, cancel_older: props.data.cancel_older, ref_type: props.data.ref_type, ref: props.data.ref, params: props.data.params.map((p) => ({...p}))});
const form = reactive({name: saved.name, cancel_older: saved.cancel_older, ref_type: saved.ref_type, ref: saved.ref, params: saved.params.map((p) => ({...p}))});
const paramsKnown = ref(props.data.params_known);
const fieldErrors = ref<Record<string, string>>({});
const justSaved = ref(false);
const on = ref(props.data.on);

const labelOf = (name: string) => props.data.events.find((e) => e.name === name)?.label ?? name;
const absent = computed(() => props.data.events.filter((e) => !view.value.events.some((v) => v.name === e.name)));
function summary(name: string) {
  const ev = view.value.events.find((e) => e.name === name)!;
  const f = ev.fields ?? {};
  const detail = [...(f.types ?? []), ...(f.branches ?? []), ...(f.cron ?? [])];
  return detail.length ? `${labelOf(name)}: ${detail.join(', ')}` : labelOf(name);
}

async function post(link: string, body: Record<string, unknown>) {
  const resp = await POST(link, {data: body});
  const json = await resp.json();
  if (resp.status === 409) { // someone changed it meanwhile: show theirs
    version.value = json.version;
    view.value = json.on;
    const values: Record<string, string> = Object.fromEntries(Object.entries(json.params ?? {}).map(([k, v]) => [k, String(v)]));
    const params = form.params.map((p) => ({...p, value: values[p.name] ?? ''}));
    Object.assign(saved, {name: json.name, cancel_older: json.cancel_older, ref_type: json.ref_type, ref: json.ref, params: params.map((p) => ({...p}))});
    Object.assign(form, {name: json.name, cancel_older: json.cancel_older, ref_type: json.ref_type, ref: json.ref, params});
    checkVersion(values, true); // their version may take other settings
  }
  return {ok: resp.ok, json};
}

// a version change asks the server which settings it takes; only the newest answer counts, and Save waits for it
let checkSeq = 0;
const checking = ref(false);
async function checkVersion(values: Record<string, string>, baseline: boolean) {
  const seq = ++checkSeq;
  checking.value = true;
  try {
    const {ok, json} = await post(props.data.save_link, {version: version.value, ref_type: form.ref_type, ref: form.ref, params: values, check: true});
    if (seq !== checkSeq || !ok) return;
    fieldErrors.value = json.errors ?? {};
    paramsKnown.value = json.params_known;
    if (json.params_known) {
      const typed = paramValues(); // what was typed while the check ran stays
      form.params = json.params.map((p: Param) => ({...p, value: typed[p.name] ?? p.value}));
      if (baseline) saved.params = json.params.map((p: Param) => ({...p}));
    }
  } catch (err) {
    error.value = String(err);
  } finally {
    if (seq === checkSeq) checking.value = false;
  }
}

async function edit(ops: OnOp[]) {
  if (!editable || busy.value) return;
  busy.value = true;
  try {
    const {ok, json} = await post(props.data.on_link, {version: version.value, on_ops: ops});
    if (!ok) {
      error.value = json.errorMessage ?? '';
      return;
    }
    error.value = '';
    version.value = json.version;
    view.value = json.on;
    if (open.value && !view.value.events.some((e) => e.name === open.value)) open.value = '';
  } catch (err) {
    error.value = String(err);
  } finally {
    busy.value = false;
  }
}
function addEvent(name: string) {
  adding.value = false;
  open.value = name;
  edit([{op: 'add_event', event: name}]);
}

const dirty = computed(() => form.name !== saved.name || form.cancel_older !== saved.cancel_older || form.ref_type !== saved.ref_type || form.ref !== saved.ref ||
  form.params.some((p, i) => p.value !== saved.params[i]?.value) || form.params.length !== saved.params.length);
const refs = computed(() => (form.ref_type === 'branch' ? props.data.branches : props.data.tags));
const versionText = computed(() => {
  if (saved.ref_type === 'newest_tag') return format(t.ref_pattern, saved.ref);
  if (saved.ref_type === 'branch' && !saved.ref) return format(t.ref_default, props.data.default_branch);
  return saved.ref;
});

function versionChanged() {
  if (form.ref_type === 'branch' && form.ref === props.data.default_branch) form.ref = '';
  return checkVersion(paramValues(), false);
}
function setRefType(e: Event) {
  form.ref_type = (e.target as HTMLSelectElement).value;
  form.ref = '';
  if (form.ref_type !== 'newest_tag') versionChanged();
}
const paramValues = () => Object.fromEntries(form.params.map((p) => [p.name, p.value]));

async function save() {
  if (!editable || busy.value || checking.value) return;
  busy.value = true;
  try {
    const {ok, json} = await post(props.data.save_link, {
      version: version.value, name: form.name.trim().replace(/^anorak\//, ''), cancel_older: form.cancel_older, ref_type: form.ref_type, ref: form.ref, params: paramValues(),
    });
    if (!ok) {
      fieldErrors.value = json.errors ?? {};
      error.value = json.errors ? (json.errors[''] ?? '') : (json.errorMessage ?? '');
      return;
    }
    error.value = '';
    fieldErrors.value = {};
    version.value = json.version;
    form.name = json.name;
    Object.assign(saved, {name: form.name, cancel_older: form.cancel_older, ref_type: form.ref_type, ref: form.ref, params: form.params.map((p) => ({...p}))});
    justSaved.value = true;
    setTimeout(() => (justSaved.value = false), 2000);
  } catch (err) {
    error.value = String(err);
  } finally {
    busy.value = false;
  }
}

// the On switch works at once, outside the card's Save, as a pipeline's does
const switching = ref(false);
async function flip() {
  if (!editable || switching.value) return;
  switching.value = true;
  try {
    const resp = await POST(`${props.data.switch_link}${on.value ? 'disable' : 'enable'}`);
    if (resp.ok) on.value = !on.value;
    else error.value = resp.statusText;
  } catch (err) {
    error.value = String(err);
  } finally {
    switching.value = false;
  }
}
</script>

<template>
  <div class="pb-card pb-shared-card" data-testid="shared-card">
    <div class="pb-card-h">{{ title }}</div>
    <div class="pb-card-b">
      <div v-if="error" class="pb-warn" role="alert">{{ error }}</div>
      <div v-if="!data.events_editable" class="pb-note">{{ t.events_locked }}</div>
      <div class="pb-chips" :inert="busy || undefined">
        <span v-for="ev in view.events" :key="ev.name" :class="['pb-chip', {on: open === ev.name}]" :data-event-chip="ev.name">
          <button type="button" class="pb-chip-open" :aria-expanded="open === ev.name" @click="open = open === ev.name ? '' : ev.name">{{ summary(ev.name) }}</button>
          <button v-if="editable && data.events_editable && view.events.length > 1" type="button" class="pb-x" :aria-label="format(t.remove_x, labelOf(ev.name))" @click="edit([{op: 'remove_event', event: ev.name}])">×</button>
        </span>
        <button v-if="editable && data.events_editable && absent.length" type="button" class="pb-addl" :aria-expanded="adding" @click="adding = !adding">{{ t.add_an_event }}</button>
      </div>
      <div v-if="adding" class="pb-row">
        <button v-for="spec in absent" :key="spec.name" type="button" class="pb-chip" @click="addEvent(spec.name)">{{ spec.label }}</button>
      </div>
      <PipelineOnEvents v-if="open" :view="view" :events="data.events" :texts="t" :editable="editable && data.events_editable" :grid="false" :keep-one="true" :only="open" @edit="edit"/>
      <div class="pb-cmp">
        <div>
          <label class="pb-lbl" for="pb-shared-ref-type">{{ t.version }}</label>
          <template v-if="editable">
            <div class="pb-row pb-shared-version">
              <select id="pb-shared-ref-type" class="pb-in" :value="form.ref_type" @change="setRefType">
                <option v-for="rt in data.ref_types" :key="rt.value" :value="rt.value">{{ rt.label }}</option>
              </select>
              <select v-if="form.ref_type === 'branch'" v-model="form.ref" class="pb-in tw-font-mono" :aria-label="t.version" @change="versionChanged">
                <option value="">{{ format(t.ref_default, data.default_branch) }}</option>
                <option v-for="b in refs.filter((r) => r !== data.default_branch)" :key="b" :value="b">{{ b }}</option>
              </select>
              <select v-else-if="form.ref_type === 'tag'" v-model="form.ref" class="pb-in tw-font-mono" :aria-label="t.version" @change="versionChanged">
                <option value="" disabled>{{ t.ref_pick }}</option>
                <option v-for="tg in refs" :key="tg" :value="tg">{{ tg }}</option>
              </select>
              <input v-else v-model.trim="form.ref" class="pb-in tw-font-mono" placeholder="v*" :aria-label="t.version" @change="versionChanged">
            </div>
          </template>
          <div v-else class="pb-in pb-shared-ro">{{ versionText }}</div>
          <div v-if="fieldErrors.ci_ref || fieldErrors.ci_ref_type" class="pb-warn">{{ fieldErrors.ci_ref || fieldErrors.ci_ref_type }}</div>
        </div>
        <div>
          <div class="pb-lbl">{{ t.settings }}</div>
          <div v-if="data.params_hidden" class="pb-faint">{{ t.settings_hidden }}</div>
          <div v-else-if="!paramsKnown" class="pb-faint">{{ t.settings_unknown }}</div>
          <div v-else-if="!form.params.length" class="pb-faint">{{ t.no_settings }}</div>
          <div v-for="p in form.params" :key="p.name" class="pb-shared-param">
            <label class="pb-lbl tw-font-mono" :for="`pb-param-${p.name}`">{{ p.name }}{{ p.required ? ' *' : '' }}</label>
            <select v-if="p.type === 'choice'" :id="`pb-param-${p.name}`" v-model="p.value" class="pb-in tw-font-mono" :disabled="!editable">
              <option value=""/>
              <option v-for="c in p.choices ?? []" :key="c" :value="c">{{ c }}</option>
            </select>
            <select v-else-if="p.type === 'boolean'" :id="`pb-param-${p.name}`" v-model="p.value" class="pb-in tw-font-mono" :disabled="!editable">
              <option value="true">true</option>
              <option value="false">false</option>
            </select>
            <input v-else :id="`pb-param-${p.name}`" v-model="p.value" class="pb-in tw-font-mono" :type="p.type === 'number' ? 'number' : 'text'" :disabled="!editable" :title="p.description">
            <div v-if="fieldErrors[`params.${p.name}`]" class="pb-warn">{{ fieldErrors[`params.${p.name}`] }}</div>
          </div>
        </div>
      </div>
      <div class="pb-cmp">
        <div>
          <label class="pb-lbl" for="pb-shared-status">{{ t.status }}</label>
          <div class="pb-prefixed tw-font-mono"><span>anorak/</span><input id="pb-shared-status" v-model="form.name" class="pb-in tw-font-mono" :disabled="!editable"></div>
          <div v-if="fieldErrors.name" class="pb-warn">{{ fieldErrors.name }}</div>
        </div>
        <div>
          <label class="pb-lbl" for="pb-shared-newer">{{ t.newer }}</label>
          <select id="pb-shared-newer" class="pb-in" :value="form.cancel_older ? 'cancel' : 'both'" :disabled="!editable" @change="form.cancel_older = ($event.target as HTMLSelectElement).value === 'cancel'">
            <option value="cancel">{{ t.newer_cancel }}</option>
            <option value="both">{{ t.newer_both }}</option>
          </select>
        </div>
      </div>
      <div class="pb-row">
        <span class="pb-note tw-flex-1">{{ t.save_note }}</span>
        <span v-if="justSaved" class="pb-faint" role="status">{{ t.saved }}</span>
        <button v-if="editable" type="button" class="pb-btn pb-btn-primary" :disabled="!dirty || busy || checking" @click="save">{{ t.save }}</button>
      </div>
    </div>
  </div>
  <Teleport to="#pb-shared-switch">
    <span class="pb-faint">{{ on ? t.on : t.off }}</span>
    <button type="button" :class="['pb-tog', {off: !on}]" role="switch" :aria-checked="on" :aria-label="t.on" :disabled="!editable || switching" @click="flip"/>
  </Teleport>
</template>
