<script setup lang="ts">
import {computed, nextTick, onMounted, reactive, ref} from 'vue';
import {GET, POST} from '../modules/fetch.ts';
import {format, lineDiff, type DiffRow} from './PipelineNodeEditor.utils.ts';
import PipelineOnEvents, {type EventSpec, type OnOp, type OnView} from './PipelineOnEvents.vue';

type Param = {name: string; type: string; description?: string; required?: boolean; choices?: string[]; value: string};
type Version = {commit: string; number: number; note: string; by?: string; when_unix: number};
type Update = {from: Version; to: Version; newer: Version[]};
type UpdateFile = {path: string; from?: string; op: string; before: string; after: string; too_large?: boolean};
type UpdateTry = {run_id: number; status: string; ref: string; link: string};
type TryRefs = {branches: string[]; tags: string[]; pulls: {index: number; title: string; ref: string}[]};
type Mode = 'auto' | 'ask' | 'stay';
type Card = {
  version: number; on_link: string; save_link: string; can_edit: boolean; events_editable: boolean; view: OnView; events: EventSpec[];
  name: string; cancel_older: boolean; ref_type: string; ref: string; ask_updates: boolean; ci_name: string; production?: Version; pinned?: Version;
  history_link?: string; update?: Update; update_link: string; open_update?: boolean; open_try?: boolean; params: Param[]; params_known: boolean; params_hidden: boolean; on: boolean; switch_link: string; texts: Record<string, string>;
};

// the card In this repo it starts on of a shared pipeline's page: its events and Updates save as each changes, its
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
const saved = reactive({
  name: props.data.name, cancel_older: props.data.cancel_older, ref_type: props.data.ref_type, ref: props.data.ref, ask_updates: props.data.ask_updates,
  params: props.data.params.map((p) => ({...p})),
});
const form = reactive({name: saved.name, cancel_older: saved.cancel_older, ref_type: saved.ref_type, ref: saved.ref, ask_updates: saved.ask_updates, params: saved.params.map((p) => ({...p}))});
const pinned = ref(props.data.pinned);
const update = ref(props.data.update);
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
    const theirs = {name: json.name, cancel_older: json.cancel_older, ref_type: json.ref_type, ref: json.ref, ask_updates: json.ask_updates};
    Object.assign(saved, {...theirs, params: params.map((p) => ({...p}))});
    Object.assign(form, {...theirs, params});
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
  form.ask_updates !== saved.ask_updates || form.params.some((p, i) => p.value !== saved.params[i]?.value) || form.params.length !== saved.params.length);
const modes: Mode[] = ['auto', 'ask', 'stay'];
function modeOf(f: {ref_type: string; ref: string; ask_updates: boolean}): Mode | '' {
  if (f.ref_type === 'branch' && !f.ref) return 'auto';
  if (f.ref_type === 'version') return f.ask_updates ? 'ask' : 'stay';
  return ''; // a tag, set with Change pipeline
}
const mode = computed(() => modeOf(form));
// the version Ask me and Stay keep: the one pinned, or production's newest that picking one pins
const keptNumber = computed(() => String((mode.value === 'auto' || !pinned.value ? props.data.production?.number : pinned.value.number) ?? '…'));
const hint = (m: Mode) => (m === 'auto' ? format(t.updates_auto_hint, props.data.ci_name || '…') : format(t[`updates_${m}_hint`], keptNumber.value));
const iso = (unix: number) => new Date(unix * 1000).toISOString();
// the version the line under Updates names: production's newest for Automatically, else the pinned one
const shown = computed(() => (mode.value === 'auto' ? props.data.production : mode.value ? pinned.value : undefined));

// Updates save at once: Ask me and Stay pin production's newest, which the server picks; a version that needs settings
// first shows them, and Save finishes
async function pickMode(m: Mode) {
  if (!editable || busy.value || checking.value || m === mode.value) return;
  if (m === 'auto') {
    Object.assign(form, {ref_type: 'branch', ref: '', ask_updates: false});
  } else {
    Object.assign(form, {ref_type: 'version', ref: mode.value === 'auto' || form.ref_type !== 'version' ? '' : form.ref, ask_updates: m === 'ask'});
  }
  await checkVersion(paramValues(), false);
  const blocked = Object.keys(fieldErrors.value).some((k) => k !== 'name');
  if (!blocked) await save();
}
const paramValues = () => Object.fromEntries(form.params.map((p) => [p.name, p.value]));

