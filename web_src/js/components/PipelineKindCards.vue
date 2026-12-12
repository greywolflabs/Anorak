<script setup lang="ts">
import {computed, nextTick, onBeforeUnmount, onMounted, ref, watch} from 'vue';
import {GET, POST} from '../modules/fetch.ts';
import PipelineInsertValue from './PipelineInsertValue.vue';
import PipelineRunsAs from './PipelineRunsAs.vue';
import {budgetOptions, choiceOps, durationLabel, durationValue, fieldLabel, format, listItems, mcpConnectForm, mcpToolLabel, nodeInputs, outputRows, outputsText, removeOp, toolSwitchOps, usedValues} from './PipelineNodeEditor.utils.ts';
import {startMCPConnect} from '../features/mcp-connect.ts';
import {engineName} from '../features/agents/agent-profiles.ts';
import {parseValue, serverValue, type ModelGroup} from '../features/agents/model-choices.ts';
import {showErrorToast} from '../modules/toast.ts';
import {followRename} from './pipelineNodeFile.ts';
import type {TypedFields} from './pipelineNodeFile.ts';
import type {CondRow, EditFn, MCPConnectHint, MCPList, NodeInput, NodeMCP, NodeModels, NodeTool, NodeValue} from './PipelineNodeEditor.utils.ts';

// the cards of a built-in kind's fields: Agent or Prompt with Returns, Approval, Tool. A node page edits a step's with:,
// a node file page (file) its runs.with, which sets no Runs as or secrets: each step that uses it does
const props = defineProps<{
  kind: string; inputs: NodeInput[]; failIfRows?: CondRow[]; failIfRaw?: boolean; extraKeys?: string[]; file?: boolean;
  editable: boolean; notBranch?: boolean; texts: Record<string, string>; tools?: NodeTool[]; mcp?: NodeMCP; outputTypes?: string[]; models?: NodeModels; org?: string; login?: string;
  direct: NodeValue[]; further: NodeValue[]; pendingRenames: Map<string, string>;
  typed: TypedFields; edit: EditFn; setInput: (field: string, value: string) => Promise<void>; messages: (name: string) => {text: string; warning?: boolean}[];
}>();
const emit = defineEmits<{insert: [field: string, value: NodeValue]}>();
const t = props.texts;

const openMenu = ref('');
const closeMenus = () => openMenu.value = '';
const toggleMenu = (name: string) => openMenu.value = openMenu.value === name ? '' : name;
onMounted(() => document.addEventListener('click', closeMenus));
onBeforeUnmount(() => document.removeEventListener('click', closeMenus));

const {inp, val, valOr, raw} = nodeInputs(() => props.inputs);
const isModel = computed(() => props.kind === 'agent' || props.kind === 'prompt');

// MCP tools: each server's list is fetched once the Tool picker or the agent's + Tool menu opens; on entry only the server
// of the MCP tool the node names, for its fields
const mcpLists = ref<Record<string, MCPList>>({});
const mcpListed = computed(() => (props.mcp?.tools_link ? props.mcp.servers : []));
async function loadMCP(server: string) {
  const s = mcpListed.value.find((x) => x.name === server);
  if (!s || mcpLists.value[server]) return;
  if (s.problem) {
    mcpLists.value[server] = {error: s.problem};
    return;
  }
  mcpLists.value[server] = {loading: true};
  try {
    const resp = await POST(props.mcp!.tools_link + encodeURIComponent(server));
    const body = await resp.json();
    mcpLists.value[server] = resp.ok ? {tools: body.tools, error: body.error, connect: body.connect} : {error: body.errorMessage ?? resp.statusText};
  } catch (err) {
    mcpLists.value[server] = {error: String(err)};
  }
}
const loadAllMCP = () => {
  for (const s of mcpListed.value) loadMCP(s.name);
};
const isMCPName = (name: string) => name.includes('.');
const short = (text: string) => (text.length > 90 ? `${text.slice(0, 89)}…` : text);
const serverOf = (name: string) => name.slice(0, name.indexOf('.'));
const mcpLabel = (name: string, title?: string) => format(t.mcp_option, serverOf(name), mcpToolLabel(name, title));
const findMCPTool = (name: string) => mcpLists.value[serverOf(name)]?.tools?.find((x) => x.name === name);
const mcpTool = computed(() => (isMCPName(val('tool')) ? findMCPTool(val('tool')) : undefined));
const mcpError = computed(() => (isMCPName(val('tool')) ? mcpLists.value[serverOf(val('tool'))]?.error : undefined));
const mcpConnect = computed(() => (isMCPName(val('tool')) ? mcpLists.value[serverOf(val('tool'))]?.connect : undefined));
// connectMCP signs the viewer in to a server of their own; the provider brings them back to this page
const connecting = ref('');
async function connectMCP(h: MCPConnectHint) {
  connecting.value = h.server;
  try {
    const err = await startMCPConnect({...mcpConnectForm(h), return_to: window.location.pathname + window.location.search}, t.mcp_replace_header);
    if (err) showErrorToast(err);
  } finally {
    connecting.value = '';
  }
}
const mcpFields = computed<NodeInput[]>(() => (mcpTool.value?.fields ?? []).map((f) => {
  const e = props.inputs.find((i) => i.extra && i.name === f.name);
  return {...f, value: e?.value ?? '', set: e?.set, raw: e?.raw, tool_field: true};
}));
watch(() => [props.kind, val('tool')], ([kind, tool]) => {
  if (kind === 'tool' && isMCPName(tool)) loadMCP(serverOf(tool));
}, {immediate: true});

