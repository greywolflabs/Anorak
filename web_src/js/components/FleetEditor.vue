<script setup lang="ts">
import {computed, onMounted, ref, watch} from 'vue';
import {GET, POST} from '../modules/fetch.ts';
import SvgIcon from './SvgIcon.vue';
import FleetChips from './FleetChips.vue';
import FleetDraftBar from './FleetDraftBar.vue';
import FleetPromoteDialog from './FleetPromoteDialog.vue';
import FleetTrialDialog from './FleetTrialDialog.vue';
import {goTo, guardFleetUnload} from './fleetPage.ts';
import {loadChangeset, saveChangeset, type Changeset} from './PipelineNodeEditor.utils.ts';
import {
  canCount, cardOrder, changedFiles, countTotal, fieldFindings, fleetDraftKey, fleetFile, maxTotal, sameChangeset, staleDrafts,
  summary, templateName, templatePath, tryTemplate, validName, withDraft, mergeLocal, planPrefill, readPrefill,
  type FleetBar, type FleetCheck, type Prefill, type LocalFields, type FleetFile, type FleetFinding, type FleetForm, type FleetView,
} from './FleetEditor.utils.ts';

type Editor = {repo: string; repo_id: number; repo_link: string; branch: string; commit: string; refused: string; files: FleetFile[]};
type Op = {op: string; template?: string; count?: number; field?: string; value?: string; values?: string[]; fields?: Record<string, unknown>};

const props = defineProps<{data: {
  editor: Editor; production: Editor | null; bar: FleetBar; edit_link: string; draft_link: string; promote_link: string; status_link: string;
  events: string[]; texts: Record<string, string>; try?: string;
}}>();
const t = props.data.texts;
const summaryTexts = {packages_one: t.packages_one, packages: t.packages, cpu_one: t.cpu_one, cpus: t.cpus, restricted: t.restricted};
const ed = props.data.editor;
const bar = props.data.bar;
const readOnly = Boolean(bar.read_only);
const heads: Record<string, FleetFile> = Object.fromEntries(ed.files.map((f) => [f.path, f]));
// production's files, which the cards' marks compare with: the page's own when it shows production
const prodHeads: Record<string, FleetFile> = props.data.production ? Object.fromEntries(props.data.production.files.map((f) => [f.path, f])) : heads;
const key = fleetDraftKey(ed.repo, ed.branch);

const stored = readOnly ? {} : loadChangeset(key);
const drafts = ref<Changeset>(stored);
const views = ref<Record<string, FleetView>>(Object.fromEntries(ed.files.map((f) => [f.path, f])));
const lastCounts = ref<Record<string, number>>(heads[fleetFile]?.counts ?? {});
const open = ref(''); // the template whose form is open
const adding = ref(false); // the form is open for a new template without a name yet
const tab = ref<'form' | 'yaml'>('form');
const editError = ref(''); // the open form's own refusals, such as deleting a template with a folder
const notice = ref(''); // why a pipeline page's Create link or a chat card's link opened nothing
let prefillLabels: string[] | null = null; // a prefill's labels for the new template the person names
let countAfterRetry = ''; // a new template whose count waits for its file's failed edit to be retried
// by file: its last edit failed, which locks the file until that edit is retried or discarded
const editErrors = ref<Record<string, {message: string; ops: Op[]; content: string}>>({});
const lockOf = (path: string) => editErrors.value[path]?.message ?? '';
const stale = ref<string[]>(staleDrafts(stored, heads));
const findings = ref<FleetFinding[]>([]);
const proposeError = ref(''); // why the last save, discard, update or promote didn't go through
const busy = ref(0);
const leaving = ref(false); // a change went through and the page goes to its result
const promoteCheck = ref<FleetCheck | null>(null);
const promoteError = ref('');
const promoting = ref(false);
const tryDialog = ref<InstanceType<typeof FleetTrialDialog> | null>(null);
const tryData = props.data.try ? JSON.parse(props.data.try) : null;
const tried = ref(false);
let chain = Promise.resolve();

const fmt = (s: string, ...args: (string | number)[]) => args.reduce<string>((r, a) => r.replace(/%[sd]/, () => String(a)), s);
const contentOf = (path: string): string | null => {
  const d = drafts.value[path];
  if (d) return d.op === 'delete' ? null : d.content;
  return heads[path]?.content ?? null;
};
const headCounts = heads[fleetFile]?.counts ?? {};
const prodCounts = prodHeads[fleetFile]?.counts ?? {};
const counts = computed(() => views.value[fleetFile]?.counts ?? lastCounts.value);
const templates = computed(() => {
  const names = new Set<string>();
  for (const p of [...Object.keys(heads), ...Object.keys(drafts.value)]) {
    const name = templateName(p);
    if (name && contentOf(p) !== null) names.add(name);
  }
  return cardOrder([...names], contentOf(fleetFile) ?? '');
});
const total = computed(() => countTotal(counts.value));
const addCard = computed(() => templates.value.length % 4 !== 0 || !templates.value.length); // a card while the row has room, else a link
const changed = computed(() => changedFiles(drafts.value));
const failed = computed(() => changedFiles(Object.fromEntries(Object.keys(editErrors.value).map((p) => [p, drafts.value[p]]))));
const saving = ref(false); // set by Save draft until it ends: the editor takes no more edits meanwhile
const saveBlocked = computed(() => failed.value.length ? fmt(t.edit_failed, failed.value.join(', ')) : '');
const formLock = computed(() => lockOf(openPath.value));
const refused = computed(() => ed.refused);
const frozen = computed(() => busy.value > 0 || saving.value || leaving.value || readOnly || promoteCheck.value !== null);
const openPath = computed(() => templatePath(open.value));
const openView = computed(() => views.value[openPath.value]);
const form = computed<FleetForm | null>(() => openView.value?.form ?? null);
const isNew = computed(() => !heads[openPath.value]);
const problems = computed(() => fieldFindings(openView.value?.problems));
const countProblems = computed(() => fieldFindings(views.value[fleetFile]?.problems));

