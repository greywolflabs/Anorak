<script setup lang="ts">
import {computed, nextTick, onBeforeUnmount, onMounted, ref, watch} from 'vue';
import {POST} from '../modules/fetch.ts';
import PipelineKindCards from './PipelineKindCards.vue';
import PipelineProposeBar from './PipelineProposeBar.vue';
import {leavePage, usePipelineDraft} from './pipelineDraft.ts';
import {format, insertAt} from './PipelineNodeEditor.utils.ts';
import type {CondRow, EditFn, EditOps, NodeInput, NodeMCP, NodeMeta, NodeModels, NodeTool, NodeValue} from './PipelineNodeEditor.utils.ts';
import PipelineFileMenu from './PipelineFileMenu.vue';
import {inputTypes, nodeFileOps, renameQueue, useAppliedText, useTypedFields} from './pipelineNodeFile.ts';

type Finding = {field: string; message: string; warning?: boolean};
type FileInput = {name: string; description?: string; type: string; required?: boolean; default?: string; options?: string[]};
type NodeFileView = {
  title: string; name: string; description: string; kind?: string; inputs: FileInput[]; fields: NodeInput[]; fail_if_rows?: CondRow[];
  fail_if_raw?: boolean; values: NodeValue[]; yaml_error?: string; findings: Finding[];
};
type NodeFileUse = {file: string; node: string; kind: string; sets: string[]; link: string; base: string};
type NodeFileAnswer = {content: string; view: NodeFileView; node: NodeMeta; uses: NodeFileUse[]; uses_unknown?: string};
type NodeFileEditorData = {
  view: NodeFileView | null; content: string; blob: string; repo: string; branch?: string; file: string; edit_link?: string;
  propose_link?: string; propose_off?: string; files_link?: string; files_post?: string; read_only?: string; draft_only?: boolean;
  uses: NodeFileUse[]; uses_unknown?: string; use_link: string; texts: Record<string, string>; login?: string; org?: string; tools?: NodeTool[]; mcp?: NodeMCP; output_types?: string[]; models?: NodeModels;
};

const props = defineProps<{data: NodeFileEditorData; page: HTMLElement}>();
const t = props.data.texts;
const editable = !props.data.read_only;
const stem = props.data.file.slice('nodes/'.length).replace(/\.ya?ml$/, '');
const view = ref<NodeFileView | null>(props.data.view);
const gone = ref(false); // a file only a changeset had, gone from this tab's changes
const d = usePipelineDraft(props.data, editable, onReset);
const {draft, stale, busy, frozen, locked} = d;
const errors = ref<Record<string, string>>({}); // a refused form edit's message, by its field
const typed = useTypedFields(); // what's typed into fields whose edits haven't answered
// Used by follows the draft: each answer lists the nodes using it with the changes' other files and its declared inputs
const uses = ref(props.data.uses);
const usesUnknown = ref(props.data.uses_unknown ?? '');
const callers = computed(() => [...new Set(uses.value.map((u) => u.file))]);
for (const el of props.page.querySelectorAll('[data-pb-used-by-head], [data-pb-used-by]')) el.replaceChildren(); // the server's rows give way to the ones drawn here

// answered takes a request's answer as the page's view and draft; + Add node and the file list read the node meta
function answered(json: NodeFileAnswer, changes: number) {
  view.value = json.view;
  // the answer comes from the CI repo, while the page may be a code repo's: its rows link where the page does
  uses.value = json.uses.map((u) => ({...u, link: props.data.use_link.replace('{file}', u.file.split('/').map(encodeURIComponent).join('/')).replace('{node}', u.node)}));
  usesUnknown.value = json.uses_unknown ?? '';
  if (json.content !== draft.value.content) d.commit(json.content, changes);
  const entry = d.cs.files.value[props.data.file];
  if (entry) d.cs.put(props.data.file, {...entry, node: json.node});
}

// the YAML tab's text checks as the file's draft through the page's queue, and stays dirty until that succeeds
const f = useAppliedText(props.data.content, d.queue, async (content, live) => {
  const resp = await POST(props.data.edit_link!, {data: {branch: props.data.branch, file: props.data.file, content, overlay: d.overlay()}});
  const json = await resp.json();
  if (!live()) return null;
  if (!resp.ok) return json.errorMessage ?? resp.statusText;
  answered(json, 1);
  return '';
});
const {text, error, apply} = f;
const markDirty = () => f.dirty.value = true;
function onReset() {
  view.value = props.data.view;
  f.reset(props.data.content);
  errors.value = {};
  inputRenames.clear();
  outputRenames.clear();
  typed.clear();
  uses.value = props.data.uses;
  usesUnknown.value = props.data.uses_unknown ?? '';
  if (props.data.draft_only) gone.value = true;
}

