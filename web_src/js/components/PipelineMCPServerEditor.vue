<script setup lang="ts">
import {computed, nextTick, onBeforeUnmount, onMounted, ref, watch} from 'vue';
import {POST} from '../modules/fetch.ts';
import PipelineFileMenu from './PipelineFileMenu.vue';
import PipelineProposeBar from './PipelineProposeBar.vue';
import PipelineSecretInput from './PipelineSecretInput.vue';
import {leavePage, usePipelineDraft} from './pipelineDraft.ts';
import {format, mcpConnectForm, type MCPConnectHint, type SecretName, type ServerMeta} from './PipelineNodeEditor.utils.ts';
import {startMCPConnect} from '../features/mcp-connect.ts';
import {renameQueue, useAppliedText, useTypedFields} from './pipelineNodeFile.ts';

type HeaderRow = {name: string; value: string; text: string; secret: string; raw?: boolean};
type ServerView = {
  name: string; url: string; description: string; headers: HeaderRow[]; command?: string; args: string[]; args_raw?: boolean; env: HeaderRow[];
  sign_in?: string; client_id?: string; secret_from?: string; problem?: string;
};
type Program = {command: string; args: string[]; env: [string, string][]};
type Allowance = {state: 'none' | 'allowed' | 'changed'; digest: string; program: Program; allowed?: Program; allowed_at?: number};
type ServerUse = {file: string; node?: string; kind: string; tools: string[]};
type ServerAnswer = {content: string; view: ServerView; server: ServerMeta; uses: ServerUse[]; uses_unknown?: string};
type ServerOp = {op: string; field?: string; name?: string; value?: string; values?: string[]; secret?: string; to?: string};
type ServerCheck = {host?: string; tools: {name: string; write?: boolean}[]; total: number; error?: string; as_you?: boolean; connect?: MCPConnectHint};
type ServerEditorData = {
  view: ServerView | null; content: string; blob: string; repo: string; branch?: string; file: string; edit_link?: string;
  propose_link?: string; propose_off?: string; files_link?: string; files_post?: string; read_only?: string; draft_only?: boolean;
  uses: ServerUse[]; uses_unknown?: string; use_link: string; use_file_link: string; secret_hint: string; texts: Record<string, string>;
  secret_names?: SecretName[]; // secret names a header may suggest
  test_link?: string; test_off?: string; // Test connection, or why the viewer can't
  allow?: Allowance; allow_link?: string; commit: string; // the viewer's allowance of a program server, as the commit reads it
};

const props = defineProps<{data: ServerEditorData; page: HTMLElement}>();
const t = props.data.texts;
const editable = !props.data.read_only;
const view = ref<ServerView | null>(props.data.view);
const gone = ref(false); // a file only a changeset had, gone from this tab's changes
const d = usePipelineDraft(props.data, editable, onReset);
const {draft, stale, busy, frozen, locked} = d;
const errors = ref<Record<string, string>>({}); // a refused edit's message, by its field: url, description, headers.<name>
const typed = useTypedFields();
const uses = ref(props.data.uses);
const usesUnknown = ref(props.data.uses_unknown ?? '');
const callers = computed(() => [...new Set(uses.value.map((u) => u.file))]);
for (const el of props.page.querySelectorAll('[data-pb-used-by-head], [data-pb-used-by]')) el.replaceChildren(); // the server's rows give way to the ones drawn here

const escaped = (p: string) => p.split('/').map(encodeURIComponent).join('/');
// the answer comes from the CI repo, while the page may be a code repo's: its rows link where the page does
const useLink = (u: ServerUse) => u.node ? props.data.use_link.replace('{file}', escaped(u.file)).replace('{node}', u.node) : props.data.use_file_link.replace('{file}', escaped(u.file));

