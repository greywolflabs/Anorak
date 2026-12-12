<script lang="ts" setup>
import {onUnmounted, ref, shallowRef} from 'vue';
import {GET, POST} from '../modules/fetch.ts';
import {confirmModal} from '../features/comp/ConfirmModal.ts';
import {acpTileClass, formatText} from '../modules/acp-agents.ts';

// Site Administration → Agents' box of agents from the ACP list: services/anorak/acp_admin.go ACPAdminAgent
export type ACPAdminHost = {id: number, name: string, platform?: string, state: string, checked?: number};
export type ACPAdminAgent = {
  id: string, name: string, letter: string, version: string, list_version?: string, source: string, kind: string,
  pasted?: boolean, others?: number, mode?: string, sign_in?: string, added_by: string, added_unix: number, used_by: number, on: number, all: number, hosts: ACPAdminHost[],
};

const props = defineProps<{url: string, texts: Record<string, string>}>();
const agents = shallowRef<ACPAdminAgent[] | null>(null);
const open = shallowRef('');
const busy = shallowRef('');
const failed = shallowRef(false);
const updating = shallowRef('');
const updateFailed = shallowRef<Record<string, string>>({});
const editing = ref<{id: string, signIn: string, mode: string, error: string, saving?: boolean} | null>(null); // the row whose sign-in and mode change, deep for its inputs

const format = formatText;
const tileClass = acpTileClass;

const at = (unix: number) => new Date(unix * 1000).toISOString();
const platform = (p?: string) => (p ? props.texts[`platform_${p}`] ?? p : '');
const problem = (h: ACPAdminHost) => !['installed', 'off', 'pending'].includes(h.state);
const warn = (a: ACPAdminAgent) => a.hosts.some(problem);
const stateClass = (a: ACPAdminAgent) => (warn(a) ? 'acp-warn' : a.on ? 'acp-ok' : 'acp-off');
const moving = (a: ACPAdminAgent) => a.hosts.some((h) => h.state === 'pending' || h.state === 'installing');
const used = (n: number) => (n === 0 ? props.texts.used_none : n === 1 ? props.texts.used_one : format(props.texts.used_other, n));
const others = (n: number) => (n === 0 ? props.texts.others_none : n === 1 ? props.texts.others_one : format(props.texts.others_other, n));
const source = (a: ACPAdminAgent) => (a.kind === 'binary' ? format(props.texts.source_download, a.source) :
  `${format(a.kind === 'npm' ? props.texts.package_npm : props.texts.package_pypi, a.source)} · ${others(a.others ?? 0)}`);
const checksum = (a: ACPAdminAgent) => (a.pasted ? props.texts.checksum_admin : a.kind === 'npm' ? props.texts.checksum_npm : a.kind === 'pypi' ? props.texts.checksum_pypi : props.texts.checksum_list);

let refresh = 0;
let asked = 0; // requests for rows, numbered so an older answer never replaces a newer one
let shown = 0;
let loadFailed = false;
let reload = false; // a load asked for while an action ran, which runs when it ends
onUnmounted(() => clearTimeout(refresh));

// loads again while a host is still to say how an agent stands, so it turns installed by itself
function follow() {
  clearTimeout(refresh);
  if ((agents.value ?? []).some(moving)) refresh = window.setTimeout(load, 5000);
}

function show(n: number, rows: ACPAdminAgent[]) {
  if (n < shown) return false;
  shown = n;
  agents.value = rows;
  follow();
  return true;
}

async function load() {
  if (busy.value) {
    reload = true;
    return;
  }
  const n = ++asked;
  try {
    const resp = await GET(props.url);
    if (resp.ok) {
      show(n, (await resp.json()).agents);
      if (loadFailed) {
        loadFailed = false;
        failed.value = false;
      }
      return;
    }
  } catch {}
  if (n < shown) return; // newer rows show already
  loadFailed = true;
  failed.value = true;
  follow();
}

const wait = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

