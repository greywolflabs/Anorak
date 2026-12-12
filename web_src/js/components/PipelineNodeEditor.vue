<script setup lang="ts">
import {computed, nextTick, onBeforeUnmount, onMounted, ref, watch} from 'vue';
import {POST} from '../modules/fetch.ts';
import PipelineInsertValue from './PipelineInsertValue.vue';
import PipelineKindCards from './PipelineKindCards.vue';
import PipelineProposeBar from './PipelineProposeBar.vue';
import PipelineRunsAs from './PipelineRunsAs.vue';
import SvgIcon from './SvgIcon.vue';
import {readyFor, useTypedFields} from './pipelineNodeFile.ts';
import {leavePage, usePipelineDraft} from './pipelineDraft.ts';
import {engineName} from '../features/agents/agent-profiles.ts';
import {findingHint, fleetTemplateFor, fleetTemplateLink, type PipelineFleet} from './pipelineFleet.ts';
import {
  choiceOps, format, insertAt, nodeInputs, timeoutMinutes,
} from './PipelineNodeEditor.utils.ts';
import type {CondRow, NodeInput as Input, NodeMCP, NodeModels, NodeTool as Tool, NodeValue as Value} from './PipelineNodeEditor.utils.ts';

type Step = {name?: string; id?: string; uses?: string; run?: string; disabled?: boolean; with?: Input[]; inputs_note?: string};
type Finding = {field: string; message: string; warning?: boolean; code?: string; label?: string};
export type NodeView = {
  id: string; kind: string; uses?: string; engine?: string; needs: string[]; if?: string; if_rows: CondRow[]; if_raw?: boolean;
  may_need: string[]; values: Value[]; extra_keys?: string[]; yaml: string; yaml_error?: string; findings: Finding[];
  job?: {runs_on: string; runs_on_raw?: boolean; runs_on_labels?: string[]; labels: string[]; timeout: string; steps: Step[]};
  workflow?: {uses: string; files: string[]; inputs: Input[]};
  inputs?: Input[]; fail_if_rows?: CondRow[]; fail_if_raw?: boolean;
  node_file?: {path: string; title?: string; description?: string; kind?: string; outputs?: string[]; problem?: string};
};
export type NodeEditorData = {
  view: NodeView | null; node: string; content: string; blob: string; repo: string; branch?: string; file: string; edit_link?: string;
  propose_link?: string; propose_off?: string; node_link?: string; draft_only?: boolean;
  read_only?: string; read_only_why?: string; file_link: string; files_link: string; edit_at?: string; edit_at_label?: string; read_only_run?: number; texts: Record<string, string>;
  login?: string; org?: string; tools?: Tool[]; output_types?: string[]; models?: NodeModels;
  node_file_link: string; mcp?: NodeMCP; fleet?: PipelineFleet | null;
};

const props = defineProps<{data: NodeEditorData; page: HTMLElement}>();
// agents admins added from the ACP list, shown greyed out with the engines, as no node runs on them
const listEngines = window.config.engines.filter((e) => e.from_list);
const t = props.data.texts;
const editable = !props.data.read_only;

// a node only the draft has starts from an empty view, filled from the draft
const start: NodeView = props.data.view ?? {id: props.data.node, kind: '', needs: [], if_rows: [], may_need: [], values: [], yaml: '', findings: []};
const view = ref<NodeView>(start);
const gone = ref(false); // the draft doesn't have the node
const loadFailed = ref(false);
let missing = false; // the last edit's answer said the node isn't in the draft
const d = usePipelineDraft(props.data, editable, () => {
  insertedNeeds.clear();
  pendingRenames.clear();
  typed.clear();
  view.value = start;
  yamlText.value = start.yaml;
  errors.value = {};
  rev.value++;
  gone.value = !props.data.view;
  if (gone.value) props.page.querySelector('[data-pb-draft-kind]')?.classList.add('tw-hidden');
});
const {draft, stale, storable, busy, frozen, locked} = d;
const typed = useTypedFields(); // what's typed into fields whose edits haven't answered
const tab = ref<'form' | 'yaml'>('form');
const yamlText = ref(start.yaml);
const errors = ref<Record<string, string>>({});
const openMenu = ref(''); // which ⋯ or + menu is open
const adding = ref<'' | 'run' | 'uses'>('');
const newStep = ref({name: '', body: ''});
const editingStep = ref(''); // "<index>.name" or "<index>.body" while a step's line is being edited
const dragFrom = ref(-1);
const rev = ref(0); // bumps after a refused edit, so its field shows the value it still has
const stepsBusy = ref(false); // a step move, copy, toggle or delete is in flight, so step indexes may change
const stepsShown = ref(true); // the steps listed are the draft's, not the commit's left by a failed restore

const findingsFor = (field: string) => view.value.findings.filter((f) => f.field === `jobs.${view.value.id}${field}`);
const jobLabels = computed(() => view.value.job?.runs_on_labels ?? []);
const jobTemplate = computed(() => fleetTemplateFor(props.data.fleet, jobLabels.value));
const templateTitle = computed(() => jobTemplate.value ? format(t.fleet_template, jobLabels.value[0], jobTemplate.value.name) + (jobTemplate.value.restricted ? t.fleet_restricted : '') : '');
const runnerHint = (f: Finding) => findingHint(props.data.fleet, f, jobLabels.value, t);
const looseFindings = computed(() => view.value.findings.filter((f) => !shownFields.value.has(f.field)));
const shownFields = computed(() => {
  const id = view.value.id;
  const s = new Set([`jobs.${id}.needs`, `jobs.${id}.if`, `jobs.${id}.runs-on`, `jobs.${id}.timeout-minutes`, `jobs.${id}.uses`]);
  for (const i of view.value.inputs ?? view.value.workflow?.inputs ?? []) s.add(`jobs.${id}.with.${i.name}`);
  view.value.job?.steps.forEach((_, i) => s.add(`jobs.${id}.steps[${i}].uses`));
  return s;
});

