<script setup lang="ts">
import {computed, nextTick, onMounted, ref, watch, watchEffect} from 'vue';
import {POST} from '../modules/fetch.ts';
import {leavePage, useChangeset} from './pipelineDraft.ts';
import PipelineSecretInput from './PipelineSecretInput.vue';
import {format, isMCPServerPath, isNodeFilePath, isPipelinePath, newFileEntries, nodeKinds, nodeSummary, withEntries, type FileEntry, type NodeRow, type SecretName} from './PipelineNodeEditor.utils.ts';

type FilesData = {
  repo: string; branch: string; files_link: string; file_link: string; node_link: string; files: string[];
  nodes: NodeRow[]; node_files: number; texts: Record<string, string>;
  starts_on?: {choices: string[]; branch: string}; // on a code repository's tab: "What starts it?" for a new pipeline
  code?: string; // that code repository, which the answer's push names
  secret_hint: string; // where + Add server's secret comes from
  secret_names?: SecretName[]; // secret names + Add server may suggest
};
const props = defineProps<{data: FilesData; page: HTMLElement}>();
const t = props.data.texts;
const cs = useChangeset(props.data.repo, props.data.branch);
const current = new URLSearchParams(window.location.search).get('file') ?? '';

// the files a copy may start from: the branch's, then the new ones
const sources = computed(() => {
  const files = cs.files.value;
  const gone = new Set(Object.entries(files).flatMap(([p, f]) => f.op === 'delete' ? [p] : f.from ? [f.from] : []));
  const added = Object.keys(files).filter((p) => (files[p].op === 'create' || files[p].op === 'rename') && !props.data.files.includes(p) && isPipelinePath(p));
  return [...props.data.files, ...added].filter((p) => !gone.has(p));
});

type Ask = {copy: boolean; name: string; from: string; source: string; error: string; sending: boolean; startsOn: string}; // from: blank, copy or a node kind
const startsOn = props.data.starts_on;
const openFile = current || props.page.querySelector('.pb-f.on[data-path]')?.getAttribute('data-path') || ''; // the page opens its first file without ?file=
// a node file's page, its back link naming the file open here
const nodeLink = (path: string) => props.data.node_link.replace('{path}', path.split('/').map(encodeURIComponent).join('/')) + (openFile ? `&file=${encodeURIComponent(openFile)}` : '');
const nodeAsk = computed(() => nodeKinds.includes(ask.value?.from ?? ''));
// picking a node kind moves the name into nodes/, where node files sit
function pickFrom(from: string) {
  const a = ask.value!;
  a.from = from;
  if (!nodeKinds.includes(from)) return;
  const base = a.name.trim().split('/').pop()!;
  a.name = !base || /^my-(agent|prompt|tool)\.yaml$/.test(base) ? `nodes/my-${from}.yaml` : `nodes/${base}`;
}
const ask = ref<Ask | null>(null);
const dialog = ref<HTMLDialogElement | null>(null);
const nameInput = ref<HTMLInputElement | null>(null);

async function open(source: string | null, kind = '', on = '') {
  if (ask.value) return;
  const copy = source !== null;
  const starts = startsOn?.choices.includes(on) ? on : startsOn?.choices[0] ?? ''; // Publish's Make one asks for before_publishing
  ask.value = {copy, name: copy ? source.replace(/\.ya?ml$/, '-copy.yaml') : '', from: copy ? 'copy' : 'blank', source: source ?? sources.value[0] ?? '', error: '', sending: false, startsOn: starts};
  if (kind) pickFrom(kind); // Add nodes' blank node
  await nextTick();
  dialog.value!.showModal();
  nameInput.value!.focus();
}
function close() {
  if (ask.value?.sending) return;
  dialog.value?.close();
  ask.value = null;
}