const extras = computed(() => props.inputs.filter((i) => i.extra && !mcpFields.value.some((f) => f.name === i.name)));
const toolFields = computed(() => [...props.inputs.filter((i) => i.tool_field), ...mcpFields.value]);
const runsAs = computed(() => Boolean(inp('when-no-starter')));
const fileValues = computed(() => props.direct.filter((v) => v.expr.startsWith('inputs.')).map((v) => v.expr).concat('github.sha'));
// setChoice writes a select's or toggle's value; its default removes the input, so a file only says what differs
const setChoice = (name: string, value: string) => props.edit(() => choiceOps(inp(name), name, value), `with.${name}`);
// toggle flips a boolean input as it is when the edit is sent, so two quick clicks cancel out
function toggle(name: string) {
  props.edit(() => {
    const i = inp(name)!;
    return choiceOps(i, name, (i.value || i.default) === 'true' ? 'false' : 'true');
  }, `with.${name}`);
}

// Engine, Model, Effort: choices from the hosts the viewer may sign in on; an engine change drops the old one's model
const engines = computed(() => inp('engine')?.choices ?? []);
const engineChoices = computed(() => props.models?.[val('engine')] ?? {models: [], efforts: []});
const engineModels = computed(() => engineChoices.value.models);
const efforts = computed(() => {
  const m = engineModels.value.find((x) => x.id === val('model')) ?? engineModels.value.find((x) => x.default);
  return m?.efforts.length ? m.efforts : engineChoices.value.efforts;
});
function setEngine(engine: string) {
  props.edit(() => [{op: 'set_field', field: 'with.engine', value: engine}, ...['model', 'effort', 'model-server', 'model-server-source'].filter((n) => inp(n)?.set).map(removeOp)], 'with.engine', false, '', 1);
}
// a model server's models, under its name; picking one sets model-server too, and its models take no effort
const serverGroups = computed(() => engineChoices.value.groups ?? []);
const serverPicked = computed(() => ({model: val('model'), server: val('model-server'), source: valOr('model-server-source')}));
const modelValue = computed(() => serverValue(serverPicked.value));
const groupLabel = (g: ModelGroup) => format(g.answers ? t.model_server_group : t.model_server_group_down, g.server, t[`model_server_${g.source}`] ?? g.source);
function setModel(value: string) {
  const picked = parseValue(value);
  props.edit(() => picked.server ? [
    {op: 'set_field', field: 'with.model', value: picked.model}, {op: 'set_field', field: 'with.model-server', value: picked.server},
    ...choiceOps(inp('model-server-source'), 'model-server-source', picked.source), ...(inp('effort')?.set ? [removeOp('effort')] : []),
  ] : [...choiceOps(inp('model'), 'model', picked.model), ...['model-server', 'model-server-source'].filter((n) => inp(n)?.set).map(removeOp)], 'with.model');
}

// Tools it may use
const agentTools = computed(() => listItems(val('tools')));
const toolChoices = computed(() => (inp('tools')?.choices ?? []).filter((c) => !agentTools.value.includes(c)));
const agentMCPOff = computed(() => props.mcp?.off && agentTools.value.some(isMCPName));
function openAgentTools() {
  toggleMenu('tools');
  if (openMenu.value === 'tools') loadAllMCP();
}
const toolComing = (name: string) => !inp('tools')?.choices?.includes(name) && Boolean(props.tools?.some((x) => x.name === name));
// setList changes a comma-separated input as it is when the edit is sent
function setList(name: string, change: (items: string[]) => string[]) {
  props.edit(() => {
    const items = change(listItems(val(name)));
    return [items.length ? {op: 'set_field', field: `with.${name}`, value: items.join(', ')} : removeOp(name)];
  }, `with.${name}`);
}
function addAgentTool(name: string) {
  closeMenus();
  setList('tools', (items) => items.includes(name) ? items : [...items, name]);
}