type Ops = Record<string, unknown>[];
const insertedNeeds = new Map<string, string>(); // a field's inserted value from a node further up, sent with its edit
const pendingRenames = new Map<string, string>(); // Returns rows renamed by edits still queued, old name to new
// edit queues ops, built when they reach the front, so each one starts from the answer to the edit before it; need joins
// a node to Runs after in the same request
// changes is how many unsaved changes the edit counts as, when its ops are one change to the person
function edit(build: Ops | (() => Ops), field = '', structural = false, need = '', changes = 0) {
  if (!editable) return Promise.resolve();
  if (structural) stepsBusy.value = true;
  return d.queue(async (live) => {
    try {
      const ops = typeof build === 'function' ? build() : build;
      if (need && !view.value.needs.includes(need)) ops.unshift({op: 'set_needs', needs: [...view.value.needs, need]});
      const resp = await POST(props.data.edit_link!, {data: {branch: props.data.branch, file: props.data.file, node: view.value.id, content: draft.value.content, ops, overlay: d.overlay()}});
      const json = await resp.json();
      if (!live()) return;
      if (!resp.ok) {
        missing = resp.status === 404;
        errors.value = {...errors.value, [field || '_']: json.errorMessage ?? resp.statusText};
        rev.value++;
        return;
      }
      const rest = {...errors.value};
      delete rest[field || '_'];
      errors.value = rest;
      if (tab.value === 'form' || yamlText.value === view.value.yaml) yamlText.value = json.view.yaml; // keep YAML being typed
      view.value = json.view;
      stepsShown.value = true;
      d.commit(json.content, changes || ops.length);
    } catch (err) {
      errors.value = {...errors.value, [field || '_']: String(err)};
      rev.value++;
    } finally {
      if (structural) stepsBusy.value = false;
    }
  });
}

async function loadStoredDraft() {
  const stored = d.restore();
  if (props.data.view) {
    if (stored && stored.content !== props.data.content) {
      stepsShown.value = false;
      await edit([], '', true); // steps wait for the draft's order
    }
    return;
  }
  if (!stored) {
    gone.value = true;
    return;
  }
  await loadDraftView();
}

// loadDraftView builds a draft-only node's form from the draft: a node the draft doesn't have is gone, a failed request
// can be retried
async function loadDraftView() {
  loadFailed.value = false;
  missing = false;
  await edit([]);
  gone.value = !view.value.kind && missing;
  loadFailed.value = !view.value.kind && !missing;
  const pill = props.page.querySelector<HTMLElement>('[data-pb-draft-kind]');
  if (pill && view.value.kind) {
    const custom = view.value.kind === 'custom'; // a node file's step is named and coloured by its kind, as the server's pill
    const base = custom ? view.value.node_file?.kind || 'node' : view.value.kind;
    pill.textContent = t[custom ? `kind_custom_${base}` : `kind_${base}`] + (view.value.engine ? ` · ${engineName(view.value.engine)}` : '');
    pill.classList.add(`pb-kind-${base}`);
    pill.classList.remove('tw-hidden');
  }
}

const showBar = computed(() => editable && (d.cs.total.value > 0 || d.opened.value !== null || d.bar !== null));
const pending = () => busy.value > 0 || typed.dirty.value || tab.value === 'yaml' && yamlText.value !== view.value.yaml || !storable.value && d.cs.total.value > 0;
const onBeforeUnload = (e: BeforeUnloadEvent) => {
  if (pending()) e.preventDefault();
};

// the header's Visual | Edit in YAML tabs belong to the page template; the form decides when a switch may happen
const tabs = Array.from(props.page.querySelectorAll<HTMLButtonElement>('[data-pb-view]'));
function showTab(name: 'form' | 'yaml') {
  tab.value = name;
  for (const b of tabs) {
    const on = b.getAttribute('data-pb-view') === name;
    b.classList.toggle('on', on);
    b.setAttribute('aria-selected', String(on));
    b.tabIndex = on ? 0 : -1;
  }
}
const switching = ref(false); // the YAML pane is read-only while its text is being applied
async function switchTab(name: 'form' | 'yaml') {
  if (name === tab.value || switching.value) return;
  if (name === 'form' && yamlText.value !== view.value.yaml) {
    switching.value = true;
    try {
      await edit([{op: 'replace_node', text: yamlText.value}], 'yaml');
    } finally {
      switching.value = false;
    }
    if (errors.value.yaml) return;
    yamlText.value = view.value.yaml;
  }
  if (name === 'yaml') { // the pane opens on the node as every edit before it left it, so it never undoes one
    switching.value = true; // the form is inert meanwhile, so no edit joins the queue after this wait
    try {
      await d.drain();
    } finally {
      switching.value = false;
    }
    yamlText.value = view.value.yaml;
  }
  showTab(name);
}
const onTabClick = (e: Event) => switchTab((e.currentTarget as HTMLElement).getAttribute('data-pb-view') as 'form' | 'yaml');
const closeMenus = () => openMenu.value = '';

// Test this node: the header's button sends the node with the changeset as it is once every queued edit has applied,
// as Propose does, then opens the page on the test; a refusal shows under the button
const testButton = props.page.querySelector<HTMLButtonElement>('[data-pb-test]');
const testError = props.page.querySelector<HTMLElement>('[data-pb-test-error]');
// Run up to here takes the header button's rules: off for the same reason, or as coming soon on a page without one
const testOff = testButton ? '' : props.page.querySelector('[data-pb-test-off]')?.getAttribute('data-pb-test-off') ?? t.coming_soon;
const upToOff = computed(() => testOff || (stepsShown.value ? '' : t.propose_wait));
const testBlocked = () => {
  if (stale.value) return t.stale;
  if (tab.value === 'yaml' && yamlText.value !== view.value.yaml) return t.propose_wait;
  return '';
};
async function startTest(kind: 'node' | 'upto', step: number) {
  const b = testButton!;
  if (b.disabled) return;
  b.disabled = true;
  testError!.textContent = '';
  try {
    const why = editable ? await readyFor(d.drain, testBlocked) : '';
    if (why) {
      testError!.textContent = why;
      return;
    }
    const drafts = editable ? Object.fromEntries(Object.entries(d.cs.files.value).map(([p, f]) => [p, {op: f.op, from: f.from, content: f.content}])) : {};
    const attr = (name: string) => b.getAttribute(`data-${name}`) ?? '';
    const resp = await POST(attr('pb-test'), {data: {
      ref_type: attr('ref-type'), ref: attr('ref'), commit: attr('commit'), file: attr('file'), node: attr('node'), run: Number(attr('run')), kind, step, drafts,
    }});
    const json = await resp.json();
    if (!resp.ok) {
      testError!.textContent = json.errorMessage ?? resp.statusText;
      return;
    }
    leavePage(json.url); // the changes stay for when the user comes back
  } catch (err) {
    testError!.textContent = String(err);
  } finally {
    b.disabled = false;
  }
}