// create asks the server for the new file's draft, behind the page's queued edits, and opens its page
function create() {
  const a = ask.value!;
  const name = a.name.trim();
  const source = a.from === 'copy' ? a.source : '';
  const kind = nodeKinds.includes(a.from) ? a.from : '';
  a.sending = true;
  a.error = '';
  let to = ''; // the new file's page opens once its request is out of the queue, so the editors see nothing in flight
  cs.queue(async (live) => {
    try {
      const drafts = Object.fromEntries(Object.entries(cs.files.value).map(([p, f]) => [p, {op: f.op, from: f.from, content: f.content}]));
      const starts = !source && !kind ? a.startsOn : ''; // a copy keeps the copied file's on:
      const resp = await POST(props.data.files_link, {data: {branch: props.data.branch, op: source ? 'copy' : 'create', path: name, source, kind, drafts, starts_on: starts, code: props.data.code}});
      const json = await resp.json();
      if (!live()) return;
      if (!resp.ok) {
        a.error = json.errorMessage ?? resp.statusText;
        return;
      }
      cs.set(withEntries(cs.files.value, json.entries as Record<string, FileEntry>));
      if (!cs.storable.value) {
        cs.put(name, null);
        a.error = t.no_storage;
        return;
      }
      to = kind ? nodeLink(name) : props.data.file_link + encodeURIComponent(name);
    } catch (err) {
      a.error = String(err);
    } finally {
      a.sending = false;
    }
  }).then(() => {
    if (to) leavePage(to);
  });
}

// the server-rendered list shows the branch's files: new and renamed ones go in among them, each under its folder, a
// renamed file's old row hides and a deleted file's is struck through
const list = props.page.querySelector<HTMLElement>('.pb-file-list[data-pb-own]');
function tag(cls: string, text: string): HTMLElement {
  const el = document.createElement('span');
  el.className = `pb-ftag ${cls}`;
  el.textContent = text;
  return el;
}
function drawNewFiles() {
  if (!list) return;
  for (const el of list.querySelectorAll('[data-pb-new], .pb-f > .pb-n > .pb-ftag:not([data-pb-file-tag])')) el.remove();
  for (const row of list.querySelectorAll<HTMLElement>('.pb-f[data-path]')) {
    const f = cs.files.value[row.getAttribute('data-path')!];
    const away = Object.values(cs.files.value).some((x) => x.from === row.getAttribute('data-path'));
    row.classList.toggle('tw-hidden', away);
    row.classList.toggle('pb-f-gone', f?.op === 'delete');
    if (f?.op === 'delete') row.querySelector('.pb-n')!.append(tag('pb-ftag-del', t.deleted_tag));
    else if (f && cs.live) row.querySelector('.pb-n')!.append(tag('pb-ftag-unsaved', t.unsaved_tag)); // kept for this person only
  }
  for (const {path, folder, base, from, header} of newFileEntries(cs.files.value, (f) => Boolean(list.querySelector(`.pb-folder[data-folder="${CSS.escape(f)}"], .pb-f[data-folder="${CSS.escape(f)}"]`)))) {
    const after = Array.from(list.querySelectorAll<HTMLElement>(`.pb-f[data-folder="${CSS.escape(folder)}"]`)).pop();
    const before = folder === '' ? list.firstElementChild : Array.from(list.querySelectorAll<HTMLElement>('.pb-folder')).find((h) => h.getAttribute('data-folder')! > folder) ?? null;
    const els: HTMLElement[] = [];
    if (header) {
      const h = document.createElement('div');
      h.className = 'pb-folder';
      h.setAttribute('data-folder', folder);
      h.setAttribute('data-pb-new', '');
      h.textContent = `${folder}/`;
      els.push(h);
    }
    const a = document.createElement('a');
    a.className = `pb-f${path === current ? ' on' : ''}`;
    a.href = props.data.file_link + encodeURIComponent(path);
    a.setAttribute('data-filter', `${path} ${base}`);
    a.setAttribute('data-folder', folder);
    a.setAttribute('data-pb-new', '');
    const n = a.appendChild(document.createElement('span'));
    n.className = 'pb-n';
    n.appendChild(document.createElement('span')).className = 'pb-dot';
    const name = n.appendChild(document.createElement('span'));
    name.className = 'tw-font-mono';
    name.textContent = base;
    n.append(from ? tag('pb-ftag-ren', t.renamed_tag) : tag('pb-ftag-new', t.new_tag));
    if (cs.live) n.append(tag('pb-ftag-unsaved', t.unsaved_tag));
    if (from) a.appendChild(document.createElement('small')).textContent = format(t.renamed_from, from);
    els.push(a);
    if (after) after.after(...els);
    else if (before) before.before(...els);
    else list.append(...els);
  }
}
// + Add server: a server file from its address and the secret it signs in with, in the changes, then its page
type ServerAsk = {name: string; url: string; secret: string; description: string; error: string; sending: boolean};
const server = ref<ServerAsk | null>(null);
const serverDialog = ref<HTMLDialogElement | null>(null);
const serverName = ref<HTMLInputElement | null>(null);
const mcpAdd = props.page.querySelector('#pb-mcp-add');
async function openServer() {
  if (server.value) return;
  server.value = {name: '', url: '', secret: '', description: '', error: '', sending: false};
  await nextTick();
  serverDialog.value!.showModal();
  serverName.value!.focus();
}
const typeSecret = (e: Event) => server.value!.secret = (e.target as HTMLInputElement).value;
function closeServer() {
  if (server.value?.sending) return;
  serverDialog.value?.close();
  server.value = null;
}
function addServer() {
  const a = server.value!;
  const path = `mcp/${a.name.trim()}.yaml`;
  a.sending = true;
  a.error = '';
  let to = '';
  cs.queue(async (live) => {
    try {
      const drafts = Object.fromEntries(Object.entries(cs.files.value).map(([p, f]) => [p, {op: f.op, from: f.from, content: f.content}]));
      const mcp = {url: a.url.trim(), description: a.description.trim(), secret: a.secret.trim()};
      const resp = await POST(props.data.files_link, {data: {branch: props.data.branch, op: 'create', path, mcp, drafts}});
      const json = await resp.json();
      if (!live()) return;
      if (!resp.ok) {
        a.error = json.errorMessage ?? resp.statusText;
        return;
      }
      cs.set(withEntries(cs.files.value, json.entries as Record<string, FileEntry>));
      if (!cs.storable.value) {
        cs.put(path, null);
        a.error = t.no_storage;
        return;
      }
      to = nodeLink(path);
    } catch (err) {
      a.error = String(err);
    } finally {
      a.sending = false;
    }
  }).then(() => {
    if (to) leavePage(to);
  });
}