// waits for an update's check on a host, which pins the new version once it passes
async function followUpdate(a: ACPAdminAgent, id: number) {
  updating.value = a.id;
  updateFailed.value = {...updateFailed.value, [a.id]: ''};
  try {
    for (;;) {
      await wait(2000);
      const resp = await GET(`${props.url}/checks/${id}`);
      if (!resp.ok) throw new Error('poll');
      const c = await resp.json();
      if (c.state === 'done' || c.state === 'lapsed') {
        const problem = c.state === 'lapsed' ? 'lapsed' : c.result.problem ?? '';
        if (problem) updateFailed.value = {...updateFailed.value, [a.id]: props.texts[`check_${problem}`] ?? props.texts.check_failed};
        await load();
        return;
      }
    }
  } catch {
    failed.value = true;
  } finally {
    updating.value = '';
  }
}

async function act(a: ACPAdminAgent, what: 'retry' | 'delete' | 'update') {
  if (what === 'delete' && !await confirmModal({header: format(props.texts.remove_header, a.name), content: format(props.texts.remove_body, a.name), confirmButtonColor: 'red'})) return;
  busy.value = a.id;
  failed.value = false;
  loadFailed = false; // an error from here on is the action's, which a good load mustn't hide
  const n = ++asked;
  try {
    const resp = await POST(`${props.url}/${encodeURIComponent(a.id)}/${what}`);
    if (resp.ok) {
      if (what === 'update') followUpdate(a, (await resp.json()).id);
      else if (!show(n, (await resp.json()).agents)) reload = true; // a later answer showed first: fetch rows that have both
      return;
    }
  } catch {} finally {
    busy.value = '';
    if (reload) {
      reload = false;
      load();
    }
  }
  failed.value = true;
}

function startEdit(a: ACPAdminAgent) {
  editing.value = editing.value?.id === a.id ? null : {id: a.id, signIn: a.sign_in ?? '', mode: a.mode ?? '', error: ''};
}

async function saveEdit(a: ACPAdminAgent) {
  const e = editing.value!;
  const still = () => editing.value === e; // this very form: one cancelled and opened again is another
  e.saving = true; // locked until the answer, so it saves what the admin sees
  busy.value = a.id;
  failed.value = false;
  loadFailed = false;
  const n = ++asked;
  try {
    const form = new FormData();
    form.set('sign_in', e.signIn);
    form.set('mode', e.mode.trim());
    const resp = await POST(`${props.url}/${encodeURIComponent(a.id)}/edit`, {data: form});
    const body = await resp.json();
    if (resp.ok) {
      if (still()) editing.value = null;
      if (!show(n, body.agents)) reload = true;
    } else if (still()) {
      editing.value!.error = body.message ?? props.texts.error_failed;
    }
  } catch {
    if (still()) editing.value!.error = props.texts.error_failed;
  } finally {
    e.saving = false;
    busy.value = '';
    if (reload) {
      reload = false;
      load();
    }
  }
}

load();
</script>