const onTestClick = () => startTest('node', 0);
function runUpTo(step: number) {
  closeMenus();
  if (testButton && testError && !upToOff.value) startTest('upto', step);
}

onMounted(() => {
  if (testButton && testError) testButton.addEventListener('click', onTestClick);
  for (const b of tabs) b.addEventListener('click', onTabClick);
  window.addEventListener('beforeunload', onBeforeUnload);
  document.addEventListener('click', closeMenus);
  loadStoredDraft();
});
onBeforeUnmount(() => {
  testButton?.removeEventListener('click', onTestClick);
  for (const b of tabs) b.removeEventListener('click', onTabClick);
  window.removeEventListener('beforeunload', onBeforeUnload);
  document.removeEventListener('click', closeMenus);
});

function toggleMenu(name: string) {
  openMenu.value = openMenu.value === name ? '' : name;
}

// Runs after
function addNeed(id: string) {
  closeMenus();
  edit(() => [{op: 'set_needs', needs: [...new Set([...view.value.needs, id])]}], 'needs');
}
const removeNeed = (id: string) => edit(() => [{op: 'set_needs', needs: view.value.needs.filter((n) => n !== id)}], 'needs');

// Only if: each row reads an output of, or how ended, a direct need or a node further up, which joins Runs after
const statusOps = ['failed', 'succeeded', 'finished'];
const condSources = computed(() => {
  const outs = view.value.values.filter((v) => v.node).map((v) => ({key: `${v.node}.${v.output}`, node: v.node!, output: v.output!, label: `${v.node} › ${v.output}`}));
  const nodes = [...new Set(view.value.values.filter((v) => v.node).map((v) => v.node!).concat(view.value.needs))].map((n) => ({key: n, node: n, output: '', label: n}));
  return [...outs, ...nodes];
});
const rowKey = (r: CondRow) => r.output ? `${r.node}.${r.output}` : r.node;
// setRows changes the rows as they are when the edit is sent, joining the nodes they read to Runs after
function setRows(change: (rows: CondRow[]) => CondRow[]) {
  return edit(() => {
    const rows = change(view.value.if_rows.map((r) => ({...r})));
    const ops: Ops = [];
    const missing = [...new Set(rows.map((r) => r.node))].filter((n) => !view.value.needs.includes(n));
    if (missing.length) ops.push({op: 'set_needs', needs: [...view.value.needs, ...missing]});
    ops.push({op: 'set_if', rows});
    return ops;
  }, 'if');
}
function changeRow(i: number, patch: Partial<CondRow>) {
  return setRows((rows) => rows.map((r, j) => j === i ? {...r, ...patch} : r));
}
function changeSource(i: number, k: string) {
  const s = condSources.value.find((x) => x.key === k)!;
  setRows((rows) => rows.map((r, j) => {
    if (j !== i) return r;
    const wasStatus = statusOps.includes(r.op);
    const op = s.output ? (wasStatus ? 'equals' : r.op) : (wasStatus ? r.op : 'failed');
    return {node: s.node, output: s.output || undefined, op, value: s.output ? r.value ?? '' : undefined};
  }));
}
function addRow() {
  const s = condSources.value[0];
  if (!s) return;
  setRows((rows) => [...rows, s.output ? {node: s.node, output: s.output, op: 'equals', value: ''} : {node: s.node, op: 'failed'}]);
}
const removeRow = (i: number) => setRows((rows) => rows.filter((_, j) => j !== i));

// fields: inputs commit on change, so one edit per field change
function setInput(field: string, value: string, opField = field) {
  const need = insertedNeeds.get(field) ?? '';
  insertedNeeds.delete(field);
  return edit([value === '' ? {op: 'remove_field', field: opField} : {op: 'set_field', field: opField, value}], field, false, need);
}
function setTimeoutField(value: string) {
  const v = timeoutMinutes(value);
  if (v === null) {
    errors.value = {...errors.value, 'timeout-minutes': t.timeout_invalid};
    return;
  }
  return edit([v === '' ? {op: 'remove_field', field: 'timeout-minutes'} : {op: 'set_field', field: 'timeout-minutes', value: v}], 'timeout-minutes');
}

// Insert value: ${{ }} at the cursor of the field it belongs to; a node further up joins Runs after
function insertValue(field: string, v: Value) {
  closeMenus();
  const el = props.page.querySelector<HTMLInputElement | HTMLTextAreaElement>(`[data-field="${field}"]`);
  if (!el) return;
  const text = `\${{ ${v.expr} }}`;
  el.value = insertAt(el.value, el.selectionStart ?? el.value.length, el.selectionEnd ?? el.value.length, text);
  if (v.node && !v.direct) insertedNeeds.set(field, v.node);
  el.dispatchEvent(new Event('change'));
}
const directValues = computed(() => view.value.values.filter((v) => !v.node || v.direct));
const furtherValues = computed(() => view.value.values.filter((v) => v.node && !v.direct));