// Budget: max-turns and timeout as one change
const budget = computed(() => [valOr('max-turns'), valOr('timeout')] as [string, string]);
const budgetLabel = ([turns, timeout]: [string, string]) => t.budget_option.replace('%s', turns).replace('%s', durationLabel(timeout));
function setBudget(key: string) {
  const [turns, timeout] = key.split('|');
  props.edit(() => {
    const ops: Record<string, unknown>[] = [];
    for (const [name, value] of [['max-turns', turns], ['timeout', timeout]]) {
      const i = inp(name);
      if (value === i?.default) {
        if (i.set) ops.push(removeOp(name));
      } else if (value !== i?.value) {
        ops.push({op: 'set_field', field: `with.${name}`, value});
      }
    }
    return ops;
  }, 'with.max-turns', false, '', 1);
}

// Runs as: the person who started it; when no one did, the viewer, the node's named person, or fail
const runsAsProps = computed(() => ({
  texts: t, editable: props.editable, login: props.login, runsAs: valOr('runs-as'), runsAsRaw: raw('runs-as'), whenNoStarter: val('when-no-starter'),
  whenNoStarterRaw: raw('when-no-starter'), messages: {'runs-as': props.messages('runs-as'), 'when-no-starter': props.messages('when-no-starter')},
}));

// Returns and Fail the node if
const outputTypes = computed(() => props.outputTypes ?? []);
const returns = computed(() => outputRows(val('outputs')));
const newOutput = ref(false);
function setOutputs(change: (rows: [string, string][]) => [string, string][]) {
  return props.edit(() => {
    const text = outputsText(change(outputRows(val('outputs')).rows.map(([n, ty]) => [n, ty])));
    return [text ? {op: 'set_field', field: 'with.outputs', value: text} : removeOp('outputs')];
  }, 'with.outputs');
}
// setOutput sets the name (0) or type (1) of the row named name, found when the edit is sent, so an earlier removal
// can't shift it onto another row; a rename still queued is followed, falling back to the name if it was refused
function setOutput(name: string, part: 0 | 1, value: string) {
  const renames = props.pendingRenames;
  const target = followRename(renames, name);
  if (part === 0) renames.set(target, value);
  const done = setOutputs((rows) => {
    const at = rows.some((r) => r[0] === target) ? target : name;
    return rows.map((r) => r[0] === at ? (part === 0 ? [value, r[1]] : [r[0], value]) : r);
  });
  if (part === 0) {
    done.finally(() => {
      if (renames.get(target) === value) renames.delete(target);
    });
  }
  return done;
}
function addOutput(name: string, type: string) {
  newOutput.value = false;
  return name.trim() ? setOutputs((rows) => [...rows, [name.trim(), type]]) : undefined;
}
const failRows = computed(() => props.failIfRows ?? []);
const outputNames = computed(() => returns.value.rows.map(([n]) => n));
const isBoolean = (output?: string) => returns.value.rows.some(([n, ty]) => n === output && ty === 'boolean');
// setFailIf patches the row as it is when the edit is sent; null removes it. A boolean output compares with true or false.
function setFailIf(patch: Partial<CondRow> | null) {
  return props.edit(() => {
    const cur = props.failIfRows?.[0] ?? {node: '', output: outputNames.value[0], op: 'equals', value: ''};
    const row = {...cur, ...patch};
    if (isBoolean(row.output) && row.value !== 'true' && row.value !== 'false') row.value = 'true';
    return [{op: 'set_fail_if', rows: patch ? [row] : []}];
  }, 'with.fail-if');
}

// Approval: approvers from the user search and the org's teams, or typed as org/team
const approvers = computed(() => listItems(val('approvers')));
const approverQuery = ref('');
const approverHits = ref<string[]>([]);
let searchTimer: ReturnType<typeof setTimeout> | undefined;
function searchApprovers() {
  clearTimeout(searchTimer);
  const q = approverQuery.value.trim();
  if (!q) {
    approverHits.value = [];
    return;
  }
  searchTimer = setTimeout(async () => {
    const {appSubUrl} = window.config;
    const found: string[] = [];
    try {
      const users = await (await GET(`${appSubUrl}/user/search_candidates?q=${encodeURIComponent(q)}`)).json();
      found.push(...(users.data ?? []).map((u: {login: string}) => u.login));
      if (props.org) {
        const resp = await GET(`${appSubUrl}/org/${encodeURIComponent(props.org)}/teams/-/search?q=${encodeURIComponent(q)}`);
        if (resp.ok) found.push(...((await resp.json()).data ?? []).map((tm: {name: string}) => `${props.org}/${tm.name}`));
      }
    } catch {} // the typed name can still be added
    if (approverQuery.value.trim() === q) approverHits.value = found.filter((x) => !approvers.value.includes(x));
  }, 200);
}
function addApprover(name: string) {
  closeMenus();
  approverQuery.value = '';
  approverHits.value = [];
  const n = name.trim().replace(/^@/, '');
  if (n) setList('approvers', (items) => items.includes(n) ? items : [...items, n]);
}
const approverSearch = ref<HTMLInputElement | null>(null);
async function openApprovers() {
  toggleMenu('approvers');
  await nextTick();
  approverSearch.value?.focus();
}
const setDuration = (name: string, value: string) => props.setInput(`with.${name}`, durationValue(value));