<template>
  <h4 class="ui top attached header">{{ texts.title }}</h4>
  <div class="ui attached segment acp-agents">
    <p class="acp-desc">{{ texts.desc }}</p>
    <div v-for="a in agents ?? []" :key="a.id" class="acp-agent">
      <div class="acp-row">
        <span class="acp-tile" :class="tileClass(a.id)">{{ a.letter }}</span>
        <div class="acp-main">
          <b>{{ a.name }}</b> <span class="acp-dim acp-small">{{ a.version }}</span> <span class="acp-lbl acp-lbl-list">{{ texts.from_list }}</span>
          <span v-if="a.list_version" class="acp-lbl acp-lbl-basic">{{ format(texts.on_list, a.list_version) }}</span>
          <small>{{ source(a) }} · {{ checksum(a) }} · {{ format(texts.added_by, a.added_by) }} <relative-time :datetime="at(a.added_unix)" prefix=""/> · {{ used(a.used_by) }}<template v-if="a.mode"> · {{ format(texts.starts_in, a.mode) }}</template></small>
          <small v-if="updating === a.id" class="acp-note">{{ format(texts.updating, a.name) }}</small>
          <small v-if="updateFailed[a.id]" class="acp-err">{{ updateFailed[a.id] }}</small>
        </div>
        <button class="acp-state" :class="stateClass(a)" type="button" :aria-expanded="open === a.id" @click="open = open === a.id ? '' : a.id"><span class="acp-dot"/>{{ format(texts.on_hosts, a.on, a.all) }}</button>
        <button v-if="a.list_version" class="ui tiny basic button" type="button" :disabled="busy === a.id || updating === a.id" @click="act(a, 'update')">{{ format(texts.update, a.list_version) }}</button>
        <button v-else class="ui tiny basic button" type="button" :aria-expanded="open === a.id" @click="open = open === a.id ? '' : a.id">{{ texts.hosts }} ▾</button>
        <button class="ui tiny basic button" type="button" :aria-expanded="editing?.id === a.id" :disabled="busy === a.id" @click="startEdit(a)">{{ texts.edit }}</button>
        <button class="ui tiny basic red button" type="button" :disabled="busy === a.id" @click="act(a, 'delete')">{{ texts.remove }}</button>
      </div>
      <form v-if="editing?.id === a.id" class="acp-edit" :inert="editing.saving" @submit.prevent="saveEdit(a)">
        <label :for="`acp-edit-sign-in-${a.id}`">{{ texts.sign_in }}</label>
        <input :id="`acp-edit-sign-in-${a.id}`" v-model="editing.signIn" class="acp-mono" type="text" spellcheck="false" required>
        <label :for="`acp-edit-mode-${a.id}`">{{ texts.mode }}</label>
        <input :id="`acp-edit-mode-${a.id}`" v-model="editing.mode" class="acp-mono" type="text" spellcheck="false" maxlength="128">
        <p class="acp-dim acp-small">{{ format(texts.edit_help, a.name) }}</p>
        <div v-if="editing.error" class="ui negative message">{{ editing.error }}</div>
        <div class="acp-edit-actions">
          <button class="ui tiny primary button" type="submit" :disabled="busy === a.id || !editing.signIn.trim()">{{ texts.edit_save }}</button>
          <button class="ui tiny basic button" type="button" @click="editing = null">{{ texts.cancel }}</button>
        </div>
      </form>
    </div>
    <div v-for="a in (agents ?? []).filter((x) => x.id === open)" :key="`hosts-${a.id}`" class="acp-panel">
      <div class="acp-panel-head"><span class="acp-tile acp-mini" :class="tileClass(a.id)">{{ a.letter }}</span>{{ format(texts.each_host, a.name, a.version) }}</div>
      <table class="acp-hosts">
        <thead><tr><th>{{ texts.col_host }}</th><th>{{ texts.col_state }}</th><th/></tr></thead>
        <tbody>
          <tr v-for="h in a.hosts" :key="h.id">
            <td><b>{{ h.name }}</b> <span class="acp-dim acp-small">{{ platform(h.platform) }}</span></td>
            <td>
              <template v-if="h.state === 'installed'">
                <span class="acp-ok">● {{ texts.state_installed }}</span> <span class="acp-dim">· {{ texts.installed_detail }}<template v-if="h.checked"> · {{ format(texts.checked_ago, '') }}<relative-time :datetime="at(h.checked)" prefix=""/></template></span>
              </template>
              <template v-else-if="h.state === 'off'">
                <span class="acp-off">● {{ texts.state_off }}</span> <span class="acp-dim">· {{ texts.off_detail }}</span>
              </template>
              <template v-else-if="h.state === 'pending'">
                <span class="acp-off">● {{ texts.state_pending }}</span> <span class="acp-dim">· {{ texts.pending_detail }}</span>
              </template>
              <template v-else-if="h.state === 'blocked'">
                <span class="acp-err">● {{ texts.state_blocked }}</span> {{ texts.blocked_detail }}
              </template>
              <template v-else>
                <span class="acp-warn">● {{ texts.not_installed }}</span>
                {{ h.state === 'installing' ? texts.installing_detail : h.state === 'no_download' ? format(texts.no_download_detail, platform(h.platform)) : texts.install_failed_detail }}
              </template>
            </td>
            <td class="tw-text-right">
              <button v-if="h.state === 'blocked' || h.state === 'install_failed'" class="ui tiny basic button" type="button" :disabled="busy === a.id" @click="act(a, 'retry')">{{ texts.try_again }}</button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <div v-if="failed" class="ui negative message">{{ texts.error_failed }}</div>
    <div class="acp-actions">
      <a class="ui small primary button" :href="`${url}/add`">＋ {{ texts.add }}</a>
      <span class="acp-faint acp-small">{{ texts.admins_only }}</span>
    </div>
  </div>