// steps
const steps = computed(() => view.value.job?.steps ?? []);
const stepLine = (s: Step) => s.uses ? `uses ${s.uses}${(s.with ?? []).filter((w) => w.set && !w.raw).map((w) => ` · ${w.name} ${w.value}`).join('')}` : `run: ${s.run}`;
const stepTitle = (s: Step, i: number) => s.name || s.id || s.uses || `${t.step} ${i + 1}`;
function stepMenu(i: number, action: string) {
  closeMenus();
  if (action === 'yaml') {
    switchTab('yaml');
    return;
  }
  if (busy.value) return; // indexes are only sure once the edits before have answered
  if (action === 'duplicate') edit([{op: 'duplicate_step', index: i}], `steps.${i}`, true);
  else if (action === 'disable') edit([{op: 'disable_step', index: i, disabled: !steps.value[i].disabled}], `steps.${i}`, true);
  else if (action === 'delete') edit([{op: 'remove_step', index: i}], `steps.${i}`, true);
}
function setStepField(i: number, field: string, value: string) {
  editingStep.value = '';
  const s = steps.value[i];
  const cur = field === 'name' ? s.name ?? '' : field === 'run' ? s.run ?? '' : field === 'uses' ? s.uses ?? '' : (s.with ?? []).find((w) => `with.${w.name}` === field)?.value ?? '';
  if (value === cur) return;
  const removable = field === 'name' || field.startsWith('with.');
  const need = insertedNeeds.get(`step${i}.${field}`) ?? '';
  insertedNeeds.delete(`step${i}.${field}`);
  return edit([value === '' && removable ? {op: 'remove_step_field', index: i, field} : {op: 'set_step_field', index: i, field, value}], `steps.${i}.${field}`, false, need);
}
async function startEditing(i: number, part: 'name' | 'body') {
  if (!editable) return;
  editingStep.value = `${i}.${part}`;
  await nextTick();
  props.page.querySelector<HTMLElement>(`[data-step-edit="${i}.${part}"]`)?.focus();
}
function moveStep(from: number, to: number) {
  if (busy.value || to < 0 || to >= steps.value.length || from === to) return;
  edit([{op: 'move_step', index: from, to}], `steps.${from}`, true);
}
function onDrop(to: number) {
  moveStep(dragFrom.value, to);
  dragFrom.value = -1;
}
function addStep() {
  const {name, body} = newStep.value;
  if (!body.trim()) return;
  const step = adding.value === 'run' ? {name, run: body} : {name, uses: body.trim()};
  edit(() => [{op: 'add_step', index: steps.value.length, step}], 'add_step', true);
  adding.value = '';
  newStep.value = {name: '', body: ''};
}

const readOnlyNote = computed(() => props.data.read_only ? format(t[`read_only_${props.data.read_only}`], props.data.read_only_why ?? '', props.data.read_only_run ?? 0) : '');
const callee = computed(() => view.value.workflow?.uses ?? '');
const calleeLink = computed(() => callee.value.startsWith('./') ? props.data.files_link + encodeURIComponent(callee.value.slice(2)) : '');
const fieldType = (i: Input) => i.type === 'boolean' ? 'bool' : i.type === 'choice' ? 'choice' : i.type === 'text' || i.type === 'outputs' ? 'text' : 'line';
const takesValues = (i: Input) => !i.literal && !i.dynamic && (i.type === 'text' || i.type === 'string'); // typed inputs take no ${{ }} from the picker

// an action step shows the inputs it sets and the ones the action requires; + Input adds a field for another one
const addedInputs = ref(new Set<string>());
const shownInputs = (i: number, s: Step) => (s.with ?? []).filter((w) => w.set || w.required || addedInputs.value.has(`${i}.${w.name}`));
const moreInputs = (i: number, s: Step) => (s.with ?? []).filter((w) => !shownInputs(i, s).includes(w));
async function addInput(i: number, name: string) {
  closeMenus();
  addedInputs.value = new Set([...addedInputs.value, `${i}.${name}`]);
  await nextTick();
  props.page.querySelector<HTMLElement>(`[data-field="step${i}.with.${name}"]`)?.focus();
}
// built-in kinds: Agent, Prompt, Approval and Tool cards
const builtin = computed(() => ['agent', 'prompt', 'approval', 'tool'].includes(view.value.kind));
// a node file's input shows its type and description by its name, so the field's placeholder is its default alone
const inputHint = (i: Input) => [i.type, i.required ? t.input_required : '', i.description ?? ''].filter(Boolean).map((x) => ` · ${x}`).join('');
// a node file's step sets who it runs as in its own card, as the mockup's Runs as card
// the server's Run as OK rows join that card, so the page has one Runs as card
const runsAsOKs = ref<HTMLElement | null>(null);
watch(runsAsOKs, (el) => {
  const card = props.page.querySelector<HTMLElement>('.pb-form-after .pb-runs-as');
  if (!el || !card) return;
  el.append(...card.querySelectorAll(':scope > .pb-card-b > .pb-row, :scope > .pb-card-b > form')); // the form above says the rest
  card.closest('.pb-form-after')!.classList.add('tw-hidden');
});
const cardInputs = computed(() => (view.value.inputs ?? []).filter((i) => !view.value.node_file || i.extra || !['runs-as', 'when-no-starter'].includes(i.name)));
const placeholder = (i: Input) => (view.value.node_file ? i.default : i.default || i.description) ?? '';
const {inp, val, valOr, raw} = nodeInputs(() => view.value.inputs ?? []);
const messages = (name: string) => [
  ...findingsFor(`.with.${name}`).map((f) => ({text: f.message, warning: f.warning})),
  ...(errors.value[`with.${name}`] ? [{text: errors.value[`with.${name}`], warning: false}] : []),
];
const runsAs = computed(() => Boolean(inp('when-no-starter')));
const setChoice = (name: string, value: string) => edit(() => choiceOps(inp(name), name, value), `with.${name}`);
const runsAsProps = computed(() => ({
  texts: t, editable, login: props.data.login, runsAs: valOr('runs-as'), runsAsRaw: raw('runs-as'), whenNoStarter: val('when-no-starter'),
  whenNoStarterRaw: raw('when-no-starter'), messages: {'runs-as': messages('runs-as'), 'when-no-starter': messages('when-no-starter')},
}));