function answered(json: ServerAnswer, changes: number) {
  view.value = json.view;
  uses.value = json.uses;
  usesUnknown.value = json.uses_unknown ?? '';
  if (json.content !== draft.value.content) d.commit(json.content, changes);
  const entry = d.cs.files.value[props.data.file];
  if (entry) d.cs.put(props.data.file, {...entry, server: json.server});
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
function onReset() {
  view.value = props.data.view;
  f.reset(props.data.content);
  errors.value = {};
  headerRenames.clear();
  envRenames.clear();
  typed.clear();
  newHeader.value = false;
  newEnv.value = false;
  kind.value = props.data.view?.command ? 'program' : 'url';
  uses.value = props.data.uses;
  usesUnknown.value = props.data.uses_unknown ?? '';
  if (props.data.draft_only) gone.value = true;
}

// edit queues the form's ops, built at the queue's front so each starts from the answer before it; the server reads the
// file once after all of them, and a refusal comes back on the field it's about
function edit(build: ServerOp[] | (() => ServerOp[]), field: string, applied?: (ok: boolean) => void) {
  if (!editable) return Promise.resolve();
  return d.queue(async (live, markFailed) => {
    try {
      const ops = typeof build === 'function' ? build() : build;
      if (!ops.length) return;
      const resp = await POST(props.data.edit_link!, {data: {branch: props.data.branch, file: props.data.file, content: draft.value.content, mcp_ops: ops, overlay: d.overlay()}});
      const json = await resp.json();
      if (!live()) return;
      if (!resp.ok) {
        errors.value = {...errors.value, [json.field || field]: json.errorMessage ?? resp.statusText};
        markFailed();
        applied?.(false);
        return;
      }
      errors.value = {};
      answered(json, ops.length);
      f.reset(json.content);
      applied?.(true);
    } catch (err) {
      errors.value = {...errors.value, [field]: String(err)};
      markFailed();
      applied?.(false);
    }
  });
}
const setField = (field: 'url' | 'description', value: string) => edit([{op: 'set_field', field, value: value.trim()}], field);

// Web address or Program: switching shows the other's empty field, and the file changes kind once that field is filled,
// the new key written before the old ones go so the file never empties
const program = computed(() => Boolean(view.value?.command));
const kind = ref<'url' | 'program'>(props.data.view?.command ? 'program' : 'url');
watch(program, (p) => { kind.value = p ? 'program' : 'url' }); // the YAML tab may change it
const testNote = computed(() => kind.value === 'program' ? t.mcp_test_note_program : t.mcp_test_note);
function setKind(to: 'url' | 'program') {
  kind.value = to;
  errors.value = {};
}
const kindOps = (to: 'url' | 'program'): ServerOp[] => (to === 'program') === program.value ? [] :
  to === 'program' ? ['url', 'headers'].map((field) => ({op: 'remove_field', field})) : ['command', 'args', 'env'].map((field) => ({op: 'remove_field', field}));
function setURL(value: string) {
  if (!value.trim() && program.value) return;
  return edit([{op: 'set_field', field: 'url', value: value.trim()}, ...kindOps('url')], 'url');
}
function setCommand(value: string) {
  if (!value.trim() && !program.value) return;
  return edit([{op: 'set_field', field: 'command', value: value.trim()}, ...kindOps('program')], 'command');
}
const argsText = computed(() => (view.value?.args ?? []).join('\n'));
// the form's lines hold only arguments a line can show; an empty one, one with spaces at an end or a line break is edited in YAML
const setArgs = (text: string) => view.value?.args_raw ? undefined : edit([{op: 'set_args', values: text.split('\n').map((a) => a.trim()).filter(Boolean)}], 'args');
const shown = computed(() => new Set(['url', 'command', 'args', 'description', 'new-header', 'new-env', 'sign-in', 'oauth', ...(view.value?.headers ?? []).map((h) => `headers.${h.name}`), ...(view.value?.env ?? []).map((v) => `env.${v.name}`)]));
const looseErrors = computed(() => Object.entries(errors.value).filter(([k]) => !shown.value.has(k)).map(([, v]) => v));

// Headers: a header renamed by an edit still queued is followed, so later edits of its row reach the new name
const headerRenames = renameQueue();
function setHeader(name: string, change: Partial<Pick<HeaderRow, 'text' | 'secret'>>) {
  const at = headerRenames.mark();
  return edit(() => {
    const now = headerRenames.follow(name, at);
    const row = view.value?.headers.find((h) => h.name === now);
    return [{op: 'set_header', name: now, value: (change.text ?? row?.text ?? '').trim(), secret: (change.secret ?? row?.secret ?? '').trim()}];
  }, `headers.${name}`);
}
// Signs in with: an Actions secret in the Authorization header, or each person's own connection (sign-in: person), which
// drops that header; Client ID and Client secret from name the app people sign in through
const personal = computed(() => view.value?.sign_in === 'person');
const authRow = computed(() => view.value?.headers.find((h) => h.name.toLowerCase() === 'authorization'));
const setSignIn = (on: boolean) => edit([{op: 'set_sign_in', value: on ? 'person' : ''}], 'sign-in');
function setAuthSecret(secret: string) {
  const row = authRow.value;
  if (!secret.trim()) return row ? removeHeader(row.name) : undefined;
  return setHeader(row?.name ?? 'Authorization', {text: row ? row.text : 'Bearer', secret});
}
const setOAuth = (clientID: string, secret: string) => edit([{op: 'set_oauth', value: clientID.trim(), secret: secret.trim()}], 'oauth');
// the return address to register the app with, which depends on the provider the address signs in at
const callback = ref('');
let discoveries = 0;
watch(() => [personal.value, view.value?.url] as const, async ([on, address]) => {
  const n = ++discoveries;
  callback.value = '';
  if (!on || !address) return;
  try {
    const resp = await POST(`${window.config.appSubUrl}/user/settings/agents/mcp/discover`, {data: new URLSearchParams({url: address})});
    if (resp.ok && n === discoveries) callback.value = (await resp.json()).callback ?? '';
  } catch {} // the address may not answer yet: the note waits
}, {immediate: true});
const connecting = ref(false);
async function connectMCP(h: MCPConnectHint) {
  connecting.value = true;
  try {
    check.value = {...check.value!, error: await startMCPConnect({...mcpConnectForm(h), return_to: window.location.pathname + window.location.search}, t.mcp_replace_header) || check.value!.error};
  } finally {
    connecting.value = false;
  }
}

function renameHeader(name: string, to: string) {
  to = to.trim();
  const from = headerRenames.follow(name, headerRenames.mark());
  if (!to || to === from) return;
  return headerRenames.rename(name, to, (now, applied) => edit(() => [{op: 'rename_header', name: now(), to}], `headers.${name}`, applied), d.drain);
}
function removeHeader(name: string) {
  const at = headerRenames.mark();
  return edit(() => [{op: 'remove_header', name: headerRenames.follow(name, at)}], `headers.${name}`);
}
const newHeader = ref(false);
async function startHeader() {
  newHeader.value = true;
  await nextTick();
  props.page.querySelector<HTMLElement>('[data-field="new-header"]')?.focus();
}
function addHeader(name: string) {
  newHeader.value = false;
  return name.trim() ? edit([{op: 'set_header', name: name.trim(), value: ''}], 'new-header') : undefined;
}
function cancelHeader() {
  newHeader.value = false;
  typed.drop('new-header');
}
// Environment: rows like the headers', renamed and removed through their own queue
const envRenames = renameQueue();
function setEnv(name: string, change: Partial<Pick<HeaderRow, 'text' | 'secret'>>) {
  const at = envRenames.mark();
  return edit(() => {
    const now = envRenames.follow(name, at);
    const row = view.value?.env.find((v) => v.name === now);
    return [{op: 'set_env', name: now, value: (change.text ?? row?.text ?? '').trim(), secret: (change.secret ?? row?.secret ?? '').trim()}];
  }, `env.${name}`);
}
function renameEnv(name: string, to: string) {
  to = to.trim();
  const from = envRenames.follow(name, envRenames.mark());
  if (!to || to === from) return;
  return envRenames.rename(name, to, (now, applied) => edit(() => [{op: 'rename_env', name: now(), to}], `env.${name}`, applied), d.drain);
}
function removeEnv(name: string) {
  const at = envRenames.mark();
  return edit(() => [{op: 'remove_env', name: envRenames.follow(name, at)}], `env.${name}`);
}
const newEnv = ref(false);
async function startEnv() {
  newEnv.value = true;
  await nextTick();
  props.page.querySelector<HTMLElement>('[data-field="new-env"]')?.focus();
}
function addEnv(name: string) {
  newEnv.value = false;
  return name.trim() ? edit([{op: 'set_env', name: name.trim(), value: ''}], 'new-env') : undefined;
}
function cancelEnv() {
  newEnv.value = false;
  typed.drop('new-env');
}

// Runs on your agent host: the viewer's own allowance of the program as the commit reads it, not the unsaved form
const allow = ref<Allowance | null>(props.data.allow ?? null);
const allowing = ref(false);
const allowError = ref('');
// the program as it would run, each word quoted when spaces, quotes or nothing could blur where it ends; a change is
// told by position for the command and arguments and by name and value for the variables
const word = (x: string) => /^[^\s'"\\]+$/.test(x) ? x : JSON.stringify(x);
const hasEnv = (p: Program, [k, v]: [string, string]) => p.env.some(([k2, v2]) => k2 === k && v2 === v);
type Part = {text: string; changed: boolean};
const programParts = computed<Part[][]>(() => {
  const p = allow.value!.program, before = allow.value!.allowed;
  const words = [p.command, ...p.args];
  const beforeWords = before ? [before.command, ...before.args] : words;
  return [
    words.map((x, i) => ({text: word(x), changed: beforeWords[i] !== x})),
    ...p.env.map((e) => [{text: `${e[0]}=${e[1]}`, changed: before !== undefined && !hasEnv(before, e)}]),
  ];
});
const droppedParts = computed(() => {
  const p = allow.value?.program, before = allow.value?.allowed;
  if (!p || !before) return [];
  const words = [p.command, ...p.args];
  return [
    ...[before.command, ...before.args].filter((x, i) => words[i] !== x).map(word),
    ...before.env.filter((e) => !hasEnv(p, e)).map(([k, v]) => `${k}=${v}`),
  ];
});
const allowedOn = computed(() => allow.value?.allowed_at ? new Date(allow.value.allowed_at * 1000).toLocaleDateString(undefined, {month: 'short', day: 'numeric'}) : '');
const unsaved = computed(() => draft.value.content !== props.data.content);
async function setAllowed(remove: boolean) {
  if (allowing.value || !allow.value) return;
  allowing.value = true;
  allowError.value = '';
  try {
    const resp = await POST(props.data.allow_link!, {data: {file: props.data.file, commit: props.data.commit, digest: allow.value.digest, remove}});
    const json = await resp.json();
    if (resp.ok) allow.value = json;
    else allowError.value = json.errorMessage ?? resp.statusText;
  } catch (err) {
    allowError.value = String(err);
  } finally {
    allowing.value = false;
  }
}

// Test connection sends the form as it is now, after the edits this click committed
const check = ref<ServerCheck | null>(null);
const checking = ref(false);
async function testConnection() {
  if (checking.value) return;
  checking.value = true;
  try {
    await d.drain();
    if (tab.value === 'form' && Object.keys(errors.value).length) {
      check.value = {tools: [], total: 0, error: t.mcp_test_refused};
      return;
    }
    const content = tab.value === 'yaml' ? text.value : draft.value.content;
    const resp = await POST(props.data.test_link!, {data: {file: props.data.file, content}});
    const json = await resp.json();
    check.value = resp.ok ? json : {tools: [], total: 0, error: json.errorMessage ?? resp.statusText};
  } catch (err) {
    check.value = {tools: [], total: 0, error: String(err)};
  } finally {
    checking.value = false;
    props.page.querySelector('#pb-side')?.dispatchEvent(new Event('pb-show-side')); // the answer is drawn there
  }
}

// the bar's Form | YAML tabs belong to the page template; the form opens unless the file doesn't parse
const tabs = Array.from(props.page.querySelectorAll<HTMLButtonElement>('[data-pb-view]'));
const tab = ref<'form' | 'yaml'>(props.data.view && !props.data.view.problem ? 'form' : 'yaml');
function showTab(name: 'form' | 'yaml') {
  tab.value = name;
  for (const b of tabs) {
    const on = b.getAttribute('data-pb-view') === name;
    b.classList.toggle('on', on);
    b.setAttribute('aria-selected', String(on));
    b.tabIndex = on ? 0 : -1;
    if (on) props.page.querySelector('#pb-mcp-server-editor')?.setAttribute('aria-labelledby', b.id);
  }
}
const switching = ref(false);
async function switchTab(name: 'form' | 'yaml') {
  if (name === tab.value || switching.value) return;
  switching.value = true; // both panes are inert meanwhile, so no edit joins the queue after this wait
  try {
    if (name === 'form' && f.dirty.value) {
      await apply(true);
      if (f.failed.value || view.value?.problem) return; // its message says why
    }
    await d.drain();
    if (name === 'yaml' && !f.dirty.value) text.value = draft.value.content;
    if (name === 'form' && (!view.value || view.value.problem)) return;
  } finally {
    switching.value = false;
  }
  showTab(name);
}
const onTabClick = (e: Event) => switchTab((e.currentTarget as HTMLElement).getAttribute('data-pb-view') as 'form' | 'yaml');

// the ⋯ menu renames or deletes the server in the changes, then opens it at its new path or the file list
const renamed = (to: string) => leavePage(window.location.pathname.slice(0, -props.data.file.length) + to + window.location.search);
const deleted = () => leavePage(props.data.files_link!);

const unapplied = () => (f.failed.value ? t.mcp_unapplied : '');
const blocked = computed(() => props.data.propose_off || (stale.value ? t.stale : '') || unapplied());
const showBar = computed(() => d.cs.live !== null || d.cs.total.value > 0 || d.opened.value !== null || d.bar !== null);
const refresh = () => d.queue(async (live) => {
  try {
    const resp = await POST(props.data.edit_link!, {data: {branch: props.data.branch, file: props.data.file, content: draft.value.content, overlay: d.overlay()}});
    const json = await resp.json();
    if (live() && resp.ok) answered(json, 0);
  } catch {} // the server's Used by stays
});
const onBeforeUnload = (e: BeforeUnloadEvent) => {
  if (busy.value > 0 || f.dirty.value || typed.dirty.value || !d.storable.value && d.cs.total.value > 0) e.preventDefault();
};
onMounted(async () => {
  for (const b of tabs) b.addEventListener('click', onTabClick);
  window.addEventListener('beforeunload', onBeforeUnload);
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
  showTab(f.failed.value || !view.value || view.value.problem ? 'yaml' : 'form');
});
onBeforeUnmount(() => {
  for (const b of tabs) b.removeEventListener('click', onTabClick);
  window.removeEventListener('beforeunload', onBeforeUnload);
});
</script>

<template>
  <div class="pb-form">
    <div v-if="gone" class="pb-empty">{{ t.mcp_gone }}</div>
    <template v-else>
      <div v-if="stale" class="pb-warn">{{ d.staleText.value ? format(t.stale_file, d.staleFile.value, d.staleText.value) : t.stale }} <button type="button" class="pb-addl" @click="d.reload">{{ t.stale_reload }}</button></div>
      <div v-if="draft.op === 'delete'" class="pb-warn">{{ t.file_deleted }}</div>
      <div v-else-if="d.renamedTo.value" class="pb-warn">{{ format(t.file_renamed, d.renamedTo.value) }}</div>
      <template v-if="tab === 'form' && view && !view.problem">
        <div class="tw-flex tw-flex-col tw-gap-[10px]" :inert="switching || frozen || locked || undefined">
          <div v-for="m in looseErrors" :key="m" class="pb-warn" role="alert">{{ m }}</div>
          <div class="pb-card">
            <div class="pb-card-h pb-row">{{ t.mcp_server }}</div>
            <div class="pb-card-b">
              <div class="pb-two" role="radiogroup" :aria-label="t.mcp_server">
                <button type="button" role="radio" :class="{on: kind === 'url'}" :aria-checked="kind === 'url'" :disabled="!editable" @click="setKind('url')">{{ t.mcp_kind_url }}</button>
                <button type="button" role="radio" :class="{on: kind === 'program'}" :aria-checked="kind === 'program'" :disabled="!editable" @click="setKind('program')">{{ t.mcp_kind_program }}</button>
              </div>
              <div v-if="kind === 'url'">
                <label class="pb-lbl" for="pb-mcp-url">{{ t.mcp_url }}</label>
                <input id="pb-mcp-url" class="pb-in pb-nf-in tw-font-mono" :disabled="!editable" :placeholder="t.mcp_url_placeholder" v-bind="typed.bind('url', view.url, setURL)">
                <div v-if="errors.url" class="pb-err">{{ errors.url }}</div>
              </div>
              <template v-else>
                <div>
                  <label class="pb-lbl" for="pb-mcp-command">{{ t.mcp_command }}</label>
                  <input id="pb-mcp-command" class="pb-in pb-nf-in tw-font-mono" :disabled="!editable" placeholder="npx" v-bind="typed.bind('command', view.command ?? '', setCommand)">
                  <div class="pb-note tw-mt-[3px]">{{ t.mcp_command_hint }}</div>
                  <div v-if="errors.command" class="pb-err">{{ errors.command }}</div>
                </div>
                <div>
                  <label class="pb-lbl" for="pb-mcp-args">{{ t.mcp_args }} <span class="pb-faint">· {{ t.mcp_args_each }}</span></label>
                  <textarea id="pb-mcp-args" class="pb-in pb-nf-in tw-font-mono" rows="2" :disabled="!editable || !program || view.args_raw" v-bind="typed.bind('args', argsText, setArgs)"/>
                  <div v-if="view.args_raw" class="pb-note">{{ t.mcp_raw_args }} <button type="button" class="pb-addl" @click="switchTab('yaml')">{{ t.edit_in_yaml }}</button></div>
                  <div class="pb-note tw-mt-[3px]">{{ t.mcp_args_hint }}</div>
                  <div v-if="errors.args" class="pb-err">{{ errors.args }}</div>
                </div>
              </template>
              <div v-if="kind === 'url'" class="pb-sign-in">
                <div class="pb-lbl">{{ t.mcp_signs_in }}</div>
                <div class="pb-radios" role="radiogroup" :aria-label="t.mcp_signs_in">
                  <label>
                    <input type="radio" name="pb-mcp-sign-in" :checked="!personal" :disabled="!editable" @change="setSignIn(false)">
                    {{ t.mcp_sign_in_secret }}
                    <PipelineSecretInput
                      v-if="data.secret_names?.length" class="pb-in pb-nf-in tw-font-mono pb-sign-in-secret" :names="data.secret_names" :disabled="!editable || personal || authRow?.raw"
                      placeholder="SLACK_BOT_TOKEN" :aria-label="t.mcp_sign_in_secret" v-bind="typed.bind('auth.secret', authRow?.secret ?? '', setAuthSecret)"
                    />
                    <input
                      v-else class="pb-in pb-nf-in tw-font-mono pb-sign-in-secret" :disabled="!editable || personal || authRow?.raw" placeholder="SLACK_BOT_TOKEN" autocomplete="off"
                      :aria-label="t.mcp_sign_in_secret" v-bind="typed.bind('auth.secret', authRow?.secret ?? '', setAuthSecret)"
                    >
                  </label>
                  <label>
                    <input type="radio" name="pb-mcp-sign-in" :checked="personal" :disabled="!editable" @change="setSignIn(true)">
                    {{ t.mcp_sign_in_person }} <span class="pb-faint">{{ t.mcp_sign_in_person_note }}</span>
                  </label>
                </div>
                <div v-if="errors['sign-in']" class="pb-err">{{ errors['sign-in'] }}</div>
                <template v-if="personal">
                  <div class="pb-g2">
                    <div>
                      <label class="pb-lbl" for="pb-mcp-client-id">{{ t.mcp_client_id }} <span class="pb-faint">{{ t.mcp_client_id_optional }}</span></label>
                      <input id="pb-mcp-client-id" class="pb-in pb-nf-in tw-font-mono" :disabled="!editable" autocomplete="off" v-bind="typed.bind('oauth.client', view.client_id ?? '', (v) => setOAuth(v, view!.secret_from ?? ''))">
                    </div>
                    <div>
                      <label class="pb-lbl" for="pb-mcp-secret-from">{{ t.mcp_secret_from }}</label>
                      <PipelineSecretInput
                        v-if="data.secret_names?.length" id="pb-mcp-secret-from" class="pb-in pb-nf-in tw-font-mono" :names="data.secret_names" :disabled="!editable || !view.client_id"
                        :placeholder="t.mcp_no_secret" v-bind="typed.bind('oauth.secret', view.secret_from ?? '', (v) => setOAuth(view!.client_id ?? '', v))"
                      />
                      <input
                        v-else id="pb-mcp-secret-from" class="pb-in pb-nf-in tw-font-mono" :disabled="!editable || !view.client_id" :placeholder="t.mcp_no_secret" autocomplete="off"
                        v-bind="typed.bind('oauth.secret', view.secret_from ?? '', (v) => setOAuth(view!.client_id ?? '', v))"
                      >
                    </div>
                  </div>
                  <div class="pb-note">{{ t.mcp_oauth_note }}</div>
                  <div v-if="callback" class="pb-note">{{ t.mcp_callback }} <span class="tw-font-mono tw-break-all">{{ callback }}</span></div>
                  <div v-if="errors.oauth" class="pb-err">{{ errors.oauth }}</div>
                </template>
              </div>
              <div>
                <label class="pb-lbl" for="pb-mcp-description">{{ t.mcp_description }}</label>
                <input id="pb-mcp-description" class="pb-in pb-nf-in" :disabled="!editable" :placeholder="t.mcp_description_placeholder" v-bind="typed.bind('description', view.description, (v) => setField('description', v))">
                <div v-if="errors.description" class="pb-err">{{ errors.description }}</div>
              </div>
            </div>
          </div>

          <div v-if="kind === 'url'" class="pb-card">
            <div class="pb-card-h pb-row">{{ t.mcp_headers }}<span class="tw-flex-1"/><span class="pb-card-hint">{{ t.mcp_headers_hint }}</span></div>
            <div class="pb-card-b">
              <div v-if="view.headers.length || newHeader" class="pb-mhr pb-nfr-h pb-lbl"><span>{{ t.mcp_header_name }}</span><span>{{ t.mcp_header_text }}</span><span>{{ t.mcp_header_secret }}</span><span/></div>
              <span v-else class="pb-faint">{{ t.mcp_no_headers }}</span>
              <div v-for="h in view.headers" :key="h.name" class="pb-nfi">
                <div class="pb-mhr">
                  <input class="pb-in pb-nf-in tw-font-mono" :disabled="!editable || h.raw" :aria-label="t.mcp_header_name" v-bind="typed.bind(`headers.${h.name}.name`, h.name, (v) => renameHeader(h.name, v))">
                  <template v-if="h.raw">
                    <input class="pb-in pb-nf-in tw-font-mono tw-col-span-2" :value="h.value" disabled :aria-label="`${h.name} ${t.mcp_header_text}`">
                  </template>
                  <template v-else>
                    <input class="pb-in pb-nf-in tw-font-mono" :disabled="!editable" :aria-label="`${h.name} ${t.mcp_header_text}`" v-bind="typed.bind(`headers.${h.name}.text`, h.text, (v) => setHeader(h.name, {text: v}))">
                    <PipelineSecretInput
                      v-if="data.secret_names?.length" class="pb-in pb-nf-in tw-font-mono" :names="data.secret_names" :disabled="!editable" :placeholder="t.mcp_no_secret"
                      :aria-label="`${h.name} ${t.mcp_header_secret}`" v-bind="typed.bind(`headers.${h.name}.secret`, h.secret, (v) => setHeader(h.name, {secret: v}))"
                    />
                    <input
                      v-else class="pb-in pb-nf-in tw-font-mono" :disabled="!editable" :placeholder="t.mcp_no_secret" autocomplete="off"
                      :aria-label="`${h.name} ${t.mcp_header_secret}`" v-bind="typed.bind(`headers.${h.name}.secret`, h.secret, (v) => setHeader(h.name, {secret: v}))"
                    >
                  </template>
                  <button v-if="editable" type="button" class="pb-x" :aria-label="`${t.remove} ${h.name}`" @click="removeHeader(h.name)">×</button>
                  <span v-else/>
                </div>
                <div v-if="h.raw" class="pb-note">{{ t.mcp_raw_header }} <button type="button" class="pb-addl" @click="switchTab('yaml')">{{ t.edit_in_yaml }}</button></div>
                <div v-if="errors[`headers.${h.name}`]" class="pb-err">{{ errors[`headers.${h.name}`] }}</div>
              </div>
              <div v-if="newHeader" class="pb-mhr">
                <input
                  class="pb-in pb-nf-in tw-font-mono" data-field="new-header" placeholder="X-Team" :aria-label="t.mcp_header_name" v-bind="typed.bind('new-header', '', addHeader)"
                  @keydown.enter.prevent="($event.target as HTMLInputElement).blur()" @keydown.esc="cancelHeader"
                >
              </div>
              <div v-if="errors['new-header']" class="pb-err">{{ errors['new-header'] }}</div>
              <button v-if="editable && !newHeader" type="button" class="pb-addl" @click="startHeader">{{ t.mcp_add_header }}</button>
              <div class="pb-note">{{ t.mcp_headers_note }} {{ data.secret_hint }}</div>
            </div>
          </div>
          <div v-else class="pb-card">
            <div class="pb-card-h pb-row">{{ t.mcp_env }}<span class="tw-flex-1"/><span class="pb-card-hint">{{ t.mcp_env_hint }}</span></div>
            <div class="pb-card-b">
              <div v-if="view.env.length || newEnv" class="pb-mer pb-nfr-h pb-lbl"><span>{{ t.mcp_header_name }}</span><span>{{ t.mcp_header_text }}</span><span>{{ t.mcp_header_secret }}</span><span/></div>
              <span v-else class="pb-faint">{{ t.mcp_no_env }}</span>
              <div v-for="v in view.env" :key="v.name" class="pb-nfi">
                <div class="pb-mer">
                  <input class="pb-in pb-nf-in tw-font-mono" :disabled="!editable || v.raw" :aria-label="t.mcp_header_name" v-bind="typed.bind(`env.${v.name}.name`, v.name, (x) => renameEnv(v.name, x))">
                  <template v-if="v.raw">
                    <input class="pb-in pb-nf-in tw-font-mono tw-col-span-2" :value="v.value" disabled :aria-label="`${v.name} ${t.mcp_header_text}`">
                  </template>
                  <template v-else>
                    <input class="pb-in pb-nf-in tw-font-mono" :disabled="!editable" :aria-label="`${v.name} ${t.mcp_header_text}`" v-bind="typed.bind(`env.${v.name}.text`, v.text, (x) => setEnv(v.name, {text: x}))">
                    <PipelineSecretInput
                      v-if="data.secret_names?.length" class="pb-in pb-nf-in tw-font-mono" :names="data.secret_names" :disabled="!editable" :placeholder="t.mcp_no_secret"
                      :aria-label="`${v.name} ${t.mcp_header_secret}`" v-bind="typed.bind(`env.${v.name}.secret`, v.secret, (x) => setEnv(v.name, {secret: x}))"
                    />
                    <input
                      v-else class="pb-in pb-nf-in tw-font-mono" :disabled="!editable" :placeholder="t.mcp_no_secret" autocomplete="off"
                      :aria-label="`${v.name} ${t.mcp_header_secret}`" v-bind="typed.bind(`env.${v.name}.secret`, v.secret, (x) => setEnv(v.name, {secret: x}))"
                    >
                  </template>
                  <button v-if="editable" type="button" class="pb-x" :aria-label="`${t.remove} ${v.name}`" @click="removeEnv(v.name)">×</button>
                  <span v-else/>
                </div>
                <div v-if="v.raw" class="pb-note">{{ t.mcp_raw_header }} <button type="button" class="pb-addl" @click="switchTab('yaml')">{{ t.edit_in_yaml }}</button></div>
                <div v-if="errors[`env.${v.name}`]" class="pb-err">{{ errors[`env.${v.name}`] }}</div>
              </div>
              <div v-if="newEnv" class="pb-mer">
                <input
                  class="pb-in pb-nf-in tw-font-mono" data-field="new-env" placeholder="API_KEY" :aria-label="t.mcp_header_name" v-bind="typed.bind('new-env', '', addEnv)"
                  @keydown.enter.prevent="($event.target as HTMLInputElement).blur()" @keydown.esc="cancelEnv"
                >
              </div>
              <div v-if="errors['new-env']" class="pb-err">{{ errors['new-env'] }}</div>
              <button v-if="editable && program && !newEnv" type="button" class="pb-addl" @click="startEnv">{{ t.mcp_add_env }}</button>
              <div class="pb-note">{{ t.mcp_env_note }} {{ data.secret_hint }}</div>
            </div>
          </div>
        </div>
      </template>
      <template v-else>
        <div v-if="error" class="pb-warn" role="alert">{{ error }} <button type="button" class="pb-addl" @click="apply(true)">{{ t.retry }}</button></div>
        <div v-else-if="view?.problem" class="pb-err">{{ view.problem }}</div>
        <textarea
          v-model="text" class="pb-yaml pb-yaml-edit" spellcheck="false" :readonly="!editable || switching || frozen || locked"
          :aria-label="t.edit_in_yaml" :rows="Math.max(8, text.split('\n').length + 1)" @input="f.dirty.value = true" @change="apply()"
        />
        <div class="pb-note">{{ t.mcp_yaml_note }}</div>
      </template>
    </template>
  </div>
  <Teleport v-if="!gone" to=".pb-bar">
    <span :title="data.test_link ? testNote : data.test_off">
      <button type="button" class="pb-btn" :disabled="!data.test_link || checking" @click="testConnection">{{ checking ? t.mcp_testing : t.mcp_test }}</button>
    </span>
  </Teleport>
  <Teleport v-if="editable && !gone" to=".pb-bar">
    <PipelineFileMenu
      :d="d" :file="data.file" :branch="data.branch" :files-post="data.files_post!" :texts="t" :callers="callers" :nothing="t.mcp_delete_nothing" :blocked="unapplied"
      @renamed="renamed" @deleted="deleted"
    />
  </Teleport>
  <Teleport to="[data-pb-used-by-head]">{{ t.mcp_used_by }} <span class="pb-faint">{{ format(uses.length === 1 ? t.mcp_nodes_1 : t.mcp_nodes_n, uses.length) }}</span></Teleport>
  <Teleport to="[data-pb-used-by]">
    <a v-for="u in uses" :key="`${u.file} ${u.node ?? ''}`" class="pb-ub" :href="useLink(u)">
      <span :class="`pb-dot pb-dot-${u.kind}`"/>
      <template v-if="u.node"><span class="tw-font-mono pb-ub-file" :title="u.file">{{ u.file.split('/').pop() }}</span><span class="pb-faint">›</span><b class="tw-font-mono">{{ u.node }}</b></template>
      <span v-else class="tw-font-mono pb-ub-file" :title="u.file">{{ u.file }}</span>
      <span class="tw-flex-1"/>
      <span class="pb-faint pb-ub-sets tw-font-mono">{{ u.tools.join(', ') }}</span>
    </a>
    <div v-if="!uses.length" class="pb-faint">{{ t.mcp_unused }}</div>
    <div v-if="usesUnknown" class="pb-warn">{{ usesUnknown }}</div>
    <div class="pb-note">{{ t.mcp_reach }}</div>
    <div v-if="!gone && allow" class="pb-card" :class="{'pb-card-warn': allow.state === 'changed'}" role="region" :aria-label="t.mcp_allow_title">
      <div class="pb-card-h pb-allow-h">
        <span class="pb-dot" :class="allow.state === 'allowed' ? 'd-ok' : 'd-wait'"/>{{ t.mcp_allow_title }}<span class="tw-flex-1"/>
        <span v-if="allow.state === 'allowed'" class="pb-badge pb-badge-g">{{ t.mcp_allow_ok }}</span>
        <span v-else class="pb-badge pb-badge-w">{{ allow.state === 'changed' ? t.mcp_allow_changed : t.mcp_allow_none }}</span>
      </div>
      <div class="pb-card-b">
        <template v-if="allow.state === 'allowed'">
          <div class="pb-check-ok">✓ {{ format(t.mcp_allowed_on, allowedOn) }}</div>
          <div class="pb-row"><span class="pb-faint tw-text-[10.5px]">{{ t.mcp_allowed_note }}</span><span class="tw-flex-1"/><button type="button" class="pb-lnk" :disabled="allowing" @click="setAllowed(true)">{{ t.mcp_allow_remove }}</button></div>
        </template>
        <template v-else>
          <div v-if="allow.state === 'changed'" class="pb-warn">{{ t.mcp_allow_changed_note }}</div>
          <div v-else>{{ t.mcp_allow_body }}</div>
          <pre class="pb-json"><template v-for="(line, i) in programParts" :key="i"><template v-for="(x, j) in line" :key="j">{{ j ? ' ' : '' }}<span v-if="x.changed" class="pb-hl">{{ x.text }}</span><template v-else>{{ x.text }}</template></template>{{ '\n' }}</template></pre>
          <div v-if="unsaved" class="pb-note">{{ t.mcp_allow_saved }}</div>
          <div><button type="button" class="pb-btn pb-bp" :disabled="allowing" @click="setAllowed(false)">{{ allow.state === 'changed' ? t.mcp_allow_new : t.mcp_allow_button }}</button></div>
          <div v-if="allow.state === 'changed'" class="pb-faint tw-text-[10.5px]">{{ droppedParts.length ? format(t.mcp_allowed_before, droppedParts.join(' '), allowedOn) : format(t.mcp_allowed_earlier, allowedOn) }}</div>
          <div v-else class="pb-faint tw-text-[10.5px]">{{ t.mcp_allow_again }}</div>
        </template>
        <div v-if="allowError" class="pb-err" role="alert">{{ allowError }}</div>
      </div>
    </div>
    <div v-if="!gone" class="pb-note">{{ data.test_link ? testNote : data.test_off }}</div>
    <div v-if="check" class="tw-flex tw-flex-col tw-gap-[2px]" role="status">
      <div v-if="check.error" class="pb-check-err">{{ check.error }}</div>
      <div v-if="check.connect"><button type="button" class="pb-btn pb-bp" :class="{'is-loading': connecting}" :disabled="connecting" @click="connectMCP(check.connect)">{{ format(t.mcp_connect, check.connect.server) }}</button></div>
      <template v-if="!check.error">
        <div v-if="check.as_you" class="pb-check-ok tw-mb-[4px]">{{ format(t.mcp_test_ok_as_you, check.total) }}</div>
        <div v-else class="pb-check-ok tw-mb-[4px]">{{ format(t.mcp_test_ok, check.host ?? '', check.total) }}</div>
        <div v-if="check.as_you" class="pb-note">{{ format(t.mcp_test_as_you_note, view?.name ?? '') }}</div>
        <div v-for="tool in check.tools" :key="tool.name" class="pb-check-tool">
          <span class="tw-font-mono tw-truncate">{{ tool.name }}</span><span class="tw-flex-1"/>
          <span :class="tool.write ? 'pb-badge pb-badge-w' : 'pb-badge'">{{ tool.write ? t.mcp_write : t.mcp_read_only }}</span>
        </div>
        <div v-if="check.total > check.tools.length" class="pb-faint">{{ format(t.mcp_test_more, check.total - check.tools.length) }}</div>
      </template>
    </div>
  </Teleport>
  <Teleport v-if="showBar" to="#pb-save-slot">
    <PipelineProposeBar :d="d" :file="data.file" :texts="t" :blocked="blocked" :files-link="data.files_link" @discard="d.reset"/>
  </Teleport>
</template>