// Tool: picking another tool drops the old one's fields in the same change
const tools = computed(() => props.tools ?? []);
const knownTool = (name: string) => tools.value.some((x) => x.name === name) || Boolean(findMCPTool(name));
function setTool(name: string) {
  props.edit(() => toolSwitchOps(props.inputs, val('tool'), name), 'with.tool', false, '', 1);
}
const takesInsert = (i: NodeInput) => !i.raw && i.type !== 'boolean' && i.type !== 'choice';
</script>

<template>
  <div class="pb-card">
    <div class="pb-card-h">{{ t[`kind_${kind}`] }}</div>
    <div class="pb-card-b">
      <template v-if="isModel">
        <div class="pb-g3">
          <div>
            <label class="pb-lbl" for="pb-f-engine">{{ t.engine }}</label>
            <code v-if="raw('engine')" class="pb-val">{{ t.in_yaml }}</code>
            <select v-else id="pb-f-engine" class="pb-in" :disabled="!editable" :value="val('engine')" @change="setEngine(($event.target as HTMLSelectElement).value)">
              <option v-if="!engines.includes(val('engine'))" :value="val('engine')">{{ val('engine') }}</option>
              <option v-for="e in engines" :key="e" :value="e">{{ engineName(e) }}</option>
            </select>
          </div>
          <div>
            <label class="pb-lbl" for="pb-f-model">{{ t.model }}</label>
            <code v-if="raw('model', 'model-server', 'model-server-source')" class="pb-val">{{ t.in_yaml }}</code>
            <select v-else id="pb-f-model" class="pb-in" :disabled="!editable" :value="modelValue" @change="setModel(($event.target as HTMLSelectElement).value)">
              <option value="">{{ t.default }}</option>
              <option v-if="val('model') && !val('model-server') && !engineModels.some((m) => m.id === val('model'))" :value="val('model')">{{ val('model') }}</option>
              <option v-if="val('model-server') && !serverGroups.some((g) => g.server === val('model-server') && g.source === serverPicked.source && g.models.some((m) => m.id === val('model')))" :value="modelValue">
                {{ val('model') }} · {{ val('model-server') }}
              </option>
              <option v-for="m in engineModels" :key="m.id" :value="m.id">{{ m.name }}</option>
              <optgroup v-for="g in serverGroups" :key="`${g.source}:${g.server}`" :label="groupLabel(g)">
                <option v-for="m in g.models" :key="m.id" :value="serverValue({model: m.id, server: g.server, source: g.source})" :disabled="!g.answers">{{ m.name }}</option>
              </optgroup>
            </select>
          </div>
          <div>
            <label class="pb-lbl" for="pb-f-effort">{{ t.effort }}</label>
            <code v-if="raw('effort')" class="pb-val">{{ t.in_yaml }}</code>
            <select v-else id="pb-f-effort" class="pb-in" :disabled="!editable || Boolean(val('model-server'))" :value="val('effort')" @change="setChoice('effort', ($event.target as HTMLSelectElement).value)">
              <option value="">{{ t.default }}</option>
              <option v-if="val('effort') && !efforts.includes(val('effort'))" :value="val('effort')">{{ val('effort') }}</option>
              <option v-for="e in efforts" :key="e" :value="e">{{ e }}</option>
            </select>
          </div>
        </div>
        <div v-for="m in [...messages('engine'), ...messages('model'), ...messages('effort')]" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
        <div>
          <div class="pb-row pb-lbl-row">
            <label class="pb-lbl" for="pb-f-prompt">{{ t.prompt }}</label><span class="tw-flex-1"/>
            <PipelineInsertValue v-if="editable && !inp('prompt')?.raw" :direct="direct" :further="further" :label="t.insert_value" :adds="t.adds_to_runs_after" @pick="emit('insert', 'with.prompt', $event)"/>
          </div>
          <code v-if="inp('prompt')?.raw" class="pb-val">{{ t.in_yaml }}</code>
          <textarea v-else id="pb-f-prompt" class="pb-in tw-font-mono" :class="{'pb-prompt-file': file}" data-field="with.prompt" :disabled="!editable" v-bind="typed.bind('with.prompt', val('prompt'), (v) => setInput('with.prompt', v))"/>
          <div v-if="file" class="pb-note pb-values-used">{{ t.node_file_values }} <span v-for="u in fileValues" :key="u" class="pb-var">{{ u }}</span></div>
          <div v-else-if="usedValues(val('prompt')).length" class="pb-note pb-values-used">{{ t.values_used }} <span v-for="u in usedValues(val('prompt'))" :key="u" class="pb-var">{{ u }}</span></div>
          <div v-for="m in messages('prompt')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
        </div>
        <div v-if="kind === 'prompt'" class="pb-g2">
          <div>
            <label class="pb-lbl" for="pb-f-prompt-timeout">{{ t.timeout }}</label>
            <code v-if="raw('timeout')" class="pb-val">{{ t.in_yaml }}</code>
            <input v-else id="pb-f-prompt-timeout" class="pb-in" :disabled="!editable" :placeholder="durationLabel(inp('timeout')?.default ?? '')" v-bind="typed.bind('with.timeout', durationLabel(val('timeout')), (v) => setDuration('timeout', v))">
            <div v-for="m in messages('timeout')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
          </div>
        </div>
        <div v-if="kind === 'prompt' && inp('chat')">
          <code v-if="raw('chat')" class="pb-val">{{ t.in_yaml }}</code>
          <div v-else class="pb-row">
            <button
              type="button" class="pb-tog" :class="{off: valOr('chat') !== 'true'}" role="switch" :aria-checked="valOr('chat') === 'true'"
              :disabled="!editable" :aria-label="t.show_as_chat" @click="toggle('chat')"
            />
            <span>{{ t.show_as_chat }}</span>
          </div>
          <div class="pb-note">{{ t.show_as_chat_note }}</div>
          <div v-for="m in messages('chat')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
        </div>
        <template v-if="kind === 'agent'">
          <div>
            <div class="pb-lbl">{{ t.tools_may_use }}</div>
            <code v-if="raw('tools')" class="pb-val">{{ t.in_yaml }}</code>
            <div v-else class="pb-chips">
              <span v-for="n in agentTools" :key="n" class="pb-chip tw-font-mono">{{ n }}<span v-if="toolComing(n)" class="pb-faint">· {{ t.tool_coming }}</span><button v-if="editable" type="button" class="pb-x" :aria-label="t.remove + ' ' + n" @click="setList('tools', (items) => items.filter((x) => x !== n))">×</button></span>
              <span v-if="editable && (toolChoices.length || mcpListed.length)" class="pb-menu-wrap">
                <button type="button" class="pb-addl" @click.stop="openAgentTools">{{ t.add_tool }}</button>
                <div v-if="openMenu === 'tools'" class="pb-dd pb-dd-left" :class="{'pb-dd-values': mcpListed.length}" @click.stop>
                  <button v-for="c in toolChoices" :key="c" type="button" class="tw-font-mono" @click="addAgentTool(c)">{{ c }}</button>
                  <template v-for="s in mcpListed" :key="s.name">
                    <div class="pb-dd-h">{{ format(t.mcp_group, s.name) }}</div>
                    <button v-if="!mcpLists[s.name] || mcpLists[s.name].loading" type="button" disabled>{{ format(t.mcp_loading, s.name) }}</button>
                    <button v-else-if="mcpLists[s.name].connect" type="button" :title="mcpLists[s.name].error" @click="connectMCP(mcpLists[s.name].connect!)">{{ format(t.mcp_connect, s.name) }}</button>
                    <button v-else-if="mcpLists[s.name].error" type="button" disabled :title="mcpLists[s.name].error">{{ short(mcpLists[s.name].error!) }}</button>
                    <button v-else-if="!mcpLists[s.name].tools!.length" type="button" disabled>{{ format(t.mcp_no_tools, s.name) }}</button>
                    <button
                      v-for="x in mcpLists[s.name].tools?.filter((tl) => !agentTools.includes(tl.name))" :key="x.name" type="button" class="tw-font-mono"
                      :disabled="Boolean(x.problem)" :title="x.problem || x.description" @click="addAgentTool(x.name)"
                    >{{ x.name }}</button>
                  </template>
                </div>
              </span>
            </div>
            <div v-if="agentMCPOff" class="pb-note">{{ t[`mcp_off_${mcp!.off}`] }}</div>
            <div v-for="m in messages('tools')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
          </div>
          <div class="pb-g2">
            <div>
              <label class="pb-lbl" for="pb-f-budget">{{ t.budget }}</label>
              <code v-if="raw('max-turns', 'timeout')" class="pb-val">{{ t.in_yaml }}</code>
              <select v-else id="pb-f-budget" class="pb-in" :disabled="!editable" :value="budget.join('|')" @change="setBudget(($event.target as HTMLSelectElement).value)">
                <option v-for="b in budgetOptions(...budget)" :key="b.join('|')" :value="b.join('|')">{{ budgetLabel(b) }}</option>
              </select>
              <div v-for="m in [...messages('max-turns'), ...messages('timeout')]" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
            </div>
            <div v-if="!file">
              <label class="pb-lbl" for="pb-f-secrets">{{ t.secrets }}</label>
              <code v-if="raw('secrets')" class="pb-val">{{ t.in_yaml }}</code>
              <select v-else id="pb-f-secrets" class="pb-in" :disabled="!editable" :value="val('secrets')" @change="setChoice('secrets', ($event.target as HTMLSelectElement).value)">
                <option value="">{{ t.secrets_none }}</option>
                <option v-if="val('secrets')" :value="val('secrets')">{{ val('secrets') }}</option>
                <option disabled :title="t.coming_soon">{{ t.secrets_pick }}</option>
              </select>
              <div v-for="m in messages('secrets')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
            </div>
          </div>
          <div v-if="!file" class="pb-warn">{{ t.outsider_warning }}</div>
        </template>
      </template>

      <template v-if="kind === 'approval'">
        <div>
          <div class="pb-lbl">{{ t.who_can_approve }}</div>
          <code v-if="inp('approvers')?.raw" class="pb-val">{{ t.in_yaml }}</code>
          <div v-else class="pb-chips">
            <span v-for="a in approvers" :key="a" class="pb-chip">{{ a }}<button v-if="editable" type="button" class="pb-x" :aria-label="t.remove + ' ' + a" @click="setList('approvers', (items) => items.filter((x) => x !== a))">×</button></span>
            <span v-if="editable" class="pb-menu-wrap">
              <button type="button" class="pb-addl" @click.stop="openApprovers">{{ t.add_approver }}</button>
              <div v-if="openMenu === 'approvers'" class="pb-dd pb-dd-left pb-dd-values" @click.stop>
                <input ref="approverSearch" v-model="approverQuery" class="pb-in" data-field="approver-search" :placeholder="t.approver_search" :aria-label="t.add_approver" @input="searchApprovers" @keydown.enter.prevent="addApprover(approverQuery)">
                <button v-for="h in approverHits" :key="h" type="button" @click="addApprover(h)">{{ h }}</button>
              </div>
            </span>
          </div>
          <div v-for="m in messages('approvers')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
        </div>
        <div class="pb-g2">
          <div>
            <label class="pb-lbl" for="pb-f-timeout">{{ t.give_up_after }}</label>
            <code v-if="raw('timeout')" class="pb-val">{{ t.in_yaml }}</code>
            <input v-else id="pb-f-timeout" class="pb-in" :disabled="!editable" :placeholder="durationLabel(inp('timeout')?.default ?? '')" v-bind="typed.bind('with.timeout', durationLabel(val('timeout')), (v) => setDuration('timeout', v))">
            <div v-for="m in messages('timeout')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
          </div>
          <div>
            <label class="pb-lbl" for="pb-f-then">{{ t.then }}</label>
            <code v-if="raw('then')" class="pb-val">{{ t.in_yaml }}</code>
            <select v-else id="pb-f-then" class="pb-in" :disabled="!editable" :value="valOr('then')" @change="setChoice('then', ($event.target as HTMLSelectElement).value)">
              <option v-if="!['fail', 'skip'].includes(valOr('then'))" :value="valOr('then')">{{ valOr('then') }}</option>
              <option value="fail">{{ t.then_fail }}</option><option value="skip">{{ t.then_skip }}</option>
            </select>
            <div v-for="m in messages('then')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
          </div>
        </div>
        <div>
          <div class="pb-row pb-lbl-row">
            <label class="pb-lbl" for="pb-f-message">{{ t.message }}</label><span class="tw-flex-1"/>
            <PipelineInsertValue v-if="editable && !inp('message')?.raw" :direct="direct" :further="further" :label="t.insert_value" :adds="t.adds_to_runs_after" @pick="emit('insert', 'with.message', $event)"/>
          </div>
          <code v-if="inp('message')?.raw" class="pb-val">{{ t.in_yaml }}</code>
          <input v-else id="pb-f-message" class="pb-in" data-field="with.message" :disabled="!editable" v-bind="typed.bind('with.message', val('message'), (v) => setInput('with.message', v))">
          <div v-for="m in messages('message')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
        </div>
        <code v-if="raw('starter-may-approve')" class="pb-val">{{ t.in_yaml }}</code>
        <div v-else class="pb-row">
          <button
            type="button" class="pb-tog" :class="{off: valOr('starter-may-approve') !== 'true'}" role="switch" :aria-checked="valOr('starter-may-approve') === 'true'"
            :disabled="!editable" :aria-label="t.starter_may_approve" @click="toggle('starter-may-approve')"
          />
          <span>{{ t.starter_may_approve }}</span>
        </div>
        <div v-for="m in messages('starter-may-approve')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
      </template>

      <template v-if="kind === 'tool'">
        <div>
          <label class="pb-lbl" for="pb-f-tool">{{ t.tool }}</label>
          <code v-if="raw('tool')" class="pb-val">{{ t.in_yaml }}</code>
          <select v-else id="pb-f-tool" class="pb-in" :disabled="!editable" :value="val('tool')" @focus="loadAllMCP" @mousedown="loadAllMCP" @change="setTool(($event.target as HTMLSelectElement).value)">
            <option v-if="!val('tool')" value="" disabled>{{ t.tool_pick }}</option>
            <option v-else-if="!knownTool(val('tool'))" :value="val('tool')">{{ isMCPName(val('tool')) ? mcpLabel(val('tool')) : val('tool') }}</option>
            <option v-for="x in tools" :key="x.name" :value="x.name" :disabled="!x.implemented">{{ t.tool_option.replace('%s', x.title) }}{{ x.implemented ? '' : ` · ${t.tool_coming}` }}</option>
            <optgroup v-for="s in mcpListed" :key="s.name" :label="format(t.mcp_group, s.name)">
              <option v-if="!mcpLists[s.name] || mcpLists[s.name].loading" disabled>{{ format(t.mcp_loading, s.name) }}</option>
              <option v-else-if="mcpLists[s.name].error" disabled :title="mcpLists[s.name].error">{{ format(t.mcp_error, s.name, short(mcpLists[s.name].error!)) }}</option>
              <option v-else-if="!mcpLists[s.name].tools!.length" disabled>{{ format(t.mcp_no_tools, s.name) }}</option>
              <option v-for="x in mcpLists[s.name].tools ?? []" :key="x.name" :value="x.name" :disabled="Boolean(x.problem)" :title="x.problem || x.description">{{ mcpLabel(x.name, x.title) }}</option>
            </optgroup>
          </select>
          <div v-if="mcpTool?.problem" class="pb-err">{{ mcpTool.problem }}</div>
          <div v-if="mcpConnect" class="pb-warn pb-mcp-connect">
            <span>{{ mcpError }}</span>
            <button type="button" class="pb-btn pb-bp" :class="{'is-loading': connecting === mcpConnect.server}" :disabled="connecting !== ''" @click="connectMCP(mcpConnect)">{{ format(t.mcp_connect, mcpConnect.server) }}</button>
          </div>
          <div v-else-if="mcpError" class="pb-err">{{ format(t.mcp_error, serverOf(val('tool')), mcpError) }}</div>
          <div v-else-if="isMCPName(val('tool')) && mcp?.off" class="pb-note">{{ t[`mcp_off_${mcp.off}`] }}</div>
          <div v-if="mcpTool?.description" class="pb-note">{{ mcpTool.description }}</div>
          <div v-if="mcpTool" class="pb-note">
            <template v-if="mcpTool.outputs">{{ t.mcp_returns }} <span v-for="o in mcpTool.outputs" :key="o" class="pb-var">{{ o }}</span></template>
            <template v-else>{{ t.mcp_returns_unknown }}</template>
          </div>
          <div v-for="m in messages('tool')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
        </div>
      </template>

      <div v-for="i in [...toolFields, ...extras]" :key="i.name">
        <div class="pb-row pb-lbl-row">
          <label class="pb-lbl" :for="`pb-f-w-${i.name}`" :title="i.description">{{ i.tool_field ? fieldLabel(i.name) : i.name }}<span v-if="i.required" class="pb-faint"> *</span></label><span class="tw-flex-1"/>
          <PipelineInsertValue v-if="editable && takesInsert(i)" :direct="direct" :further="further" :label="t.insert_value" :adds="t.adds_to_runs_after" @pick="emit('insert', `with.${i.name}`, $event)"/>
        </div>
        <code v-if="i.raw" class="pb-val">{{ t.in_yaml }}</code>
        <select v-else-if="i.type === 'boolean' || i.type === 'choice'" :id="`pb-f-w-${i.name}`" class="pb-in" :disabled="!editable" :value="i.value" @change="setInput(`with.${i.name}`, ($event.target as HTMLSelectElement).value)">
          <option v-if="!i.required || !i.value" value=""/>
          <option v-if="i.value && !(i.type === 'boolean' ? ['true', 'false'] : i.choices ?? []).includes(i.value)" :value="i.value">{{ i.value }}</option>
          <option v-for="c in (i.type === 'boolean' ? ['true', 'false'] : i.choices)" :key="c" :value="c">{{ c }}</option>
        </select>
        <textarea v-else-if="i.type === 'text'" :id="`pb-f-w-${i.name}`" class="pb-in tw-font-mono" :data-field="`with.${i.name}`" :disabled="!editable" :placeholder="i.description" v-bind="typed.bind(`with.${i.name}`, i.value, (v) => setInput(`with.${i.name}`, v))"/>
        <input v-else :id="`pb-f-w-${i.name}`" class="pb-in" :data-field="`with.${i.name}`" :disabled="!editable" :placeholder="i.description" v-bind="typed.bind(`with.${i.name}`, i.value, (v) => setInput(`with.${i.name}`, v))">
        <div v-for="m in messages(i.name)" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
      </div>
      <div v-if="kind === 'tool'" class="pb-note">{{ file ? `${t.tool_fields_note} ${t.node_file_values}` : t.tool_fields_note }}<template v-if="file"> <span v-for="u in fileValues" :key="u" class="pb-var">{{ u }}</span></template></div>

      <div v-if="file" class="pb-note">{{ t.node_file_per_use }}</div>
      <PipelineRunsAs v-else-if="runsAs" v-bind="runsAsProps" @set="setChoice"/>
      <div v-if="extraKeys?.length" class="pb-note">{{ t.also_in_yaml.replace('%s', extraKeys.join(', ')) }}</div>
    </div>
  </div>

  <div v-if="isModel" class="pb-card">
    <div class="pb-card-h pb-row">{{ t.returns }}<span class="tw-flex-1"/><span class="pb-card-hint">{{ t.returns_hint }}</span></div>
    <div class="pb-card-b">
      <template v-if="returns.ok && !inp('outputs')?.raw">
        <div v-if="!returns.rows.length && !newOutput" class="pb-row pb-faint" data-test="returns-default">
          <span class="tw-font-mono">summary</span><span>· text</span><span class="tw-flex-1"/><span>{{ t.returns_default }}</span>
        </div>
        <div v-for="([name, type], k) in returns.rows" :key="k" class="pb-g2">
          <input class="pb-in tw-font-mono" :disabled="!editable" :aria-label="t.output_name" v-bind="typed.bind(`output.${name}`, name, (v) => setOutput(name, 0, v.trim()))">
          <select class="pb-in" :disabled="!editable" :value="type" :aria-label="`${name} type`" @change="setOutput(name, 1, ($event.target as HTMLSelectElement).value)">
            <option v-if="!outputTypes.includes(type)" :value="type">{{ type }}</option>
            <option v-for="ot in outputTypes" :key="ot" :value="ot">{{ ot }}</option>
          </select>
        </div>
        <div v-if="newOutput" class="pb-g2">
          <input class="pb-in tw-font-mono" data-field="new-output" :aria-label="t.output_name" v-bind="typed.bind('new-output', '', (v) => addOutput(v, 'text'))">
          <select class="pb-in" disabled><option>text</option></select>
        </div>
        <button v-if="editable && !newOutput" type="button" class="pb-addl" @click="newOutput = true">{{ t.add_value }}</button>
        <div v-else-if="!editable && notBranch" class="pb-note">{{ t.returns_on_branch }}</div>
      </template>
      <textarea v-else class="pb-in tw-font-mono" :disabled="!editable || inp('outputs')?.raw" :aria-label="t.returns" v-bind="typed.bind('with.outputs', val('outputs'), (v) => setInput('with.outputs', v))"/>
      <div v-for="m in messages('outputs')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
      <div v-if="failIfRaw">
        <div class="pb-lbl">{{ t.fail_if }}</div>
        <code class="pb-val">{{ val('fail-if') }}</code>
        <div class="pb-note">{{ t.cond_raw }}</div>
      </div>
      <div v-else-if="failRows.length">
        <div class="pb-lbl">{{ t.fail_if }}</div>
        <div v-for="(r, k) in failRows" :key="k" class="pb-cond">
          <select class="pb-in" :disabled="!editable" :value="r.output" :aria-label="t.fail_if" @change="setFailIf({output: ($event.target as HTMLSelectElement).value})">
            <option v-if="!outputNames.includes(r.output!)" :value="r.output">{{ r.output }}</option>
            <option v-for="o in outputNames" :key="o" :value="o">{{ o }}</option>
          </select>
          <select class="pb-in" :disabled="!editable" :value="r.op" @change="setFailIf({op: ($event.target as HTMLSelectElement).value})">
            <option value="equals">{{ t.equals }}</option><option value="is_not">{{ t.is_not }}</option>
          </select>
          <select v-if="isBoolean(r.output)" class="pb-in" :disabled="!editable" :value="r.value" @change="setFailIf({value: ($event.target as HTMLSelectElement).value})">
            <option value="true">true</option><option value="false">false</option>
          </select>
          <input v-else class="pb-in" :disabled="!editable" v-bind="typed.bind('fail-if.value', r.value ?? '', (v) => setFailIf({value: v}))">
          <button v-if="editable" type="button" class="pb-x" :aria-label="t.remove_condition" @click="setFailIf(null)">×</button>
        </div>
        <div class="pb-note">{{ t.fail_if_note }}</div>
      </div>
      <button v-else-if="editable && outputNames.length" type="button" class="pb-addl" @click="setFailIf({})">{{ t.fail_if_add }}</button>
      <div v-for="m in messages('fail-if')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
      <div v-if="inp('explain')">
        <code v-if="raw('explain')" class="pb-val">{{ t.in_yaml }}</code>
        <div v-else class="pb-row">
          <button
            type="button" class="pb-tog" :class="{off: valOr('explain') !== 'true'}" role="switch" :aria-checked="valOr('explain') === 'true'"
            :disabled="!editable" :aria-label="t.explain" @click="toggle('explain')"
          />
          <span>{{ t.explain }}</span>
        </div>
        <div class="pb-note">{{ t.explain_note }}</div>
        <div v-for="m in messages('explain')" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
      </div>
    </div>
  </div>
</template>