</template>

<style scoped>
/* the values of docs/anorak/design/agents/acp-agents.html, in the theme's colours */
.acp-desc {
  margin: 0 0 4px;
}

.acp-row {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 0;
  border-top: 1px solid var(--color-secondary);
}

.acp-main {
  flex: 1;
  min-width: 0;
}

.acp-edit {
  display: grid;
  grid-template-columns: max-content minmax(0, 1fr);
  gap: 6px 12px;
  align-items: center;
  margin: 0 0 10px 32px;
  padding: 10px 12px;
  border: 1px solid var(--color-secondary);
  border-radius: 4px;
}

.acp-edit input {
  padding: 5px 8px;
  border: 1px solid var(--color-input-border);
  border-radius: 4px;
  background: var(--color-input-background);
  color: var(--color-input-text);
}

.acp-edit p, .acp-edit .message, .acp-edit-actions {
  grid-column: 1 / -1;
  margin: 0;
}

.acp-edit-actions {
  display: flex;
  gap: 8px;
}

.acp-mono {
  font-family: var(--fonts-monospace);
}

@media (max-width: 767.98px) {
  .acp-row {
    flex-wrap: wrap;
  }

  .acp-main {
    flex-basis: calc(100% - 32px); /* the row beside the tile, the state and buttons on the next */
  }

  .acp-row > .acp-state {
    margin-left: 32px;
  }
}

.acp-main small {
  display: block;
  font-size: 12px;
  color: var(--color-text-light);
}

.acp-main .acp-note {
  color: var(--color-text-light-2);
}

.acp-dim {
  color: var(--color-text-light-2);
}

.acp-faint {
  color: var(--color-text-light-3);
}

.acp-small {
  font-size: 12px;
}

.acp-state {
  border: 0;
  background: none;
  font: inherit;
  padding: 0;
  cursor: pointer;
  white-space: nowrap;
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.acp-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: currentcolor;
  display: inline-block;
}

.acp-ok {
  color: var(--color-green);
}

.acp-warn {
  color: var(--color-yellow);
}

.acp-err {
  color: var(--color-red);
}

.acp-off {
  color: var(--color-text-light-2);
}

.acp-panel {
  margin-top: 10px;
  border: 1px solid var(--color-secondary);
  border-radius: 4px;
  overflow: hidden;
}

.acp-panel-head {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  background: var(--color-box-header);
  border-bottom: 1px solid var(--color-secondary);
  font-weight: var(--font-weight-semibold);
}

.acp-hosts {
  border-collapse: collapse;
  width: 100%;
  font-size: 13px;
  margin: 4px 0;
}

.acp-hosts th, .acp-hosts td {
  border-top: 1px solid var(--color-secondary);
  padding: 6px 16px;
  text-align: left;
  vertical-align: top;
}

.acp-hosts th {
  font-weight: var(--font-weight-semibold);
  color: var(--color-text-light-2);
  font-size: 12px;
  border-top: 0;
}

.acp-actions {
  display: flex;
  gap: 8px;
  align-items: center;
  padding-top: 12px;
  border-top: 1px solid var(--color-secondary);
}
</style>