// fleet.yaml as YAML: what the counters can't edit, or a file they can't read
const fleetYaml = ref(false);
const fleetSynced = ref(contentOf(fleetFile) ?? ''); // fleet.yaml's text as last sent or answered
const fleetText = ref(contentOf(fleetFile) ?? '');
const fleetProblems = computed(() => views.value[fleetFile]?.problems ?? []);
const fleetBroken = computed(() => fleetProblems.value.length > 0 && !views.value[fleetFile]?.counts);
watch(() => contentOf(fleetFile) ?? '', (next) => {
  if (fleetText.value === fleetSynced.value) fleetText.value = next;
  fleetSynced.value = next;
});
function commitFleetYaml() {
  if (lockOf(fleetFile) || fleetText.value === (contentOf(fleetFile) ?? '')) return;
  const text = fleetText.value;
  edit(fleetFile, [], text, false, () => {
    fleetSynced.value = text;
  });
}

function store(next: Changeset) {
  drafts.value = next;
  saveChangeset(key, next);
}

// queue runs the editor's requests one at a time, edits and the save check alike, so each starts from the answer before
function queue(task: () => Promise<void>): Promise<void> {
  busy.value++;
  chain = chain.then(task).catch((err) => {
    editError.value = String(err);
  }).finally(() => busy.value--);
  return chain;
}

// settle waits until the queue is empty and says whether every edit applied: no file is locked
async function settle(): Promise<boolean> {
  while (busy.value > 0) await chain;
  return Object.keys(editErrors.value).length === 0;
}

// edit sends the form's changes to one file's draft and takes the server's answer: the new text, its problems and its
// counts or form
// onSend runs only when the edit is really sent, so a field whose edit a lock skips stays typed and unsynced
function edit(path: string, ops: Op[], content?: string, retry = false, onSend?: () => void): Promise<void> {
  return queue(async () => {
    editError.value = '';
    if (lockOf(path) && !retry) return; // a locked file takes only the retry of its failed edit
    onSend?.();
    const sent = content ?? contentOf(path) ?? '';
    let json;
    try {
      const resp = await POST(props.data.edit_link, {data: {file: path, content: sent, ops}});
      json = await resp.json();
      if (!resp.ok) throw new Error(json.errorMessage ?? resp.statusText);
    } catch (err) {
      editErrors.value = {...editErrors.value, [path]: {message: fmt(t.edit_error, err instanceof Error ? err.message : String(err)), ops, content: sent}};
      return;
    }
    const {[path]: _, ...rest} = editErrors.value;
    editErrors.value = rest;
    views.value = {...views.value, [path]: json};
    if (path === fleetFile && json.counts) lastCounts.value = json.counts;
    store(withDraft(drafts.value, path, json.content, heads[path]));
  });
}

function setCount(name: string, n: number) {
  if (!canCount(counts.value, name, n) || frozen.value || fleetBroken.value || lockOf(fleetFile)) return;
  edit(fleetFile, [{op: 'set_count', template: name, count: n}]);
}

// retryEdit sends a locked file's failed edit again as it was; dropEdit drops it, and the text it held, and unlocks
async function retryEdit(path: string) {
  const f = editErrors.value[path];
  if (!f) return;
  await edit(path, f.ops, f.content, true);
  if (countAfterRetry && path === templatePath(countAfterRetry) && !lockOf(path)) {
    const name = countAfterRetry;
    countAfterRetry = '';
    await setNewCount(name);
  }
}
function dropEdit(path: string) {
  if (countAfterRetry && path === templatePath(countAfterRetry)) countAfterRetry = '';
  const {[path]: _, ...rest} = editErrors.value;
  editErrors.value = rest;
  if (path === fleetFile) {
    fleetSynced.value = contentOf(fleetFile) ?? '';
    fleetText.value = fleetSynced.value;
  }
  if (path === openPath.value) {
    synced.value = fieldsOf();
    local.value = {...synced.value};
  }
}

async function openTemplate(name: string) {
  if (!await leave()) return;
  adding.value = false;
  editError.value = '';
  open.value = open.value === name ? '' : name;
  tab.value = form.value || !open.value ? 'form' : 'yaml';
}

function closeForm() {
  prefillLabels = null;
  open.value = '';
  adding.value = false;
  editError.value = '';
}

const newName = ref('');
const nameError = computed(() => {
  const n = newName.value.trim();
  if (!n) return '';
  if (!validName(n)) return t.name_invalid;
  return templates.value.includes(n) && n !== open.value ? fmt(t.name_taken, n) : '';
});

async function startAdding() {
  if (!await leave()) return;
  open.value = '';
  adding.value = true;
  newName.value = '';
  tab.value = 'form';
}