async function save() {
  if (!editable || busy.value || checking.value) return;
  busy.value = true;
  try {
    const {ok, json} = await post(props.data.save_link, {
      version: version.value, name: form.name.trim().replace(/^anorak\//, ''), cancel_older: form.cancel_older, ref_type: form.ref_type, ref: form.ref,
      ask_updates: form.ask_updates, params: paramValues(),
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
    form.ref = json.ref;
    pinned.value = json.pinned;
    if (form.ref_type !== 'version' || form.ref === update.value?.to.commit) update.value = undefined;
    Object.assign(saved, {name: form.name, cancel_older: form.cancel_older, ref_type: form.ref_type, ref: form.ref, ask_updates: form.ask_updates, params: form.params.map((p) => ({...p}))});
    justSaved.value = true;
    setTimeout(() => (justSaved.value = false), 2000);
  } catch (err) {
    error.value = String(err);
  } finally {
    busy.value = false;
  }
}

// the update dialog: what production changes in the pipeline since the pinned version, and the settings it takes;
// Update pins production's newest and keeps Ask me or Stay
const updateDialog = ref<HTMLDialogElement>();
const pending = ref<{
  files: (UpdateFile & {rows: DiffRow[] | null})[]; more: boolean; params: Param[]; added: string[]; error: string; sending: boolean;
  tryLink?: string; tryRefs?: TryRefs; tryRefused?: string; tryRef: string; tryRun?: UpdateTry; trying: boolean;
}>();
async function openUpdate() {
  if (!update.value || !editable) return;
  try {
    const resp = await GET(props.data.update_link);
    const json = await resp.json();
    if (!resp.ok) {
      error.value = json.errorMessage ?? resp.statusText;
      return;
    }
    update.value = json.update;
    const refs: TryRefs | undefined = json.try_refs;
    pending.value = {
      files: json.files.map((f: UpdateFile) => ({...f, rows: f.too_large ? null : lineDiff(f.before, f.after)})),
      more: json.more, params: json.params, added: json.new_params, error: '', sending: false,
      tryLink: json.try_link, tryRefs: refs, tryRefused: json.try_refused, tryRun: json.try, trying: false,
      tryRef: refs?.branches.length ? `refs/heads/${refs.branches[0]}` : '',
    };
    updateDialog.value!.showModal();
    watchTry();
  } catch (err) {
    error.value = String(err);
  }
}
// Try it first: the offered version once on a branch, tag or pull request, as you, posting no check; its line follows
// the run until it ends
let tryTimer: ReturnType<typeof setTimeout> | undefined;
function watchTry() {
  clearTimeout(tryTimer);
  if (pending.value?.tryRun?.status !== 'running') return;
  tryTimer = setTimeout(async () => {
    try {
      const resp = await GET(props.data.update_link);
      if (resp.ok && pending.value) pending.value.tryRun = (await resp.json()).try;
    } finally {
      watchTry();
    }
  }, 3000);
}
async function startTry() {
  const p = pending.value!;
  p.trying = true;
  p.error = '';
  try {
    const resp = await POST(p.tryLink!, {data: {ref: p.tryRef, to: update.value!.to.commit, params: Object.fromEntries(p.params.map((x) => [x.name, x.value]))}});
    const json = await resp.json();
    if (!resp.ok) {
      p.error = json.fields ? Object.values(json.fields).join(' ') : (json.errorMessage ?? resp.statusText);
      return;
    }
    p.tryRun = json.try;
    watchTry();
  } catch (err) {
    p.error = String(err);
  } finally {
    p.trying = false;
  }
}
const tryDot = (status: string) => ({success: 'd-ok', failure: 'd-fail', cancelled: 'd-fail', running: 'd-run'})[status] ?? 'd-none';
const tryText = (r: UpdateTry) => format(r.status === 'running' ? t.update_trying : t.update_tried, r.ref, t[`update_try_${r.status}`] ?? r.status);
function closeUpdate() {
  clearTimeout(tryTimer);
  if (!pending.value?.sending) updateDialog.value?.close();
}
async function sendUpdate() {
  const p = pending.value!;
  p.sending = true;
  try {
    const values = Object.fromEntries(p.params.map((x) => [x.name, x.value]));
    const {ok, json} = await post(props.data.save_link, {
      version: version.value, name: saved.name, cancel_older: saved.cancel_older, ref_type: 'version', ref: update.value!.to.commit,
      ask_updates: saved.ask_updates, params: values,
    });
    if (!ok) {
      p.error = json.errors ? Object.values(json.errors).join(' ') : (json.errorMessage ?? '');
      return;
    }
    version.value = json.version;
    pinned.value = json.pinned;
    form.ref = json.ref;
    form.params = p.params.map((x) => ({...x}));
    Object.assign(saved, {ref_type: 'version', ref: json.ref, params: p.params.map((x) => ({...x}))});
    Object.assign(form, {ref_type: 'version'});
    update.value = undefined;
    paramsKnown.value = true;
    updateDialog.value!.close();
  } catch (err) {
    p.error = String(err);
  } finally {
    p.sending = false;
  }
}
const opLabel = (f: UpdateFile) => ({create: t.update_new_file, delete: t.update_deleted, rename: format(t.update_renamed_from, f.from ?? '')})[f.op] ?? '';
const diffPrefix = (row: DiffRow) => ({c: '  ', a: '+ ', r: '- ', gap: '', nonl: ''})[row.kind];
onMounted(async () => {
  if (!props.data.open_update) return;
  await openUpdate();
  if (props.data.open_try) {
    await nextTick();
    document.querySelector<HTMLSelectElement>('#pb-update-try-ref')?.focus();
  }
});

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
  <div v-if="update" class="pb-shared-update" data-testid="shared-update">
    <div><b>{{ update.newer.length === 1 ? t.update_one : format(t.update_many, update.newer.length) }}</b> {{ format(t.update_since, update.from.number) }}</div>
    <div v-for="v in update.newer" :key="v.commit">
      v{{ v.number }} {{ v.note }}{{ v.by ? ` · ${v.by}` : '' }} · <relative-time :datetime="iso(v.when_unix)" prefix=""/>
    </div>
    <div v-if="editable" class="pb-row">
      <button type="button" class="pb-btn pb-btn-primary" :disabled="busy || checking" data-testid="shared-update-go" @click="openUpdate">{{ format(t.update_to, update.to.number) }}</button>
      <button type="button" class="pb-btn" @click="openUpdate">{{ t.update_try }}</button>
      <button type="button" class="pb-lk" @click="openUpdate">{{ t.update_see }}</button>
    </div>
  </div>
  <dialog ref="updateDialog" class="pb-mbox" aria-labelledby="pb-update-h" @cancel.prevent="closeUpdate">
    <div v-if="pending && update">
      <div id="pb-update-h" class="pb-mbox-h">{{ format(t.update_heading, saved.name, update.to.number) }}</div>
      <div class="pb-mbox-b">
        <template v-for="f in pending.files" :key="f.path">
          <div class="pb-dh">
            <span><b class="tw-font-mono">{{ f.path }}</b></span>
            <span v-if="opLabel(f)" class="pb-ftag">{{ opLabel(f) }}</span>
          </div>
          <div v-if="f.rows" class="pb-diff" data-testid="update-diff">
            <div v-for="(row, i) in f.rows" :key="i" :class="'pb-diff-' + row.kind">{{ row.kind === 'nonl' ? t.update_no_newline : diffPrefix(row) + row.text }}</div>
          </div>
          <div v-else class="pb-note">{{ t.update_too_large }}</div>
        </template>
        <div v-if="pending.more" class="pb-note">{{ t.update_more }}</div>
        <div v-for="p in pending.params" :key="p.name" class="pb-shared-param">
          <label class="pb-lbl tw-font-mono" :for="`pb-update-${p.name}`">{{ pending.added.includes(p.name) ? format(t.update_new_setting, p.name) : p.name }}{{ p.required ? ' *' : '' }}</label>
          <select v-if="p.type === 'choice'" :id="`pb-update-${p.name}`" v-model="p.value" class="pb-in tw-font-mono">
            <option value=""/>
            <option v-for="c in p.choices ?? []" :key="c" :value="c">{{ c }}</option>
          </select>
          <select v-else-if="p.type === 'boolean'" :id="`pb-update-${p.name}`" v-model="p.value" class="pb-in tw-font-mono">
            <option value="true">true</option>
            <option value="false">false</option>
          </select>
          <input v-else :id="`pb-update-${p.name}`" v-model="p.value" class="pb-in tw-font-mono" :type="p.type === 'number' ? 'number' : 'text'" :title="p.description">
        </div>
        <div v-if="pending.tryLink">
          <label class="pb-lbl" for="pb-update-try-ref">{{ t.update_try_on }}</label>
          <select id="pb-update-try-ref" v-model="pending.tryRef" class="pb-in">
            <optgroup :label="t.update_try_branches">
              <option v-for="b in pending.tryRefs!.branches" :key="b" :value="`refs/heads/${b}`">{{ b }}</option>
            </optgroup>
            <optgroup v-if="pending.tryRefs!.pulls.length" :label="t.update_try_pulls">
              <option v-for="pr in pending.tryRefs!.pulls" :key="pr.ref" :value="pr.ref">#{{ pr.index }} · {{ pr.title }}</option>
            </optgroup>
            <optgroup v-if="pending.tryRefs!.tags.length" :label="t.update_try_tags">
              <option v-for="tg in pending.tryRefs!.tags" :key="tg" :value="`refs/tags/${tg}`">{{ tg }}</option>
            </optgroup>
          </select>
          <div v-if="pending.tryRun" class="pb-shared-try" data-testid="update-try">
            <span :class="['pb-dot', tryDot(pending.tryRun.status)]"/>
            <span class="tw-flex-1">{{ tryText(pending.tryRun) }}</span>
            <a :href="pending.tryRun.link">{{ t.update_open_run }}</a>
          </div>
        </div>
        <div v-else-if="pending.tryRefused" class="pb-note">{{ pending.tryRefused }}</div>
        <div class="pb-okb">{{ format(t.update_live, update.to.number) }}</div>
        <div v-if="pending.error" class="pb-err" role="alert">{{ pending.error }}</div>
        <div class="pb-row">
          <span class="tw-flex-1"/>
          <button type="button" class="pb-btn" :disabled="pending.sending" @click="closeUpdate">{{ t.cancel }}</button>
          <button
            v-if="pending.tryLink" type="button" class="pb-btn" :disabled="pending.trying || !pending.tryRef || pending.tryRun?.status === 'running'"
            data-testid="update-try-go" @click="startTry"
          >
            ▶ {{ pending.tryRun ? t.update_try_again : t.update_try }}
          </button>
          <button type="button" class="pb-btn go" :disabled="pending.sending" data-testid="update-go" @click="sendUpdate">{{ t.update_go }}</button>
        </div>
      </div>
    </div>
  </dialog>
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
      <div class="pb-shared-updates">
        <div id="pb-shared-updates" class="pb-lbl">{{ t.updates }}</div>
        <div v-if="!mode" class="pb-faint">{{ format(saved.ref_type === 'newest_tag' ? t.updates_pattern : t.updates_tag, saved.ref) }}</div>
        <div class="pb-opt3" role="radiogroup" aria-labelledby="pb-shared-updates">
          <button
            v-for="m in modes" :key="m" type="button" role="radio" :class="['pb-opt', {on: mode === m}]" :aria-checked="mode === m"
            :disabled="!editable || busy || checking" :data-mode="m" @click="pickMode(m)"
          >
            <b>{{ t[`updates_${m}`] }}</b><small>{{ hint(m) }}</small>
          </button>
        </div>
        <div v-if="fieldErrors.ci_ref || fieldErrors.ci_ref_type" class="pb-warn">{{ fieldErrors.ci_ref || fieldErrors.ci_ref_type }}</div>
        <div class="pb-note pb-shared-now">
          <span v-if="shown">
            {{ format(mode === 'auto' ? t.updates_now : t.updates_on, shown.number, shown.note) }} {{ t.updates_promoted }} <relative-time :datetime="iso(shown.when_unix)" prefix=""/>{{ shown.by ? ` ${format(t.updates_promoted_by, shown.by)}` : '' }}.
          </span>
          <span v-else-if="mode && mode !== 'auto' && data.ci_name">{{ format(t.updates_gone, data.ci_name) }}</span>
          <a v-if="data.history_link" :href="data.history_link">{{ t.version_history }}</a>
        </div>
      </div>
      <div class="pb-cmp">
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