// Propose changes: the draft as it is once every edit has applied is checked, shown and sent as one snapshot
const proposeBlocked = computed(() => {
  if (props.data.propose_off) return props.data.propose_off;
  if (stale.value) return t.stale;
  if (tab.value === 'yaml' && yamlText.value !== view.value.yaml) return t.propose_wait;
  return '';
});
</script>

<template>
  <div v-if="gone" class="pb-form"><div class="pb-warn">{{ t.node_gone }} <a :href="data.file_link">{{ t.back_to_file }}</a></div></div>
  <div v-else-if="!view.kind" class="pb-form">
    <div v-if="loadFailed" class="pb-warn" role="alert">{{ errors._ }} <button type="button" class="pb-addl" @click="loadDraftView">{{ t.retry }}</button></div>
  </div>
  <div v-else>
    <div v-if="draft.op === 'delete'" class="pb-warn">{{ t.file_deleted }}</div>
    <div v-else-if="d.renamedTo.value" class="pb-warn">{{ format(t.file_renamed, d.renamedTo.value) }}</div>
    <div v-if="tab === 'form'" class="pb-form" :key="rev" :inert="switching || frozen || locked || undefined">
      <div v-if="readOnlyNote" class="pb-ro" data-testid="read-only"><SvgIcon name="octicon-lock" :size="16"/><span class="pb-ro-msg"><b>{{ t.read_only }}</b>{{ readOnlyNote }}</span><a v-if="data.edit_at" class="pb-btn pb-bp" :href="data.edit_at">{{ data.edit_at_label }}</a></div>
      <div v-if="stale" class="pb-warn">{{ d.staleText.value ? format(t.stale_file, d.staleFile.value, d.staleText.value) : t.stale }} <button type="button" class="pb-addl" @click="d.reload">{{ t.stale_reload }}</button></div>
      <div v-if="errors._" class="pb-warn">{{ errors._ }}</div>
      <div v-if="looseFindings.length" class="pb-findings"><div v-for="f in looseFindings" :key="f.field + f.message" :class="f.warning ? 'pb-faint' : 'pb-err'">{{ f.field }}: {{ f.message }}</div></div>

      <div class="pb-card">
        <div class="pb-card-h">{{ t.runs_after }}</div>
        <div class="pb-card-b">
          <div class="pb-chips">
            <span v-for="n in view.needs" :key="n" class="pb-chip tw-font-mono">{{ n }}<button v-if="editable" type="button" class="pb-x" :aria-label="t.remove + ' ' + n" @click="removeNeed(n)">×</button></span>
            <span v-if="!view.needs.length" class="pb-faint">{{ t.runs_first }}</span>
            <span v-if="editable && view.may_need.length" class="pb-menu-wrap">
              <button type="button" class="pb-addl" @click.stop="toggleMenu('needs')">{{ t.add }}</button>
              <div v-if="openMenu === 'needs'" class="pb-dd pb-dd-left" @click.stop>
                <button v-for="n in view.may_need" :key="n" type="button" class="tw-font-mono" @click="addNeed(n)">{{ n }}</button>
              </div>
            </span>
          </div>
          <div v-for="f in findingsFor('.needs')" :key="f.message" class="pb-err">{{ f.message }}</div>
          <div v-if="errors.needs" class="pb-err">{{ errors.needs }}</div>
        </div>
      </div>

      <div class="pb-card">
        <div class="pb-card-h pb-row">
          {{ t.only_if }}<span class="tw-flex-1"/>
          <span class="pb-menu-wrap">
            <button type="button" class="pb-menu-btn" :aria-label="t.only_if" @click.stop="toggleMenu('if')">⋯</button>
            <div v-if="openMenu === 'if'" class="pb-dd" @click.stop>
              <button type="button" @click="closeMenus(); switchTab('yaml')">{{ t.edit_in_yaml }}</button>
              <button v-if="editable && view.if" type="button" class="pb-del" @click="closeMenus(); edit([{op: 'set_if', rows: []}], 'if')">{{ t.remove_condition }}</button>
            </div>
          </span>
        </div>
        <div class="pb-card-b">
          <template v-if="view.if_raw">
            <code class="pb-val">{{ view.if }}</code>
            <div class="pb-note">{{ t.cond_raw }}</div>
          </template>
          <template v-else>
            <div v-for="(r, i) in view.if_rows" :key="i" class="pb-cond">
              <select class="pb-in" :disabled="!editable" :value="rowKey(r)" @change="changeSource(i, ($event.target as HTMLSelectElement).value)">
                <option v-for="s in condSources" :key="s.key" :value="s.key">{{ s.label }}</option>
              </select>
              <template v-if="r.output">
                <select class="pb-in" :disabled="!editable" :value="r.op" @change="changeRow(i, {op: ($event.target as HTMLSelectElement).value})">
                  <option value="equals">{{ t.equals }}</option><option value="is_not">{{ t.is_not }}</option><option value="contains">{{ t.contains }}</option>
                </select>
                <input class="pb-in" :disabled="!editable" v-bind="typed.bind(`if.${i}.value`, r.value ?? '', (v) => changeRow(i, {value: v}))">
              </template>
              <template v-else>
                <select class="pb-in" :disabled="!editable" :value="r.op" @change="changeRow(i, {op: ($event.target as HTMLSelectElement).value})">
                  <option value="failed">{{ t.failed }}</option><option value="succeeded">{{ t.succeeded }}</option><option value="finished">{{ t.finished }}</option>
                </select>
                <span class="pb-faint pb-then">{{ t.then_this_runs }}</span>
              </template>
              <button v-if="editable" type="button" class="pb-x" :aria-label="t.remove_condition" @click="removeRow(i)">×</button>
            </div>
            <span v-if="!view.if_rows.length" class="pb-faint">{{ t.always }}</span>
            <button v-if="editable && condSources.length" type="button" class="pb-addl" @click="addRow">{{ t.add_condition }}</button>
          </template>
          <div v-for="f in findingsFor('.if')" :key="f.message" class="pb-err">{{ f.message }}</div>
          <div v-if="errors.if" class="pb-err">{{ errors.if }}</div>
        </div>
      </div>

      <template v-if="view.job">
        <div class="pb-card">
          <div class="pb-card-h">{{ t.job }}</div>
          <div class="pb-card-b">
            <div class="pb-g2">
              <div>
                <label class="pb-lbl" for="pb-f-runs-on">{{ t.runs_on }}</label>
                <code v-if="view.job.runs_on_raw" class="pb-val">{{ view.job.runs_on || '—' }}</code>
                <select v-else id="pb-f-runs-on" class="pb-in" :disabled="!editable" :value="view.job.runs_on" @change="setInput('runs-on', ($event.target as HTMLSelectElement).value)">
                  <option v-if="!view.job.labels.includes(view.job.runs_on)" :value="view.job.runs_on">{{ view.job.runs_on }}</option>
                  <option v-for="l in view.job.labels" :key="l" :value="l">{{ l }}</option>
                </select>
                <div v-if="jobTemplate" class="pb-note">
                  {{ t.fleet_runner_template }}: <a v-if="fleetTemplateLink(data.fleet, jobTemplate.name)" class="tw-font-mono" :href="fleetTemplateLink(data.fleet, jobTemplate.name)" :title="templateTitle">{{ jobTemplate.name }}</a><span v-else class="tw-font-mono" :title="templateTitle">{{ jobTemplate.name }}</span>
                </div>
                <div v-for="f in findingsFor('.runs-on')" :key="f.message" :class="f.warning ? 'pb-note' : 'pb-err'">
                  {{ f.message }}
                  <template v-if="runnerHint(f)">· <a v-if="runnerHint(f)!.href" :href="runnerHint(f)!.href">{{ runnerHint(f)!.text }}</a><span v-else>{{ runnerHint(f)!.text }}</span></template>
                </div>
                <div v-if="errors['runs-on']" class="pb-err">{{ errors['runs-on'] }}</div>
              </div>
              <div>
                <label class="pb-lbl" for="pb-f-timeout">{{ t.timeout }}</label>
                <input id="pb-f-timeout" class="pb-in" :disabled="!editable" :placeholder="t.timeout_default" v-bind="typed.bind('timeout-minutes', view.job.timeout ? `${view.job.timeout} min` : '', setTimeoutField)">
                <div v-for="f in findingsFor('.timeout-minutes')" :key="f.message" class="pb-err">{{ f.message }}</div>
                <div v-if="errors['timeout-minutes']" class="pb-err">{{ errors['timeout-minutes'] }}</div>
              </div>
            </div>
            <div v-if="view.extra_keys?.length" class="pb-note">{{ t.also_in_yaml.replace('%s', view.extra_keys.join(', ')) }}</div>
          </div>
        </div>
        <div class="pb-card">
          <div class="pb-card-h pb-row">{{ t.steps }}<span class="tw-flex-1"/><span v-if="editable" class="pb-card-hint">{{ t.drag_to_reorder }}</span></div>
          <div class="pb-card-b" :inert="stepsBusy || undefined">
            <div
              v-for="(s, i) in steps" :key="i" class="pb-step-row" :class="{'pb-step-off': s.disabled, 'pb-drop': dragFrom >= 0 && dragFrom !== i}"
              @dragover.prevent @drop.prevent="onDrop(i)"
            >
              <button
                v-if="editable" type="button" class="pb-grip" draggable="true" :aria-label="t.move_step"
                @dragstart="dragFrom = i" @dragend="dragFrom = -1"
                @keydown.alt.up.prevent="moveStep(i, i - 1)" @keydown.alt.down.prevent="moveStep(i, i + 1)"
              >
                ⋮⋮
              </button>
              <span v-else class="pb-grip">⋮⋮</span>
              <div class="pb-step-body">
                <input
                  v-if="editingStep === `${i}.name`" class="pb-in" :data-step-edit="`${i}.name`" :placeholder="stepTitle(s, i)"
                  v-bind="typed.bind(`step${i}.name`, s.name ?? '', (v) => setStepField(i, 'name', v))" @blur="editingStep = ''"
                >
                <b v-else :class="{'pb-editable': editable}" @click="startEditing(i, 'name')">{{ stepTitle(s, i) }}</b>
                <template v-if="editingStep === `${i}.body`">
                  <textarea
                    v-if="s.run !== undefined && !s.uses" class="pb-in tw-font-mono" :data-step-edit="`${i}.body`" 
                    v-bind="typed.bind(`step${i}.run`, s.run, (v) => setStepField(i, 'run', v))" @blur="editingStep = ''"
                  />
                  <input
                    v-else class="pb-in tw-font-mono" :data-step-edit="`${i}.body`" 
                    v-bind="typed.bind(`step${i}.uses`, s.uses ?? '', (v) => setStepField(i, 'uses', v))" @blur="editingStep = ''"
                  >
                </template>
                <small v-else class="tw-font-mono" :class="{'pb-editable': editable}" @click="startEditing(i, 'body')">{{ stepLine(s) }}</small>
                <div v-if="s.uses && shownInputs(i, s).length" class="pb-g2 pb-step-inputs">
                  <div v-for="(w, k) in shownInputs(i, s)" :key="w.name">
                    <div class="pb-row pb-lbl-row">
                      <label class="pb-lbl" :for="`pb-f-step${i}-${w.name}`" :title="w.description">
                        {{ w.name }}<span v-if="w.required" class="pb-faint"> *</span><span v-if="w.from_action && k === shownInputs(i, s).findIndex((x) => x.from_action)" class="pb-faint"> · {{ t.from_action }}</span>
                      </label>
                      <span class="tw-flex-1"/>
                      <PipelineInsertValue v-if="editable && !w.raw" :direct="directValues" :further="furtherValues" :label="t.insert_value" :adds="t.adds_to_runs_after" @pick="insertValue(`step${i}.with.${w.name}`, $event)"/>
                    </div>
                    <code v-if="w.raw" class="pb-val">{{ t.in_yaml }}</code>
                    <input
                      v-else :id="`pb-f-step${i}-${w.name}`" class="pb-in" :data-field="`step${i}.with.${w.name}`" :disabled="!editable" :placeholder="w.default"
                      v-bind="typed.bind(`step${i}.with.${w.name}`, w.value, (v) => setStepField(i, `with.${w.name}`, v))"
                    >
                  </div>
                </div>
                <span v-if="editable && s.uses && moreInputs(i, s).length" class="pb-menu-wrap">
                  <button type="button" class="pb-addl" @click.stop="toggleMenu(`inputs${i}`)">{{ t.add_input }}</button>
                  <div v-if="openMenu === `inputs${i}`" class="pb-dd pb-dd-left pb-dd-values" @click.stop>
                    <button v-for="w in moreInputs(i, s)" :key="w.name" type="button" :title="w.description" @click="addInput(i, w.name)">{{ w.name }}</button>
                  </div>
                </span>
                <div v-if="s.inputs_note" class="pb-note">{{ t[`inputs_${s.inputs_note}`] }}</div>
                <div v-for="f in findingsFor(`.steps[${i}].uses`)" :key="f.message" class="pb-err">{{ f.message }}</div>
                <div v-for="(msg, k) in errors" :key="k" v-show="String(k).startsWith(`steps.${i}`)" class="pb-err">{{ msg }}</div>
              </div>
              <button
                type="button" class="pb-tog" :class="{off: s.disabled}" role="switch" :aria-checked="!s.disabled" :disabled="!editable"
                :aria-label="s.disabled ? t.enable : t.disable" @click="stepMenu(i, 'disable')"
              />
              <span class="pb-menu-wrap">
                <button type="button" class="pb-menu-btn" :aria-label="t.step_menu" @click.stop="toggleMenu(`step${i}`)">⋯</button>
                <div v-if="openMenu === `step${i}`" class="pb-dd" @click.stop>
                  <button type="button" @click="stepMenu(i, 'yaml')">{{ t.edit_in_yaml }}</button>
                  <button type="button" :disabled="!editable" @click="stepMenu(i, 'duplicate')">{{ t.duplicate }}</button>
                  <button type="button" :disabled="!editable" @click="stepMenu(i, 'disable')">{{ s.disabled ? t.enable : t.disable }}</button>
                  <button type="button" :disabled="upToOff !== ''" :title="upToOff" @click="runUpTo(i)">{{ t.run_up_to_here }}</button>
                  <button type="button" class="pb-del" :disabled="!editable || steps.length < 2" @click="stepMenu(i, 'delete')">{{ t.delete }}</button>
                </div>
              </span>
            </div>
            <div v-if="adding" class="pb-step-row pb-step-new">
              <div class="pb-step-body">
                <input v-model="newStep.name" class="pb-in" :placeholder="t.step_name">
                <textarea v-if="adding === 'run'" v-model="newStep.body" class="pb-in tw-font-mono" :placeholder="t.step_run"/>
                <input v-else v-model="newStep.body" class="pb-in tw-font-mono" :placeholder="t.step_uses">
                <div class="pb-row"><span class="tw-flex-1"/><button type="button" class="pb-btn" @click="adding = ''">{{ t.cancel }}</button><button type="button" class="pb-btn on" @click="addStep">{{ t.add_step_ok }}</button></div>
              </div>
            </div>
            <span v-if="editable && !adding" class="pb-menu-wrap">
              <button type="button" class="pb-addl" @click.stop="toggleMenu('add_step')">{{ t.add_step }}</button>
              <div v-if="openMenu === 'add_step'" class="pb-dd pb-dd-left" @click.stop>
                <button type="button" @click="closeMenus(); adding = 'run'">{{ t.run_command }}</button>
                <button type="button" @click="closeMenus(); adding = 'uses'">{{ t.use_action }}</button>
              </div>
            </span>
            <div v-if="errors.add_step" class="pb-err">{{ errors.add_step }}</div>
          </div>
        </div>
      </template>

      <div v-if="view.workflow" class="pb-card">
        <div class="pb-card-h">{{ t.workflow }}</div>
        <div class="pb-card-b">
          <div>
            <label class="pb-lbl" for="pb-f-uses">{{ t.file }}</label>
            <select id="pb-f-uses" class="pb-in tw-font-mono" :disabled="!editable" :value="callee" @change="setInput('uses', ($event.target as HTMLSelectElement).value)">
              <option v-if="!view.workflow.files.includes(callee)" :value="callee">{{ callee }}</option>
              <option v-for="f in view.workflow.files" :key="f" :value="f">{{ f }}</option>
            </select>
            <div v-for="f in findingsFor('.uses')" :key="f.message" class="pb-err">{{ f.message }}</div>
            <div v-if="errors.uses" class="pb-err">{{ errors.uses }}</div>
          </div>
          <div v-if="view.workflow.inputs.length" class="pb-g2">
            <div v-for="i in view.workflow.inputs" :key="i.name">
              <div class="pb-row pb-lbl-row">
                <span class="pb-lbl">{{ i.name }} <span class="pb-faint">· {{ t.its_input }}</span></span><span class="tw-flex-1"/>
                <PipelineInsertValue v-if="editable && i.type !== 'boolean'" :direct="directValues" :further="furtherValues" :label="t.insert_value" :adds="t.adds_to_runs_after" @pick="insertValue(`with.${i.name}`, $event)"/>
              </div>
              <code v-if="i.raw" class="pb-val">{{ t.in_yaml }}</code>
              <select v-else-if="i.type === 'boolean'" class="pb-in" :disabled="!editable" :value="i.value || i.default" @change="setInput(`with.${i.name}`, ($event.target as HTMLSelectElement).value)">
                <option value="false">false</option><option value="true">true</option>
              </select>
              <input v-else class="pb-in" :data-field="`with.${i.name}`" :disabled="!editable" :placeholder="i.default" v-bind="typed.bind(`with.${i.name}`, i.value, (v) => setInput(`with.${i.name}`, v))">
              <div v-for="f in findingsFor(`.with.${i.name}`)" :key="f.message" class="pb-err">{{ f.message }}</div>
              <div v-if="errors[`with.${i.name}`]" class="pb-err">{{ errors[`with.${i.name}`] }}</div>
            </div>
          </div>
          <a v-if="calleeLink" class="pb-addl" :href="calleeLink">{{ t.open_file.replace('%s', callee.slice(2)) }}</a>
          <div v-if="view.extra_keys?.length" class="pb-note">{{ t.also_in_yaml.replace('%s', view.extra_keys.join(', ')) }}</div>
        </div>
      </div>

      <PipelineKindCards
        v-if="builtin" :kind="view.kind" :inputs="view.inputs ?? []" :fail-if-rows="view.fail_if_rows" :fail-if-raw="view.fail_if_raw" :extra-keys="view.extra_keys"
        :editable="editable" :not-branch="data.read_only === 'not_branch'" :texts="t" :tools="data.tools" :mcp="data.mcp" :output-types="data.output_types" :models="data.models" :org="data.org" :login="data.login"
        :direct="directValues" :further="furtherValues" :pending-renames="pendingRenames" :typed="typed" :edit="edit" :set-input="setInput" :messages="messages"
        @insert="insertValue"
      />

      <div v-if="view.inputs && !builtin" class="pb-card">
        <div v-if="view.node_file" class="pb-card-h pb-card-h-file">
          <span class="pb-card-k">{{ t.inputs }}</span><span>{{ view.node_file.title || view.node_file.path }}</span><span class="tw-flex-1"/>
          <a class="pb-addl" :href="data.node_file_link.replace('{path}', view.node_file.path)">{{ format(t.open_node_file, view.node_file.path) }}</a>
        </div>
        <div v-else class="pb-card-h">{{ t[`kind_${view.kind}`] ?? t.inputs }}</div>
        <div class="pb-card-b">
          <div v-if="view.node_file?.description" class="pb-note">{{ view.node_file.description }}</div>
          <div v-if="view.node_file?.problem" class="pb-err">{{ view.node_file.problem }}</div>
          <div v-for="i in cardInputs" :key="i.name">
            <div class="pb-row pb-lbl-row">
              <span class="pb-lbl">{{ i.name }}<span v-if="view.node_file && !i.extra" class="pb-faint">{{ inputHint(i) }}</span></span><span class="tw-flex-1"/>
              <PipelineInsertValue
                v-if="editable && takesValues(i)"
                :direct="directValues" :further="furtherValues" :label="t.insert_value" :adds="t.adds_to_runs_after" @pick="insertValue(`with.${i.name}`, $event)"
              />
            </div>
            <code v-if="i.raw" class="pb-val">{{ t.in_yaml }}</code>
            <select v-else-if="fieldType(i) === 'choice' || fieldType(i) === 'bool'" class="pb-in" :aria-label="i.name" :disabled="!editable" :value="i.value || i.default" @change="setInput(`with.${i.name}`, ($event.target as HTMLSelectElement).value)">
              <option v-if="!i.required" value=""/>
              <option v-for="c in (fieldType(i) === 'bool' ? ['true', 'false'] : i.choices)" :key="c" :value="c">{{ c }}</option>
              <optgroup v-if="i.name === 'engine' && listEngines.length" :label="t.engines_unchecked">
                <option v-for="e in listEngines" :key="e.name" disabled>{{ e.display }}</option>
              </optgroup>
            </select>
            <textarea v-else-if="fieldType(i) === 'text'" class="pb-in tw-font-mono" :aria-label="i.name" :data-field="`with.${i.name}`" :disabled="!editable" :placeholder="placeholder(i)" v-bind="typed.bind(`with.${i.name}`, i.value, (v) => setInput(`with.${i.name}`, v))"/>
            <input v-else class="pb-in" :aria-label="i.name" :data-field="`with.${i.name}`" :disabled="!editable" :placeholder="placeholder(i)" v-bind="typed.bind(`with.${i.name}`, i.value, (v) => setInput(`with.${i.name}`, v))">
            <div v-for="f in findingsFor(`.with.${i.name}`)" :key="f.message" :class="f.warning ? 'pb-note' : 'pb-err'">{{ f.message }}</div>
            <div v-if="errors[`with.${i.name}`]" class="pb-err">{{ errors[`with.${i.name}`] }}</div>
          </div>
          <div v-if="view.node_file?.kind" class="pb-note">
            <span v-if="view.node_file.outputs?.length">{{ t.node_file_returns }} <span v-for="o in view.node_file.outputs" :key="o" class="pb-var">{{ o }}</span>. </span>{{ view.node_file.kind === 'tool' ? t.node_file_shared_tool : t.node_file_shared }}
          </div>
          <div v-if="view.extra_keys?.length" class="pb-note">{{ t.also_in_yaml.replace('%s', view.extra_keys.join(', ')) }}</div>
        </div>
      </div>
      <div v-if="view.node_file && runsAs" class="pb-card">
        <div class="pb-card-h">{{ t.runs_as }}</div>
        <div class="pb-card-b">
          <div v-if="view.node_file.kind === 'agent'" class="pb-warn">{{ t.outsider_warning }}</div>
          <PipelineRunsAs v-bind="runsAsProps" @set="setChoice"/>
          <div ref="runsAsOKs" class="pb-runs-as-oks"/>
        </div>
      </div>
    </div>

    <div v-else class="pb-form">
      <textarea
        v-model="yamlText" class="pb-yaml pb-yaml-edit" spellcheck="false" :readonly="!editable || switching || frozen || locked || Boolean(view.yaml_error)"
        :aria-label="t.edit_in_yaml" :rows="Math.max(8, yamlText.split('\n').length + 1)"
      />
      <div v-if="view.yaml_error" class="pb-err">{{ view.yaml_error }}</div>
      <div v-if="errors.yaml" class="pb-err">{{ errors.yaml }}</div>
      <div class="pb-note">{{ t.yaml_note }}</div>
    </div>
  </div>
  <Teleport v-if="showBar" to="#pb-save-slot">
    <PipelineProposeBar :d="d" :file="data.file" :texts="t" :blocked="proposeBlocked" :node="view.id" :node-link="data.node_link" :files-link="data.files_link" @discard="d.reset"/>
  </Teleport>
</template>