// MCP servers: a deleted server's row is struck through, a renamed-away one hides, new and renamed ones go in by name
const serverList = props.page.querySelector<HTMLElement>('.pb-mcp-list');
function drawServers() {
  if (!serverList) return;
  for (const el of serverList.querySelectorAll('[data-pb-new], .pb-f > .pb-n > .pb-ftag')) el.remove();
  const files = cs.files.value;
  const away = new Set(Object.values(files).flatMap((f) => f.from ? [f.from] : []));
  for (const row of serverList.querySelectorAll<HTMLElement>('.pb-f[data-mcp-path]')) {
    const path = row.getAttribute('data-mcp-path')!;
    row.classList.toggle('tw-hidden', away.has(path));
    row.classList.toggle('pb-f-gone', files[path]?.op === 'delete');
    if (files[path]?.op === 'delete') row.querySelector('.pb-n')!.append(tag('pb-ftag-del', t.deleted_tag));
  }
  const added = Object.keys(files).filter((p) => isMCPServerPath(p) && (files[p].op === 'create' || files[p].op === 'rename')).sort();
  for (const path of added) {
    const meta = files[path].server;
    const name = path.slice('mcp/'.length, -'.yaml'.length);
    const a = document.createElement('a');
    a.className = 'pb-f';
    a.href = nodeLink(path);
    a.title = path;
    a.setAttribute('data-filter', `${path} ${meta?.description ?? ''}`);
    a.setAttribute('data-pb-new', '');
    const n = a.appendChild(document.createElement('span'));
    n.className = 'pb-n';
    n.appendChild(document.createElement('span')).className = `pb-dot pb-dot-${meta?.problem ? 'broken' : 'mcp'}`;
    const label = n.appendChild(document.createElement('span'));
    label.className = 'tw-font-mono';
    label.textContent = name;
    n.append(files[path].from ? tag('pb-ftag-ren', t.renamed_tag) : tag('pb-ftag-new', t.new_tag));
    const small = a.appendChild(document.createElement('small'));
    small.textContent = files[path].from ? format(t.renamed_from, files[path].from!) : meta?.problem ? t.server_problem : meta?.description ?? '';
    if (meta?.problem) small.className = 'pb-broken';
    const before = Array.from(serverList.querySelectorAll<HTMLElement>('.pb-f[data-mcp-path]')).find((row) => row.querySelector('.tw-font-mono')!.textContent! > name);
    serverList.insertBefore(a, before ?? null);
  }
}