// edit queues the form's ops, built when they reach the queue's front so each starts from the answer before it; the
// kind's cards name fields with.<key> as on a node page, which in a node file are runs.with.<key>. applied hears, still
// within the edit's turn in the queue, whether it applied
function editFile(build: EditOps | (() => EditOps), field = '', changes = 0, applied?: (ok: boolean) => void) {
  if (!editable) return Promise.resolve();
  return d.queue(async (live, markFailed) => {
    try {
      const ops = nodeFileOps(typeof build === 'function' ? build() : build);
      if (!ops.length) return;
      const resp = await POST(props.data.edit_link!, {data: {branch: props.data.branch, file: props.data.file, content: draft.value.content, node_file_ops: ops, overlay: d.overlay()}});
      const json = await resp.json();
      if (!live()) return;
      if (!resp.ok) {
        errors.value = {...errors.value, [field || '_']: json.errorMessage ?? resp.statusText}; // its field shows the file's value again
        markFailed();
        applied?.(false);
        return;
      }
      const rest = {...errors.value};
      delete rest[field || '_'];
      errors.value = rest;
      answered(json, changes || ops.length);
      f.reset(json.content);
      applied?.(true);
    } catch (err) {
      errors.value = {...errors.value, [field || '_']: String(err)};
      markFailed();
      applied?.(false);
    }
  });
}
const edit: EditFn = (build, field = '', _structural, _need, changes = 0) => editFile(build, field, changes);
const setInput = (field: string, value: string) => edit([value === '' ? {op: 'remove_field', field} : {op: 'set_field', field, value}], field);
const findings = (prefix: string) => (view.value?.findings ?? []).filter((x) => x.field === prefix || x.field.startsWith(`${prefix}.`));
const messages = (name: string) => [
  ...findings(`runs.with.${name}`).map((x) => ({text: x.message, warning: x.warning})),
  ...(errors.value[`with.${name}`] ? [{text: errors.value[`with.${name}`], warning: false}] : []),
];
const looseFindings = computed(() => (view.value?.findings ?? []).filter((x) => {
  if (['name', 'description'].includes(x.field) || x.field.startsWith('inputs.')) return false;
  const shown = view.value?.kind ? view.value.fields.filter((i) => !['runs-as', 'when-no-starter', 'secrets'].includes(i.name)) : []; // the cards leave those out
  return !shown.some((i) => x.field === `runs.with.${i.name}`);
}));

// refresh asks for the view and Used by of the draft as it is, changing nothing
const refresh = () => d.queue(async (live) => {
  try {
    const resp = await POST(props.data.edit_link!, {data: {branch: props.data.branch, file: props.data.file, content: draft.value.content, overlay: d.overlay()}});
    const json = await resp.json();
    if (live() && resp.ok) answered(json, 0);
  } catch {} // the server's Used by stays
});

// Insert value: ${{ }} at the cursor of the field it belongs to
function insertValue(field: string, v: NodeValue) {
  const el = props.page.querySelector<HTMLInputElement | HTMLTextAreaElement>(`[data-field="${field}"]`);
  if (!el) return;
  el.value = insertAt(el.value, el.selectionStart ?? el.value.length, el.selectionEnd ?? el.value.length, `\${{ ${v.expr} }}`);
  el.dispatchEvent(new Event('change'));
}