// commitName makes the new template once its name is valid, or renames a new one
async function commitName() {
  const name = newName.value.trim();
  const old = open.value;
  if (!name || nameError.value || name === old || frozen.value || lockOf(fleetFile) || old && lockOf(templatePath(old))) return;
  if (old && isNew.value) {
    const content = contentOf(templatePath(old)) ?? '';
    store(withDraft(drafts.value, templatePath(old), null, undefined));
    await edit(fleetFile, [{op: 'remove_count', template: old}, {op: 'set_count', template: name, count: counts.value[old] ?? 1}]);
    await edit(templatePath(name), [], content);
  } else {
    await createTemplate(name, prefillLabels ?? [name]);
    prefillLabels = null;
  }
  adding.value = false;
  open.value = name;
}

function setNewCount(name: string) {
  return edit(fleetFile, [{op: 'set_count', template: name, count: canCount(counts.value, name, 1) ? 1 : 0}]); // 0 once the fleet holds 64
}

async function createTemplate(name: string, labels: string[]) {
  await edit(templatePath(name), [{op: 'new_template', fields: {labels, lifetime: 'per-job'}}], '');
  if (lockOf(templatePath(name))) countAfterRetry = name;
  else await setNewCount(name);
  adding.value = false;
  open.value = name;
}

// applyPrefill does what a pipeline page's Create link asked, once restored drafts have their forms
async function applyPrefill(p: Prefill) {
  const plan = planPrefill(p, Object.fromEntries(templates.value.map((n) => [n, views.value[templatePath(n)]?.form?.labels ?? null])));
  switch (plan.kind) {
    case 'split':
      notice.value = fmt(t.prefill_split, p.labels.join(', '), plan.templates.join(', '));
      return;
    case 'open': {
      await openTemplate(plan.template);
      const labels = form.value?.labels;
      if (plan.add.length && labels) setList('labels', [...labels, ...plan.add]);
      return;
    }
    case 'taken':
      await startAdding();
      newName.value = plan.name;
      prefillLabels = plan.labels;
      return;
    case 'new':
      await createTemplate(plan.name, plan.labels);
  }
}

function deleteTemplate() {
  const name = open.value;
  if (formLock.value || lockOf(fleetFile)) return;
  if (heads[templatePath(name)]?.folder) {
    editError.value = fmt(t.delete_folder, name, name);
    return;
  }
  store(withDraft(drafts.value, templatePath(name), null, heads[templatePath(name)]));
  if (name in counts.value) edit(fleetFile, [{op: 'remove_count', template: name}]);
  closeForm();
}

function setField(field: string, value: string, onSend?: () => void) {
  if (!formLock.value) edit(openPath.value, [{op: 'set_field', field, value}], undefined, false, onSend);
}
function setList(field: string, values: string[], onSend?: () => void) {
  if (!formLock.value) edit(openPath.value, [{op: 'set_list', field, values}], undefined, false, onSend);
}

// the open form's text fields: a server answer fills those the person hasn't typed into since the last one
const fieldsOf = (): LocalFields => {
  const f = form.value;
  return {
    from: f?.from ?? '', run: (f?.run ?? []).join('\n'), cpu: f?.cpu ?? '', memory: f?.memory ?? '',
    yaml: open.value ? contentOf(openPath.value) ?? '' : '',
  };
};
const local = ref<LocalFields>(fieldsOf());
const synced = ref<LocalFields>(fieldsOf()); // the fields as last sent or answered: a field that differs is unsent
watch(open, () => { // another template: its own fields; leave() sent the last one's first
  synced.value = fieldsOf();
  local.value = {...synced.value};
  newName.value = open.value;
});
watch([form, () => contentOf(openPath.value)], () => {
  const next = fieldsOf();
  local.value = mergeLocal(local.value, synced.value, next);
  synced.value = next;
});
const formDirty = computed(() => open.value !== '' && (Object.keys(local.value) as (keyof LocalFields)[]).some((k) => local.value[k] !== synced.value[k]));
const fleetDirty = computed(() => fleetText.value !== fleetSynced.value);
const dirtyFiles = computed(() => [...(formDirty.value ? [openPath.value] : []), ...(fleetDirty.value ? [fleetFile] : [])]);
// the files with changes: drafted, with a failed edit (not in the draft), or with text not sent yet
const unsaved = computed(() => [...new Set([...changed.value, ...failed.value, ...dirtyFiles.value])]);

// sent marks a field's text as what the next answer replaces, so the server's tidied value shows; it runs when the edit
// is sent, with the text it sends, and only while its template is still the open one
function sent(field: keyof LocalFields, text: string) {
  const path = openPath.value;
  return () => {
    if (openPath.value === path) synced.value = {...synced.value, [field]: text};
  };
}

// flush commits every unsent field of the open form and fleet.yaml's YAML; a locked file sends nothing
function flush() {
  for (const k of ['from', 'cpu', 'memory'] as const) {
    if (local.value[k] !== synced.value[k]) commitText(k);
  }
  if (local.value.run !== synced.value.run) commitRun();
  if (local.value.yaml !== synced.value.yaml) commitYaml();
  if (fleetDirty.value) commitFleetYaml();
}

async function closeClick() {
  if (await leave()) closeForm();
}
async function switchTab(to: 'form' | 'yaml') {
  if (to !== tab.value && await leave()) tab.value = to;
}
async function toggleFleetYaml() {
  if (fleetYaml.value) {
    commitFleetYaml();
    if (!await settle() || fleetDirty.value) return; // the view stays with its text and error
  }
  fleetYaml.value = !fleetYaml.value;
}