// Your nodes: a deleted or renamed-away node file's row hides, new and renamed ones go in by kind and name
const nodeList = props.page.querySelector<HTMLElement>('.pb-node-list');
function drawNodeFiles() {
  if (!nodeList) return;
  for (const el of nodeList.querySelectorAll('[data-pb-new]')) el.remove();
  const files = cs.files.value;
  const away = new Set(Object.entries(files).flatMap(([p, f]) => f.op === 'delete' ? [p] : f.from ? [f.from] : []));
  for (const row of nodeList.querySelectorAll<HTMLElement>('.pb-f[data-node-path]')) row.classList.toggle('tw-hidden', away.has(row.getAttribute('data-node-path')!));
  const added = Object.keys(files).filter((p) => isNodeFilePath(p) && (files[p].op === 'create' || files[p].op === 'rename')).sort();
  for (const path of added) {
    const kind = files[path].node?.valid ? files[path].node!.kind ?? '' : '';
    const name = path.slice('nodes/'.length).replace(/\.ya?ml$/, '');
    const a = document.createElement('a');
    a.className = 'pb-f';
    a.href = nodeLink(path);
    a.title = path;
    a.setAttribute('data-filter', `${path} ${name}`);
    a.setAttribute('data-pb-new', '');
    const n = a.appendChild(document.createElement('span'));
    n.className = 'pb-n';
    n.appendChild(document.createElement('span')).className = `pb-dot pb-dot-${kind || 'broken'}`;
    const label = n.appendChild(document.createElement('span'));
    label.className = 'tw-font-mono';
    label.textContent = name;
    n.append(files[path].from ? tag('pb-ftag-ren', t.renamed_tag) : tag('pb-ftag-new', t.new_tag));
    a.appendChild(document.createElement('small')).textContent = files[path].from ? format(t.renamed_from, files[path].from!) : format(t.node_used_none, kind);
    const rank = (k: string) => (nodeKinds.includes(k) ? nodeKinds.indexOf(k) : nodeKinds.length);
    const before = Array.from(nodeList.querySelectorAll<HTMLElement>('.pb-f[data-node-path]')).find((row) => {
      const k = /pb-dot-(\w+)/.exec(row.querySelector('.pb-dot')!.className)![1];
      return rank(k) > rank(kind) || rank(k) === rank(kind) && row.querySelector('.tw-font-mono')!.textContent! > name;
    });
    nodeList.insertBefore(a, before ?? null);
  }
  // the line under the rows follows the changes once a node file is among them
  const summary = props.page.querySelector<HTMLElement>('.pb-nsum');
  if (!summary || !Object.entries(files).some(([p, f]) => isNodeFilePath(p) || f.from && isNodeFilePath(f.from))) return;
  summary.textContent = nodeSummary(props.data.nodes, props.data.node_files, files, t);
  summary.classList.toggle('tw-hidden', !summary.textContent);
}
watch(cs.files, drawNewFiles);
watch(cs.files, drawNodeFiles);
watch(cs.files, drawServers);
watch(cs.copyOf, (source) => {
  if (source === null) return;
  cs.copyOf.value = null;
  open(source);
});
// every New pipeline button on the page opens this one dialog
const newButtons = Array.from(props.page.querySelectorAll<HTMLButtonElement>('[data-pb-new-file]'));
watchEffect(() => {
  for (const b of newButtons) b.disabled = cs.busy.value > 0;
});
onMounted(() => {
  for (const b of newButtons) b.addEventListener('click', () => open(null));
  props.page.addEventListener('pb-new-file', (e) => cs.busy.value === 0 && open(null, (e as CustomEvent<string>).detail));
  const url = new URL(window.location.href);
  if (url.searchParams.get('new') === '1') { // another linked repository's + New pipeline on a code repository's tab
    const on = url.searchParams.get('starts_on') ?? '';
    url.searchParams.delete('new');
    url.searchParams.delete('starts_on');
    window.history.replaceState(window.history.state, '', url);
    open(null, '', on);
  }
  drawNewFiles();
  drawNodeFiles();
  drawServers();
});
</script>