// Inputs: an input renamed by an edit still queued is followed, so later edits of it reach the new name
const inputRenames = renameQueue();
const outputRenames = new Map<string, string>(); // the Returns card's
const openMenu = ref('');
const closeMenus = () => openMenu.value = '';
const toggleMenu = (name: string) => openMenu.value = openMenu.value === name ? '' : name;
// each edit of an input names it as the renames queued before it leave it, read at the queue's front
function setKey(id: string, key: string, value: string) {
  const at = inputRenames.mark();
  return edit(() => [{op: 'set_input', id: inputRenames.follow(id, at), key, value}], `inputs.${id}`);
}
function setOptions(id: string, change: (options: string[]) => string[]) {
  const at = inputRenames.mark();
  return edit(() => {
    const name = inputRenames.follow(id, at);
    return [{op: 'set_input', id: name, key: 'options', options: change(view.value?.inputs.find((i) => i.name === name)?.options ?? [])}];
  }, `inputs.${id}`);
}
function renameInput(id: string, to: string) {
  to = to.trim();
  const from = inputRenames.follow(id, inputRenames.mark());
  if (!to || to === from) return;
  return inputRenames.rename(id, to, (name, applied) => editFile(() => [{op: 'rename_input', id: name(), to}], `inputs.${id}`, 0, applied), d.drain);
}
function removeInput(id: string) {
  closeMenus();
  const at = inputRenames.mark();
  edit(() => [{op: 'remove_input', id: inputRenames.follow(id, at)}], `inputs.${id}`);
}
const newInput = ref(false);
async function startInput() {
  newInput.value = true;
  await nextTick();
  props.page.querySelector<HTMLElement>('[data-field="new-input"]')?.focus();
}
function addInput(name: string) {
  newInput.value = false;
  return name.trim() ? edit([{op: 'add_input', id: name.trim(), value: 'string'}], 'new-input') : undefined;
}
const newOption = ref('');
async function startOption(id: string) {
  newOption.value = id;
  await nextTick();
  props.page.querySelector<HTMLElement>('[data-field="new-option"]')?.focus();
}
function addOption(id: string, value: string) {
  newOption.value = '';
  return value.trim() ? setOptions(id, (options) => options.includes(value.trim()) ? options : [...options, value.trim()]) : undefined;
}
// Escape gives up a new input or option, and its typing
function cancelNew(key: 'new-input' | 'new-option') {
  if (key === 'new-input') newInput.value = false;
  else newOption.value = '';
  typed.drop(key);
}

// the header's Visual | Edit in YAML tabs belong to the page template; the form opens unless the file doesn't parse
const tabs = Array.from(props.page.querySelectorAll<HTMLButtonElement>('[data-pb-view]'));
const tab = ref<'form' | 'yaml'>(props.data.view && !props.data.view.yaml_error ? 'form' : 'yaml');
function showTab(name: 'form' | 'yaml') {
  tab.value = name;
  for (const b of tabs) {
    const on = b.getAttribute('data-pb-view') === name;
    b.classList.toggle('on', on);
    b.setAttribute('aria-selected', String(on));
    b.tabIndex = on ? 0 : -1;
    if (on) props.page.querySelector('#pb-node-file-editor')?.setAttribute('aria-labelledby', b.id);
  }
}
const switching = ref(false);
async function switchTab(name: 'form' | 'yaml') {
  closeMenus();
  if (name === tab.value || switching.value) return;
  switching.value = true; // both panes are inert meanwhile, so no edit joins the queue after this wait
  try {
    if (name === 'form' && f.dirty.value) {
      await apply(true);
      if (f.failed.value || view.value?.yaml_error) return; // its findings say why
    }
    await d.drain();
    if (name === 'yaml' && !f.dirty.value) text.value = draft.value.content; // the pane opens on the file as the form left it
    if (name === 'form' && (!view.value || view.value.yaml_error)) return;
  } finally {
    switching.value = false;
  }
  showTab(name);
}
const onTabClick = (e: Event) => switchTab((e.currentTarget as HTMLElement).getAttribute('data-pb-view') as 'form' | 'yaml');

// the file bar's ⋯ menu renames or deletes it in the changes, then opens it at its new path or the file list
const renamed = (to: string) => leavePage(window.location.pathname.slice(0, -props.data.file.length) + to + window.location.search);
const deleted = () => leavePage(props.data.files_link!);

// the bar's kind pill follows the draft's runs.using
const pill = props.page.querySelector<HTMLElement>('[data-pb-node-file-kind]');
watch(() => view.value?.kind ?? '', (kind) => {
  if (!pill) return;
  pill.className = `pb-kind${kind ? ` pb-kind-${kind}` : ' tw-hidden'}`;
  pill.textContent = kind ? t[`node_file_kind_${kind}`] : '';
});