// leave sends the open form's unsent fields and waits for them: the form closes or changes only once all of them
// applied and nothing in it is unsent; else it stays open with its lock and error
async function leave(): Promise<boolean> {
  if (!formLock.value) flush();
  await settle();
  return !formLock.value && !formDirty.value;
}

function commitText(field: 'from' | 'cpu' | 'memory') {
  if (formLock.value) return; // nothing is sent or marked sent while the file is locked
  const f = form.value;
  const was = f ? f[field] : '';
  if (local.value[field].trim() === (was ?? '')) { // only spaces differ: nothing to send, and nothing left unsent
    local.value = {...local.value, [field]: was ?? ''};
    synced.value = {...synced.value, [field]: was ?? ''};
    return;
  }
  setField({from: 'image.from', cpu: 'resources.cpu', memory: 'resources.memory'}[field], local.value[field], sent(field, local.value[field]));
}
function commitRun() {
  if (formLock.value) return;
  const lines = local.value.run.split('\n').map((l) => l.trim()).filter(Boolean);
  if (lines.join('\n') === (form.value?.run ?? []).join('\n')) {
    local.value = {...local.value, run: lines.join('\n')};
    synced.value = {...synced.value, run: lines.join('\n')};
    return;
  }
  setList('image.run', lines, sent('run', local.value.run));
}
function commitYaml() {
  if (formLock.value) return;
  if (local.value.yaml === contentOf(openPath.value)) {
    synced.value = {...synced.value, yaml: local.value.yaml};
    return;
  }
  edit(openPath.value, [], local.value.yaml, false, sent('yaml', local.value.yaml));
}
function toggleEvent(ev: string, on: boolean) {
  const have = form.value?.events ?? [];
  setList('takes-jobs-from.events', props.data.events.filter((e) => e === ev ? on : have.includes(e)));
}

function discard() {
  store({});
  editErrors.value = {};
  fleetSynced.value = heads[fleetFile]?.content ?? '';
  fleetText.value = fleetSynced.value;
  views.value = Object.fromEntries(ed.files.map((f) => [f.path, f]));
  lastCounts.value = headCounts;
  stale.value = [];
  findings.value = [];
  proposeError.value = '';
  closeForm();
}

// forget drops the stored changes once the server has them: only those sent, so another tab's newer ones stay
function forget(snap: Changeset | null) {
  if (!snap || sameChangeset(loadChangeset(key), snap)) saveChangeset(key, {});
}

function cardSummary(name: string): [string, string] {
  const f = views.value[templatePath(name)]?.form;
  return f ? summary(f, summaryTexts) : ['', ''];
}
// a card is marked while it differs from production: its count or its file, saved in the draft or not
const countChanged = (name: string) => (counts.value[name] ?? 0) !== (prodCounts[name] ?? 0);
const cardChanged = (name: string) => countChanged(name) || contentOf(templatePath(name)) !== (prodHeads[templatePath(name)]?.content ?? null);
const cardNew = (name: string) => !prodHeads[templatePath(name)];

// clean sends the unsent fields and waits for every queued edit: true when they all applied and nothing is left unsent
async function clean(): Promise<boolean> {
  flush();
  return await settle() && !formDirty.value && !fleetDirty.value;
}

// call runs one of the bar's requests in the queue, behind any edit, and answers its JSON, or null with the error shown
async function call(send: () => Promise<Response>, onError?: (status: number, json: any) => boolean): Promise<any> {
  let out = null;
  await queue(async () => {
    proposeError.value = '';
    try {
      const resp = await send();
      const json = await resp.json();
      if (resp.ok) {
        out = json;
      } else if (!onError?.(resp.status, json)) {
        findings.value = json.errors ?? [];
        if (!json.errors) proposeError.value = json.errorMessage ?? resp.statusText;
      }
    } catch (err) { // shown by the bar and its dialogs, not as an edit's error
      proposeError.value = String(err);
    }
  });
  return out;
}

const draftBranch = bar.on === 'task' ? bar.branch : ''; // the server's name for the draft: "" is the doer's own

// saveDraft freezes the editor, sends what was typed and waits for it, then saves exactly those changes into the draft
// and opens it
async function saveDraft() {
  if (saving.value || !bar.can_save || refused.value || stale.value.length || saveBlocked.value) return;
  saving.value = true;
  try {
    if (!await clean() || !changed.value.length) return;
    const snap = {...drafts.value};
    const files = changedFiles(snap).map((path) => ({path, op: snap[path].op, content: snap[path].content, blob: snap[path].blob}));
    const out = await call(() => POST(`${props.data.draft_link}`, {data: {branch: draftBranch, head: bar.on === 'production' ? '' : bar.head, files}}), (status, json) => {
      if (status === 409 && json.stale && json.file) {
        stale.value = [json.file];
        return true;
      }
      return false;
    });
    if (!out) return;
    forget(snap);
    leaving.value = true;
    goTo(bar.on === 'production' ? bar.draft_link : bar.page_link);
  } catch (err) {
    proposeError.value = String(err);
  } finally {
    saving.value = false;
  }
}

async function discardDraft(): Promise<boolean> {
  const out = await call(() => POST(`${props.data.draft_link}/discard`, {data: {branch: draftBranch, head: bar.head}}));
  if (!out) return false;
  forget({...drafts.value}); // another tab's unsaved edits stay
  leaving.value = true;
  goTo(bar.draft_link);
  return true;
}