<template>
  <dialog v-if="ask" ref="dialog" class="pb-mbox" aria-labelledby="pb-new-h" @cancel.prevent="close">
    <form @submit.prevent="create">
      <div id="pb-new-h" class="pb-mbox-h">{{ ask.copy ? t.copy_title : nodeAsk ? t.new_node_title : t.new_title }}</div>
      <div class="pb-mbox-b">
        <div>
          <label class="pb-lbl" for="pb-new-name">{{ t.name }}</label>
          <input id="pb-new-name" ref="nameInput" v-model="ask.name" class="pb-in tw-font-mono" placeholder="deploy-staging.yaml" :disabled="ask.sending" required>
          <div class="pb-note">{{ nodeAsk ? t.node_name_hint : t.name_hint }}</div>
        </div>
        <div>
          <div class="pb-lbl">{{ t.start_from }}</div>
          <div class="pb-radios">
            <label><input :checked="ask.from === 'blank'" type="radio" name="pb-new-from" value="blank" :disabled="ask.sending" @change="pickFrom('blank')"> {{ t.blank }}</label>
            <label v-for="k in nodeKinds" :key="k"><input :checked="ask.from === k" type="radio" name="pb-new-from" :value="k" :disabled="ask.sending || ask.copy" @change="pickFrom(k)"> {{ t[`blank_${k}`] }}</label>
            <label>
              <input :checked="ask.from === 'copy'" type="radio" name="pb-new-from" value="copy" :disabled="ask.sending || !sources.length" @change="pickFrom('copy')"> {{ t.copy_of }}
              <select v-model="ask.source" class="pb-in tw-font-mono" :aria-label="t.copy_of" :disabled="ask.sending || !sources.length" @change="ask.from = 'copy'">
                <option v-for="f in sources" :key="f" :value="f">{{ f }}</option>
              </select>
            </label>
          </div>
        </div>
        <div v-if="startsOn && ask.from === 'blank'">
          <div class="pb-lbl">{{ t.starts_on }}</div>
          <div class="pb-radios">
            <label v-for="c in startsOn.choices" :key="c"><input v-model="ask.startsOn" type="radio" name="pb-new-starts" :value="c" :disabled="ask.sending"> {{ t[`starts_on_${c}`] }}</label>
          </div>
          <div class="pb-note">{{ t.starts_on_hint }}</div>
        </div>
        <div v-if="ask.error" class="pb-err">{{ ask.error }}</div>
        <div class="pb-row">
          <span class="tw-flex-1"/>
          <button type="button" class="pb-btn" :disabled="ask.sending" @click="close">{{ t.cancel }}</button>
          <button type="submit" class="pb-btn on" :disabled="ask.sending">{{ t.create }}</button>
        </div>
      </div>
    </form>
  </dialog>
  <Teleport v-if="mcpAdd" to="#pb-mcp-add">
    <button type="button" class="pb-addl pb-addrow" :disabled="cs.busy.value > 0" @click="openServer">{{ t.add_server }}</button>
  </Teleport>
  <dialog v-if="server" ref="serverDialog" class="pb-mbox" aria-labelledby="pb-server-h" @cancel.prevent="closeServer">
    <form @submit.prevent="addServer">
      <div id="pb-server-h" class="pb-mbox-h">{{ t.server_title }}</div>
      <div class="pb-mbox-b">
        <div>
          <label class="pb-lbl" for="pb-server-name">{{ t.server_name }}</label>
          <input id="pb-server-name" ref="serverName" v-model="server.name" class="pb-in tw-font-mono" placeholder="slack" :disabled="server.sending" required>
          <div class="pb-note">{{ format(t.server_name_hint, server.name.trim() || 'slack') }}</div>
        </div>
        <div>
          <label class="pb-lbl" for="pb-server-url">{{ t.server_url }} <span class="pb-faint">· {{ t.server_url_hint }}</span></label>
          <input id="pb-server-url" v-model="server.url" class="pb-in tw-font-mono" type="url" placeholder="https://mcp.example.com/mcp" :disabled="server.sending" required>
        </div>
        <div>
          <label class="pb-lbl" for="pb-server-secret">{{ t.server_secret }}</label>
          <PipelineSecretInput
            v-if="data.secret_names?.length" id="pb-server-secret" class="pb-in tw-font-mono" placeholder="SLACK_BOT_TOKEN" :names="data.secret_names"
            :value="server.secret" :disabled="server.sending" @input="typeSecret"
          />
          <input v-else id="pb-server-secret" v-model="server.secret" class="pb-in tw-font-mono" placeholder="SLACK_BOT_TOKEN" autocomplete="off" :disabled="server.sending">
          <div class="pb-note">{{ data.secret_hint }} {{ t.server_secret_note }}</div>
        </div>
        <div>
          <label class="pb-lbl" for="pb-server-description">{{ t.server_description }} <span class="pb-faint">· {{ t.optional }}</span></label>
          <input id="pb-server-description" v-model="server.description" class="pb-in" :disabled="server.sending">
        </div>
        <div v-if="server.error" class="pb-err" role="alert">{{ server.error }}</div>
        <div class="pb-row">
          <span class="tw-flex-1"/>
          <button type="button" class="pb-btn" :disabled="server.sending" @click="closeServer">{{ t.cancel }}</button>
          <button type="submit" class="pb-btn on" :disabled="server.sending">{{ t.add }}</button>
        </div>
      </div>
    </form>
  </dialog>
</template>