const unapplied = () => (f.failed.value ? t.node_file_unapplied : ''); // Propose, Rename and Delete wait for the YAML to apply
const blocked = computed(() => props.data.propose_off || (stale.value ? t.stale : '') || unapplied());
const showBar = computed(() => d.cs.live !== null || d.cs.total.value > 0 || d.opened.value !== null || d.bar !== null);
const onBeforeUnload = (e: BeforeUnloadEvent) => {
  if (busy.value > 0 || f.dirty.value || typed.dirty.value || !d.storable.value && d.cs.total.value > 0) e.preventDefault();
};
onMounted(async () => {
  for (const b of tabs) b.addEventListener('click', onTabClick);
  window.addEventListener('beforeunload', onBeforeUnload);
  document.addEventListener('click', closeMenus);
  const stored = d.restore();
  if (props.data.draft_only && !stored) {
    gone.value = true;
    return;
  }
  if (stored && stored.content !== props.data.content) {
    text.value = stored.content;
    await apply(true);
  } else if (Object.keys(d.cs.files.value).length) {
    await refresh(); // the changes' other files may use it differently than the commit does
  }
  showTab(f.failed.value || !view.value || view.value.yaml_error ? 'yaml' : 'form');
});
onBeforeUnmount(() => {
  for (const b of tabs) b.removeEventListener('click', onTabClick);
  window.removeEventListener('beforeunload', onBeforeUnload);
  document.removeEventListener('click', closeMenus);
});
</script>