async function updateDraft(choices?: Record<string, string>): Promise<string[] | null> {
  if (!await clean() || unsaved.value.length) return null;
  let conflicts: string[] = [];
  const out = await call(() => POST(`${props.data.draft_link}/update`, {data: {branch: draftBranch, head: bar.head, choices}}), (status, json) => {
    if (status === 409 && json.conflicts) {
      conflicts = json.conflicts;
      return true;
    }
    return false;
  });
  if (out) {
    leaving.value = true;
    goTo(bar.page_link);
    return [];
  }
  return conflicts.length ? conflicts : null;
}

// checkPromote reads what the dialog shows for the draft as saved; the bar offers Promote only with nothing unsaved
async function checkPromote(): Promise<FleetCheck | null> {
  return call(() => GET(`${props.data.promote_link}?${new URLSearchParams({branch: draftBranch})}`));
}
let cardHead = ''; // the head a chat card's Promote asked for: the dialog never shows a later one

// pinned refuses a check of another head than the card's, with the notice why
function pinned(c: FleetCheck | null): FleetCheck | null {
  if (!c || !cardHead || c.head === cardHead) return c;
  cardHead = '';
  notice.value = t.card_moved;
  return null;
}

async function openPromote(pin = '') {
  if (!await clean() || unsaved.value.length) return;
  cardHead = pin;
  promoteError.value = '';
  promoteCheck.value = pinned(await checkPromote());
}

function closePromote() {
  promoteCheck.value = null;
  cardHead = '';
}

async function sendPromote(p: {note: string; confirm: string[]; reviewers: number[]; teams: number[]}) {
  const c = promoteCheck.value!;
  promoting.value = true;
  promoteError.value = '';
  try {
    const resp = await POST(props.data.promote_link, {data: {branch: draftBranch, head: c.head, base: c.base, ...p}});
    const json = await resp.json();
    if (resp.ok || (resp.status === 409 && json.behind)) { // behind: the page reloads to offer Update draft
      leaving.value = true;
      goTo(resp.ok ? json.redirect : bar.page_link);
      return;
    }
    if (resp.status === 422 && json.needs) { // the machine changed since the check: show what it needs now
      const again = await checkPromote();
      if (again) promoteCheck.value = pinned(again);
    }
    promoteError.value = resp.status === 409 && json.stale ? t.draft_changed : json.errorMessage ?? resp.statusText;
  } catch (err) {
    promoteError.value = String(err);
  } finally {
    promoting.value = false;
  }
}

function tryDraft() {
  tryDialog.value!.open({branch: bar.branch, template: tryTemplate(bar.changes, counts.value, prodCounts, templates.value), fixed: true});
}

// openAsked opens what a task's card in the chat asked for: Try (?try=1) or the Promote dialog (?promote=1), once
async function openAsked() {
  const u = new URL(window.location.href);
  const asked = u.searchParams.get('try') === '1' ? 'try' : u.searchParams.get('promote') === '1' ? 'promote' : '';
  if (!asked) return;
  const head = u.searchParams.get('head');
  for (const k of ['try', 'promote', 'head']) u.searchParams.delete(k);
  window.history.replaceState(window.history.state, '', u);
  if (bar.on === 'production' || !bar.changes.length) return;
  if (head && head !== bar.head) {
    notice.value = t.card_moved;
    return;
  }
  if (asked === 'try' && tryData) tryDraft();
  else if (asked === 'promote' && !bar.production_moved) await openPromote(head ?? '');
}

guardFleetUnload(() => !leaving.value && (unsaved.value.length > 0 || busy.value > 0));

onMounted(async () => { // a restored draft's form and problems come from the server, as they may have changed
  for (const path of Object.keys(drafts.value)) {
    if (drafts.value[path].op !== 'delete' && !stale.value.includes(path)) edit(path, [], drafts.value[path].content);
  }
  await openAsked();
  const prefill = readPrefill(window.location.search);
  if (!prefill || refused.value || readOnly) return;
  if (!await settle() || stale.value.length || fleetBroken.value) { // kept in the address, so a reload tries again
    notice.value = fmt(t.prefill_wait, prefill.label);
    return;
  }
  await applyPrefill(prefill);
  if (!await settle()) return; // a failed edit shows Retry, and the address keeps the request for a reload
  const u = new URL(window.location.href);
  u.searchParams.delete('label');
  u.searchParams.delete('labels');
  window.history.replaceState(window.history.state, '', u);
});
</script>