<template>
  <div class="pb-form">
    <div v-if="gone" class="pb-empty">{{ t.node_file_gone }}</div>
    <template v-else>
      <div v-if="stale" class="pb-warn">{{ d.staleText.value ? format(t.stale_file, d.staleFile.value, d.staleText.value) : t.stale }} <button type="button" class="pb-addl" @click="d.reload">{{ t.stale_reload }}</button></div>
      <div v-if="draft.op === 'delete'" class="pb-warn">{{ t.file_deleted }}</div>
      <div v-else-if="d.renamedTo.value" class="pb-warn">{{ format(t.file_renamed, d.renamedTo.value) }}</div>
      <template v-if="tab === 'form' && view && !view.yaml_error">
        <div class="tw-flex tw-flex-col tw-gap-[10px]" :inert="switching || frozen || locked || undefined">
          <div v-if="errors._" class="pb-warn" role="alert">{{ errors._ }}</div>
          <div v-if="looseFindings.length" class="pb-findings">
            <div v-for="x in looseFindings" :key="x.field + x.message" :class="x.warning ? 'pb-faint' : 'pb-err'"><span v-if="x.field" class="tw-font-mono">{{ x.field }}</span> {{ x.message }}</div>
          </div>
          <div class="pb-card">
            <div class="pb-card-h pb-row">{{ t.node_file_card }}<span class="tw-flex-1"/><span v-if="view.kind" class="pb-card-hint tw-font-mono">{{ format(t.node_file_runs, `anorak/${view.kind}@v1`) }}</span></div>
            <div class="pb-card-b">
              <div class="pb-g2">
                <div>
                  <label class="pb-lbl" for="pb-nf-name">{{ t.node_file_name }}</label>
                  <input id="pb-nf-name" class="pb-in pb-nf-in" :disabled="!editable" :placeholder="stem" v-bind="typed.bind('name', view.name, (v) => edit([{op: 'set_meta', field: 'name', value: v.trim()}], 'name'))">
                </div>
                <div>
                  <label class="pb-lbl" for="pb-nf-stem">{{ t.node_file_used_as }}</label>
                  <input id="pb-nf-stem" class="pb-in pb-nf-in" :value="stem" disabled>
                </div>
              </div>
              <div v-for="x in findings('name')" :key="x.message" :class="x.warning ? 'pb-note' : 'pb-err'">{{ x.message }}</div>
              <div v-if="errors.name" class="pb-err">{{ errors.name }}</div>
              <div>
                <label class="pb-lbl" for="pb-nf-description">{{ t.node_file_description }}</label>
                <input id="pb-nf-description" class="pb-in pb-nf-in" :disabled="!editable" :placeholder="t.node_file_description_placeholder" v-bind="typed.bind('description', view.description, (v) => edit([{op: 'set_meta', field: 'description', value: v.trim()}], 'description'))">
                <div v-for="x in findings('description')" :key="x.message" :class="x.warning ? 'pb-note' : 'pb-err'">{{ x.message }}</div>
                <div v-if="errors.description" class="pb-err">{{ errors.description }}</div>
              </div>
            </div>
          </div>

          <div class="pb-card">
            <div class="pb-card-h pb-row">{{ t.inputs }}<span class="tw-flex-1"/><span class="pb-card-hint">{{ t.node_file_inputs_hint }}</span></div>
            <div class="pb-card-b">
              <div v-if="view.inputs.length" class="pb-nfr pb-nfr-h pb-lbl"><span>{{ t.node_file_input_name }}</span><span>{{ t.node_file_input_type }}</span><span>{{ t.node_file_input_default }}</span><span>{{ t.node_file_input_required }}</span><span/></div>
              <span v-else-if="!newInput" class="pb-faint">{{ t.node_file_no_inputs }}</span>
              <div v-for="i in view.inputs" :key="i.name" class="pb-nfi">
                <div class="pb-nfr">
                  <input class="pb-in pb-nf-in" :disabled="!editable" :aria-label="t.node_file_input_name" v-bind="typed.bind(`inputs.${i.name}.name`, i.name, (v) => renameInput(i.name, v))">
                  <select class="pb-in pb-nf-in" :disabled="!editable" :value="i.type" :aria-label="`${i.name} ${t.node_file_input_type}`" @change="setKey(i.name, 'type', ($event.target as HTMLSelectElement).value)">
                    <option v-if="!inputTypes.includes(i.type)" :value="i.type">{{ i.type }}</option>
                    <option v-for="ty in inputTypes" :key="ty" :value="ty">{{ ty }}</option>
                  </select>
                  <input
                    class="pb-in pb-nf-in pb-nf-default" :data-field="`inputs.${i.name}.default`" :disabled="!editable || i.required"
                    :placeholder="i.required ? t.node_file_default_required : t.node_file_default_none" :aria-label="`${i.name} ${t.node_file_input_default}`"
                    v-bind="typed.bind(`inputs.${i.name}.default`, i.required ? '' : i.default ?? '', (v) => setKey(i.name, 'default', v))"
                  >
                  <button
                    type="button" class="pb-tog" :class="{off: !i.required}" role="switch" :aria-checked="Boolean(i.required)" :disabled="!editable"
                    :aria-label="`${i.name} ${t.node_file_input_required}`" @click="setKey(i.name, 'required', i.required ? 'false' : 'true')"
                  />
                  <span class="pb-menu-wrap">
                    <button type="button" class="pb-menu-btn" :aria-label="i.name" @click.stop="toggleMenu(`input-${i.name}`)">⋯</button>
                    <div v-if="openMenu === `input-${i.name}`" class="pb-dd" @click.stop>
                      <button type="button" @click="switchTab('yaml')">{{ t.edit_in_yaml }}</button>
                      <button v-if="editable" type="button" class="pb-del" @click="removeInput(i.name)">{{ t.delete }}</button>
                    </div>
                  </span>
                </div>
                <input class="pb-in pb-nf-in" :disabled="!editable" :placeholder="t.node_file_description" :aria-label="`${i.name} ${t.node_file_description}`" v-bind="typed.bind(`inputs.${i.name}.description`, i.description ?? '', (v) => setKey(i.name, 'description', v.trim()))">
                <div v-if="i.type === 'choice'" class="pb-chips">
                  <span class="pb-lbl pb-nf-options">{{ t.node_file_options }}</span>
                  <span v-for="o in i.options ?? []" :key="o" class="pb-chip tw-font-mono">{{ o }}<button v-if="editable" type="button" class="pb-x" :aria-label="t.remove + ' ' + o" @click="setOptions(i.name, (options) => options.filter((x) => x !== o))">×</button></span>
                  <input
                    v-if="newOption === i.name" class="pb-in pb-nf-in pb-nf-option" data-field="new-option" :aria-label="t.node_file_options" v-bind="typed.bind('new-option', '', (v) => addOption(i.name, v))"
                    @keydown.enter.prevent="($event.target as HTMLInputElement).blur()" @keydown.esc="cancelNew('new-option')"
                  >
                  <button v-else-if="editable" type="button" class="pb-addl" @click="startOption(i.name)">{{ t.node_file_add_option }}</button>
                </div>
                <div v-for="x in findings(`inputs.${i.name}`)" :key="x.field + x.message" :class="x.warning ? 'pb-note' : 'pb-err'">{{ x.message }}</div>
                <div v-if="errors[`inputs.${i.name}`]" class="pb-err">{{ errors[`inputs.${i.name}`] }}</div>
              </div>
              <div v-if="newInput" class="pb-nfi">
                <div class="pb-nfr">
                  <input
                    class="pb-in pb-nf-in" data-field="new-input" :aria-label="t.node_file_input_name" v-bind="typed.bind('new-input', '', addInput)"
                    @keydown.enter.prevent="($event.target as HTMLInputElement).blur()" @keydown.esc="cancelNew('new-input')"
                  >
                  <select class="pb-in pb-nf-in" disabled><option>string</option></select>
                </div>
              </div>
              <div v-if="errors['new-input']" class="pb-err">{{ errors['new-input'] }}</div>
              <button v-if="editable && !newInput" type="button" class="pb-addl" @click="startInput">{{ t.node_file_add_input }}</button>
            </div>
          </div>

          <PipelineKindCards
            v-if="view.kind" :kind="view.kind" :inputs="view.fields" :fail-if-rows="view.fail_if_rows" :fail-if-raw="view.fail_if_raw" file
            :editable="editable" :not-branch="data.read_only === 'not_branch'" :texts="t" :tools="data.tools" :mcp="data.mcp" :output-types="data.output_types" :models="data.models" :org="data.org" :login="data.login"
            :direct="view.values" :further="[]" :pending-renames="outputRenames" :typed="typed" :edit="edit" :set-input="setInput" :messages="messages"
            @insert="insertValue"
          />
        </div>
      </template>
      <template v-else>
        <div v-if="error" class="pb-warn" role="alert">{{ error }} <button type="button" class="pb-addl" @click="apply(true)">{{ t.retry }}</button></div>
        <textarea
          v-model="text" class="pb-yaml pb-yaml-edit" spellcheck="false" :readonly="!editable || switching || frozen || locked"
          :aria-label="t.edit_in_yaml" :rows="Math.max(8, text.split('\n').length + 1)" @input="markDirty" @change="apply()"
        />
        <div v-for="x in view?.findings ?? []" :key="x.field + x.message" :class="x.warning ? 'pb-note' : 'pb-err'">
          <span v-if="x.field" class="tw-font-mono">{{ x.field }}</span> {{ x.message }}
        </div>
        <div class="pb-note">{{ t.node_file_yaml_note }}</div>
      </template>
    </template>
  </div>
  <Teleport v-if="editable && !gone" to=".pb-bar">
    <PipelineFileMenu
      :d="d" :file="data.file" :branch="data.branch" :files-post="data.files_post!" :texts="t" :callers="callers" :nothing="t.node_file_delete_nothing" :blocked="unapplied"
      @renamed="renamed" @deleted="deleted"
    />
  </Teleport>
  <Teleport to="[data-pb-used-by-head]">{{ t.node_file_used_by }} <span class="pb-faint">{{ format(uses.length === 1 ? t.node_file_nodes_1 : t.node_file_nodes_n, uses.length) }}</span></Teleport>
  <Teleport to="[data-pb-used-by]">
    <a v-for="u in uses" :key="`${u.file} ${u.node}`" class="pb-ub" :href="u.link">
      <span :class="`pb-dot pb-dot-${u.kind}`"/><span class="tw-font-mono pb-ub-file" :title="u.file">{{ u.base }}</span><span class="pb-faint">›</span><b class="tw-font-mono">{{ u.node }}</b>
      <span class="tw-flex-1"/>
      <span class="pb-faint pb-ub-sets">{{ u.sets.length ? format(t.node_file_sets, u.sets.join(', ')) : t.node_file_defaults_only }}</span>
    </a>
    <div v-if="!uses.length" class="pb-faint">{{ t.node_file_unused }}</div>
    <div v-if="usesUnknown" class="pb-warn">{{ usesUnknown }}</div>
    <div class="pb-note">{{ t.node_file_reach }}</div>
  </Teleport>
  <Teleport v-if="showBar" to="#pb-save-slot">
    <PipelineProposeBar :d="d" :file="data.file" :texts="t" :blocked="blocked" :files-link="data.files_link" @discard="d.reset"/>
  </Teleport>
</template>