<template>
  <div class="fl-stack" :aria-busy="busy > 0">
    <div v-if="bar.read_only" class="fl-save fl-readonly tw-mt-0" data-testid="fleet-read-only">
      <SvgIcon name="octicon-lock" :size="12"/>
      <span class="tw-flex-1">{{ bar.read_only === 'production' ? t.read_only_production : fmt(t.read_only_task, bar.task?.agent ?? '') }}</span>
      <a v-if="bar.read_only === 'production'" class="fl-btn fl-sm" :href="bar.draft_link">{{ t.open_draft }}</a>
    </div>
    <div v-if="tried" class="fl-ok fl-row fl-top tw-mb-0" data-testid="fleet-tried">
      <span class="tw-flex-1"><a :href="data.status_link">{{ t.try_started }}</a></span>
      <button type="button" class="fl-x fl-faint" :aria-label="t.close" @click="tried = false"><SvgIcon name="octicon-x" :size="12"/></button>
    </div>
    <div v-if="refused" class="fl-card fl-bad"><div class="fl-b">{{ refused }}</div></div>
    <div v-if="stale.length" class="fl-card fl-pend">
      <div class="fl-b fl-row">
        <span>{{ fmt(t.stale, stale.join(', '), ed.branch) }}</span><span class="tw-flex-1"/>
        <button type="button" class="fl-btn fl-sm" @click="discard">{{ t.discard }}</button>
      </div>
    </div>

    <div class="fl-card">
      <div class="fl-h">{{ t.templates_title }}<span class="tw-flex-1"/><span class="fl-hint"><button type="button" class="fl-hintlink" :aria-pressed="fleetYaml" :title="t.fleet_yaml_title" @click="toggleFleetYaml">runners/fleet.yaml</button> · {{ t.count_rule }}</span></div>
      <div class="fl-b">
        <div class="fl-total">
          <span>{{ t.total_label }} <b>{{ total }}</b> {{ fmt(t.total_of, maxTotal) }}</span>
          <span class="fl-bar"><i class="fl-f" :style="{width: `${(total / maxTotal * 100).toFixed(1)}%`}"/></span>
          <span class="tw-flex-1"/>
          <button v-if="!addCard && !refused" type="button" class="fl-addl" :disabled="frozen || !!lockOf(fleetFile)" :title="lockOf(fleetFile) || undefined" @click="startAdding">{{ t.add_template }}</button>
        </div>
        <div v-if="notice" class="fl-err fl-top" data-testid="fleet-prefill-notice">{{ notice }}</div>
        <div v-if="fleetBroken" class="fl-err fl-row fl-top">
          <span>{{ t.fleet_broken }}</span><span class="tw-flex-1"/>
          <button v-if="!fleetYaml" type="button" class="fl-btn fl-sm" @click="fleetYaml = true">{{ t.fleet_fix }}</button>
        </div>
        <template v-if="fleetBroken || fleetYaml">
          <div v-for="p in fleetProblems" :key="p.message" class="fl-err fl-mono">{{ p.file }}{{ p.line ? `:${p.line}` : '' }} {{ p.field ? `${p.field}: ` : '' }}{{ p.message }}</div>
        </template>
        <template v-else>
          <div v-for="p in countProblems['']" :key="p.message" class="fl-err">{{ p.file }}:{{ p.line }} {{ p.message }}</div>
        </template>
        <textarea
          v-if="fleetYaml" v-model="fleetText" class="fl-in fl-mono fl-yaml" aria-label="runners/fleet.yaml" spellcheck="false"
          :disabled="frozen || !!lockOf(fleetFile)" @blur="commitFleetYaml"
        />
        <div v-if="editErrors[fleetFile]" class="fl-err fl-row fl-top">
          <span data-testid="fleet-yaml-error">{{ editErrors[fleetFile].message }}</span><span class="tw-flex-1"/>
          <button type="button" class="fl-btn fl-sm" :disabled="frozen" @click="retryEdit(fleetFile)">{{ t.retry }}</button>
          <button type="button" class="fl-btn fl-sm" :disabled="frozen" @click="dropEdit(fleetFile)">{{ t.drop_edit }}</button>
        </div>
        <div class="fl-cnt4">
          <div
            v-for="name in templates" :key="name" class="fl-cc" :class="{on: cardChanged(name) || open === name}" role="button" tabindex="0"
            :aria-expanded="open === name" @click="openTemplate(name)" @keydown.enter.self="openTemplate(name)"
          >
            <div class="fl-t">
              <b>{{ name }}</b><span v-if="cardChanged(name)" class="fl-cdot"/><span v-if="cardNew(name) && bar.on !== 'production'" class="fl-tag fl-tag-new">{{ t.new_tag }}</span><span class="tw-flex-1"/>
              <span class="fl-chips"><span v-for="l in views[templatePath(name)]?.form?.labels ?? []" :key="l" class="fl-chip">{{ l }}</span></span>
            </div>
            <div class="fl-row">
              <span class="fl-ctr" :title="lockOf(fleetFile)" :class="{'fl-changed': countChanged(name)}" @click.stop>
                <button type="button" :aria-label="fmt(t.fewer, name)" :disabled="frozen || !!refused || fleetBroken || !!lockOf(fleetFile) || !canCount(counts, name, (counts[name] ?? 0) - 1)" @click="setCount(name, (counts[name] ?? 0) - 1)">−</button>
                <b :aria-label="fmt(t.count_of, name)">{{ counts[name] ?? 0 }}</b>
                <button type="button" :aria-label="fmt(t.more, name)" :disabled="frozen || !!refused || fleetBroken || !!lockOf(fleetFile) || !canCount(counts, name, (counts[name] ?? 0) + 1)" @click="setCount(name, (counts[name] ?? 0) + 1)">+</button>
              </span>
              <span v-if="prodHeads[templatePath(name)] && countChanged(name)" class="fl-faint tw-text-[10.5px]">{{ fmt(t.was, prodCounts[name] ?? 0) }}</span>
            </div>
            <div class="fl-sum">{{ cardSummary(name)[0] }}<br>{{ cardSummary(name)[1] }}</div>
            <div v-for="p in countProblems[name]" :key="p.message" class="fl-err">{{ p.message }}</div>
          </div>
          <button v-if="addCard && !refused" type="button" class="fl-cc fl-add" :disabled="frozen || !!lockOf(fleetFile)" :title="lockOf(fleetFile) || undefined" @click="startAdding">
            <SvgIcon name="octicon-plus" :size="12"/> {{ t.add_template_card }}
          </button>
        </div>
      </div>
    </div>

    <div v-if="open || adding" class="fl-card">
      <div class="fl-h fl-form-h">
        <b>{{ open || t.new_template }}</b>
        <span class="fl-hint">{{ isNew || adding ? `${t.new} · ` : '' }}{{ open ? openPath : '' }}</span>
        <span class="tw-flex-1"/>
        <span v-if="open" class="fl-seg" role="tablist">
          <button type="button" role="tab" :class="{on: tab === 'form'}" :aria-selected="tab === 'form'" :disabled="!form" @click="switchTab('form')">{{ t.form_tab }}</button>
          <button type="button" role="tab" :class="{on: tab === 'yaml'}" :aria-selected="tab === 'yaml'" @click="switchTab('yaml')">{{ t.yaml_tab }}</button>
        </span>
        <button v-if="open" type="button" class="fl-btn fl-sm fl-dng" :disabled="frozen || !!formLock || !!lockOf(fleetFile)" :title="formLock || lockOf(fleetFile) || undefined" @click="deleteTemplate"><SvgIcon name="octicon-trash" :size="12"/> {{ t.delete }}</button>
        <button type="button" class="fl-x" :aria-label="t.close" @click="closeClick"><SvgIcon name="octicon-x" :size="12"/></button>
      </div>
      <div class="fl-b">
        <div v-if="editError" class="fl-err">{{ editError }}</div>
        <div v-if="formLock" class="fl-err fl-row fl-top">
          <span data-testid="form-edit-error">{{ formLock }}</span><span class="tw-flex-1"/>
          <button type="button" class="fl-btn fl-sm" :disabled="frozen" @click="retryEdit(openPath)">{{ t.retry }}</button>
          <button type="button" class="fl-btn fl-sm" :disabled="frozen" @click="dropEdit(openPath)">{{ t.drop_edit }}</button>
        </div>
        <div v-for="p in problems['']" :key="p.message" class="fl-err">{{ p.file }}:{{ p.line }} {{ p.message }}</div>
        <template v-if="adding || (tab === 'form' && form)">
          <div class="fl-g2">
            <div>
              <label class="fl-lbl" for="fl-name">{{ t.name }}</label>
              <input id="fl-name" v-model="newName" class="fl-in fl-mono" :readonly="!adding && !isNew" :disabled="frozen || !!formLock" :title="formLock || undefined" @keydown.enter.prevent="commitName" @blur="commitName">
              <div v-if="nameError" class="fl-err">{{ nameError }}</div>
            </div>
            <div v-if="form">
              <span class="fl-lbl">{{ t.labels }}</span>
              <FleetChips :items="form.labels ?? []" :add="t.add_label" :label="t.labels" :remove="t.remove" :disabled="frozen || !!formLock" :title="formLock || undefined" @change="setList('labels', $event)"/>
              <div v-for="p in problems.labels" :key="p.message" class="fl-err">{{ p.message }}</div>
            </div>
          </div>
          <template v-if="form">
            <div class="fl-sec">{{ t.image }} <span class="fl-hint">{{ t.image_hint }}</span></div>
            <div v-if="form.containerfile">
              <span class="fl-lbl">{{ t.containerfile }}</span>
              <div class="fl-in fl-mono"><a :href="`${ed.repo_link}/src/branch/${ed.branch}/runners/templates/${open}/${form.containerfile}`">runners/templates/{{ open }}/{{ form.containerfile }}</a></div>
              <div class="fl-pnote tw-mt-1">{{ t.containerfile_note }}</div>
            </div>
            <template v-else>
              <div class="fl-g2">
                <div>
                  <label class="fl-lbl" for="fl-from">{{ t.from }}</label>
                  <input id="fl-from" v-model="local.from" class="fl-in fl-mono" :disabled="frozen || !!formLock" :title="formLock || undefined" @keydown.enter.prevent="commitText('from')" @blur="commitText('from')">
                  <div v-for="p in problems['image.from']" :key="p.message" class="fl-err">{{ p.message }}</div>
                </div>
                <div>
                  <span class="fl-lbl">{{ t.packages_label }}</span>
                  <FleetChips :items="form.packages ?? []" :add="t.add_package" :label="t.packages_label" :remove="t.remove" :disabled="frozen || !!formLock" :title="formLock || undefined" @change="setList('image.packages', $event)"/>
                  <div v-for="p in problems['image.packages']" :key="p.message" class="fl-err">{{ p.message }}</div>
                </div>
              </div>
              <div>
                <label class="fl-lbl" for="fl-run">{{ t.run }} <span class="fl-faint">{{ t.run_hint }}</span></label>
                <textarea id="fl-run" v-model="local.run" class="fl-in fl-mono fl-run" rows="2" :disabled="frozen || !!formLock" :title="formLock || undefined" @blur="commitRun"/>
                <div v-for="p in problems['image.run']" :key="p.message" class="fl-err">{{ p.message }}</div>
              </div>
            </template>
            <div class="fl-sec">{{ t.resources }}</div>
            <div class="fl-g3">
              <div>
                <label class="fl-lbl" for="fl-cpu">{{ t.cpus_label }}</label>
                <input id="fl-cpu" v-model="local.cpu" class="fl-in" placeholder="2" :disabled="frozen || !!formLock" :title="formLock || undefined" @keydown.enter.prevent="commitText('cpu')" @blur="commitText('cpu')">
                <div v-for="p in problems['resources.cpu']" :key="p.message" class="fl-err">{{ p.message }}</div>
              </div>
              <div>
                <label class="fl-lbl" for="fl-memory">{{ t.memory }}</label>
                <input id="fl-memory" v-model="local.memory" class="fl-in" placeholder="3G" :disabled="frozen || !!formLock" :title="formLock || undefined" @keydown.enter.prevent="commitText('memory')" @blur="commitText('memory')">
                <div v-for="p in problems['resources.memory']" :key="p.message" class="fl-err">{{ p.message }}</div>
              </div>
              <div>
                <span class="fl-lbl">{{ t.lifetime }}</span>
                <span class="fl-seg tw-flex" role="radiogroup" :aria-label="t.lifetime">
                  <button
                    v-for="l in ['per-job', 'long-lived']" :key="l" type="button" role="radio" class="tw-flex-1" :class="{on: (form.lifetime || 'per-job') === l}"
                    :aria-checked="(form.lifetime || 'per-job') === l" :disabled="frozen || !!formLock" :title="formLock || undefined" @click="(form.lifetime || 'per-job') !== l && setField('lifetime', l)"
                  >{{ l }}</button>
                </span>
              </div>
            </div>
            <div class="fl-sec"><SvgIcon name="octicon-lock" :size="12"/> {{ t.restricted_title }} <span class="fl-hint">{{ t.restricted_hint }}</span></div>
            <div class="fl-g2">
              <div>
                <span class="fl-lbl">{{ t.repos }}</span>
                <FleetChips :items="form.repos ?? []" :add="t.add_repo" :label="t.repos" :remove="t.remove" :disabled="frozen || !!formLock" :title="formLock || undefined" @change="setList('repos', $event)"/>
                <div v-for="p in problems.repos" :key="p.message" class="fl-err">{{ p.message }}</div>
              </div>
              <div>
                <span class="fl-lbl">{{ t.refs }} <span class="fl-faint">{{ t.refs_hint }}</span></span>
                <FleetChips :items="form.refs ?? []" :add="t.add_ref" :label="t.refs" :remove="t.remove" :empty="t.any_ref" mono :disabled="frozen || !!formLock" :title="formLock || undefined" @change="setList('takes-jobs-from.refs', $event)"/>
                <div v-for="p in problems['takes-jobs-from.refs']" :key="p.message" class="fl-err">{{ p.message }}</div>
              </div>
            </div>
            <div>
              <span class="fl-lbl">{{ t.events }}</span>
              <div class="fl-evs">
                <label v-for="ev in data.events" :key="ev" class="fl-cb">
                  <input type="checkbox" :checked="(form.events ?? []).includes(ev)" :disabled="frozen || !!formLock" :title="formLock || undefined" @change="toggleEvent(ev, ($event.target as HTMLInputElement).checked)">
                  <span class="fl-mono tw-text-[11px]">{{ ev }}</span>
                </label>
              </div>
              <div v-for="p in problems['takes-jobs-from.events']" :key="p.message" class="fl-err">{{ p.message }}</div>
            </div>
            <div class="fl-g2">
              <div>
                <span class="fl-lbl">{{ t.secrets }}</span>
                <FleetChips :items="form.secrets ?? []" :add="t.add_secret" :label="t.secrets" :remove="t.remove" mono :disabled="frozen || !!formLock" :title="formLock || undefined" @change="setList('secrets', $event)"/>
                <div v-for="p in problems.secrets" :key="p.message" class="fl-err">{{ p.message }}</div>
              </div>
              <div>
                <span class="fl-lbl">{{ t.cache }} <span class="fl-faint">{{ t.cache_hint }}</span></span>
                <div class="fl-in" :class="{'fl-ph': !form.cache?.length, 'fl-mono': form.cache?.length}">{{ form.cache?.length ? form.cache.join(', ') : t.cache_none }}</div>
                <div v-for="p in problems.cache" :key="p.message" class="fl-err">{{ p.message }}</div>
              </div>
            </div>
          </template>
        </template>
        <template v-else-if="open">
          <div v-if="!form" class="fl-pnote">{{ t.yaml_only }}</div>
          <textarea v-model="local.yaml" class="fl-in fl-mono fl-yaml" :aria-label="openPath" spellcheck="false" :disabled="frozen || !!formLock" :title="formLock || undefined" @blur="commitYaml"/>
        </template>
      </div>
    </div>

    <div v-if="findings.length || proposeError" class="fl-card fl-bad">
      <div class="fl-b">
        <div v-if="proposeError">{{ proposeError }}</div>
        <template v-if="findings.length">
          <div>{{ t.fix_first }}</div>
          <div v-for="f in findings" :key="f.file + f.field + f.message" class="fl-mono tw-text-[11px]">{{ f.file }}{{ f.line ? `:${f.line}` : '' }} {{ f.field }}: {{ f.message }}</div>
        </template>
      </div>
    </div>

    <FleetDraftBar
      :bar="bar" :texts="t" :unsaved="readOnly ? [] : unsaved" :save-blocked="saveBlocked" :save-off="Boolean(refused) || stale.length > 0"
      :frozen="busy > 0 || saving || leaving || promoteCheck !== null"
      :saving="saving" :can-try="Boolean(tryData)" :error="proposeError" :discard-draft="discardDraft" :update="updateDraft"
      @discard="discard" @save="saveDraft" @try="tryDraft" @promote="openPromote()"
    />
    <FleetPromoteDialog :check="promoteCheck" :texts="t" :sending="promoting" :error="promoteError" @send="sendPromote" @close="closePromote"/>
    <FleetTrialDialog v-if="tryData" ref="tryDialog" :data="tryData" @started="tried = true"/>
  </div>
</template>
