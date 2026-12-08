<script lang="ts" setup>
import {computed, onMounted, ref, shallowRef, useTemplateRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {GET, POST} from '../modules/fetch.ts';
import {confirmModal} from '../features/comp/ConfirmModal.ts';
import {postMCPConnect, startMCPConnect} from '../features/mcp-connect.ts';
import {showErrorToast} from '../modules/toast.ts';

// services/anorak/mcp_connection_list.go
export type MCPConnection = {id: number, name: string, url: string, broken: boolean, reason?: string, through?: string, own_app?: boolean, connected: number, last_used?: number, chat_off?: boolean};
export type MCPRepoServer = {ci_repo: string, ci_repo_id: number, server: string, url: string, description?: string, code_repo?: string, code_repo_id?: number, needs_app?: boolean, used_by: number, used_unknown?: boolean};
type Discovery = {url: string, name: string, issuer: string, callback: string, needs_client: boolean};

const props = defineProps<{
  url: string,
  connections: MCPConnection[],
  texts: Record<string, string>,
}>();

const t = props.texts;
const connections = shallowRef(props.connections);
const servers = shallowRef<MCPRepoServer[]>([]);
const total = ref(0);
const serversState = ref<'loading' | 'loaded' | 'failed'>('loading');
const filter = ref('');
const busy = ref('');
const dialog = useTemplateRef<HTMLDialogElement>('dialog');
const addURL = ref('');
const addName = ref('');
const clientID = ref('');
const clientSecret = ref('');
const advanced = ref(false);
const discovery = shallowRef<Discovery | null>(null);
const checking = ref(false);
const addError = ref('');
const replaceMsg = ref(''); // the Add dialog's own warning: a confirm modal would open behind the native dialog
const replaceToken = ref(''); // what agreeing to replaceMsg covers
let serverLoads = 0;
let filterTimer: ReturnType<typeof setTimeout> | undefined;
let discoveries = 0;

const format = (text: string, ...args: string[]) => args.reduce((s, a, i) => s.replace(`%[${i + 1}]s`, () => a), text);
const tile = (name: string) => (name.replace(/^mcp[.-]/, '')[0] ?? '?').toUpperCase();
const at = (unix: number) => new Date(unix * 1000).toISOString();
const returnTo = () => window.location.pathname + window.location.search;
const shownFilter = computed(() => total.value > servers.value.length || filter.value !== '' || servers.value.length > 10);

async function errorOf(resp: Response): Promise<string> {
  try {
    const body = await resp.json();
    return body.errorMessage || resp.statusText;
  } catch {
    return resp.statusText;
  }
}

async function loadConnections() {
  const resp = await GET(props.url);
  if (resp.ok) connections.value = (await resp.json()).connections;
}

// loadServers shows the latest filter's answer; an older one that comes later is dropped
async function loadServers() {
  const n = ++serverLoads;
  try {
    const resp = await GET(`${props.url}/servers?${new URLSearchParams({q: filter.value})}`);
    if (n !== serverLoads) return;
    if (!resp.ok) {
      serversState.value = 'failed';
      return;
    }
    const body = await resp.json();
    servers.value = body.servers;
    total.value = body.total;
    serversState.value = 'loaded';
  } catch {
    if (n === serverLoads) serversState.value = 'failed';
  }
}

function onFilter() {
  clearTimeout(filterTimer);
  filterTimer = setTimeout(loadServers, 250);
}

// connect starts the sign-in and sends the browser to the service; it comes back here when done. Replacing a
// connection made through another app is asked first.
async function connect(data: Record<string, string>, key: string): Promise<string> {
  busy.value = key;
  try {
    if (key !== 'add') return await startMCPConnect({...data, return_to: returnTo()}, t.replace_header);
    const answer = await postMCPConnect({...data, return_to: returnTo()});
    if (answer.replace !== undefined) {
      replaceMsg.value = answer.replace;
      replaceToken.value = answer.replaceToken!;
      return '';
    }
    if (answer.error !== undefined) return answer.error;
    window.location.assign(answer.redirect!);
    return '';
  } catch {
    return props.texts.load_failed;
  } finally {
    busy.value = '';
  }
}

async function reconnect(c: MCPConnection) {
  const err = await connect({url: c.url, name: c.name}, `c${c.id}`);
  if (err) showErrorToast(err);
}

async function connectServer(s: MCPRepoServer) {
  const err = await connect({
    url: s.url, name: s.server, ci_repo_id: String(s.ci_repo_id), server: s.server, code_repo_id: String(s.code_repo_id ?? 0),
  }, serverKey(s));
  if (err) showErrorToast(err);
}

async function setChat(c: MCPConnection, on: boolean) {
  busy.value = `c${c.id}`;
  try {
    const resp = await POST(`${props.url}/${c.id}/chat`, {data: new URLSearchParams({on: String(on)})});
    if (!resp.ok) {
      showErrorToast(await errorOf(resp));
      return;
    }
    await loadConnections();
  } finally {
    busy.value = '';
  }
}

async function disconnect(c: MCPConnection) {
  const confirmed = await confirmModal({
    header: format(t.disconnect_header, c.name),
    content: format(t.disconnect_body, c.name),
    confirmButtonColor: 'red',
  });
  if (!confirmed) return;
  busy.value = `c${c.id}`;
  try {
    const resp = await POST(`${props.url}/${c.id}/disconnect`);
    if (!resp.ok) {
      showErrorToast(await errorOf(resp));
      return;
    }
    await Promise.all([loadConnections(), loadServers()]);
  } finally {
    busy.value = '';
  }
}

function serverKey(s: MCPRepoServer) {
  return `s${s.ci_repo_id}/${s.server}/${s.code_repo_id ?? 0}`;
}

function openAdd(address = '', name = '') {
  addURL.value = address;
  addName.value = name;
  clientID.value = '';
  clientSecret.value = '';
  advanced.value = address !== '';
  discovery.value = null;
  addError.value = '';
  replaceMsg.value = '';
  dialog.value!.showModal();
  if (address) discover();
}

function closeAdd() {
  discoveries++;
  dialog.value!.close();
}

// discover finds the address's sign-in, for the return address to register an app with
async function discover() {
  const address = addURL.value.trim();
  if (!address || discovery.value?.url === address) return;
  const n = ++discoveries;
  checking.value = true;
  addError.value = '';
  discovery.value = null;
  try {
    const resp = await POST(`${props.url}/discover`, {data: new URLSearchParams({url: address})});
    if (n !== discoveries) return;
    if (!resp.ok) {
      addError.value = await errorOf(resp);
      return;
    }
    discovery.value = await resp.json();
    if (discovery.value!.needs_client) advanced.value = true;
    if (!addName.value) addName.value = discovery.value!.name;
  } catch {
    if (n === discoveries) addError.value = t.load_failed;
  } finally {
    if (n === discoveries) checking.value = false;
  }
}

async function submitAdd() {
  const data: Record<string, string> = {
    url: addURL.value.trim(), name: addName.value.trim(), client_id: clientID.value.trim(), client_secret: clientSecret.value,
  };
  if (replaceMsg.value) data.replace = replaceToken.value;
  addError.value = await connect(data, 'add');
}

watch([addURL, clientID, clientSecret], () => {
  replaceMsg.value = '';
});

onMounted(loadServers);
</script>

<template>
  <div class="agent-mcp">
    <div v-if="!connections.length" class="agent-mcp-row tw-text-text-light">{{ t.none }}</div>
    <div v-for="c in connections" :key="c.id" class="agent-mcp-row flex-text-block tw-flex-wrap" :data-connection="c.url">
      <span class="agent-mcp-tile" aria-hidden="true">{{ tile(c.name) }}</span>
      <div class="agent-mcp-info">
        <div><strong>{{ c.name }}</strong> <span class="tw-text-text-light tw-font-mono tw-text-12">{{ c.url }}</span></div>
        <div v-if="c.broken" class="tw-text-text-light tw-text-12">{{ c.reason }}</div>
        <div v-else class="tw-text-text-light tw-text-12">
          {{ t.connected_ago }} <relative-time :datetime="at(c.connected)" prefix=""/> ·
          <template v-if="c.last_used">{{ t.last_used }} <relative-time :datetime="at(c.last_used)" prefix=""/></template>
          <template v-else>{{ t.never_used }}</template>
          <template v-if="c.through"> · {{ format(t.through_app, c.through) }}</template>
          <template v-else-if="c.own_app"> · {{ t.own_app }}</template>
        </div>
      </div>
      <div class="flex-text-block tw-flex-wrap">
        <button type="button" class="agent-mcp-chat" role="switch" :aria-checked="!c.chat_off" :disabled="busy !== ''" @click="setChat(c, Boolean(c.chat_off))">
          <span class="agent-mcp-switch" :class="{off: c.chat_off}" aria-hidden="true"/>
          {{ t.use_in_chat }}
        </button>
        <span v-if="c.broken" class="agent-mcp-state tw-text-yellow"><SvgIcon name="octicon-dot-fill"/> {{ t.needs_reconnecting }}</span>
        <span v-else class="agent-mcp-state tw-text-green"><SvgIcon name="octicon-dot-fill"/> {{ t.connected }}</span>
        <button v-if="c.broken" class="ui small primary button" type="button" :class="{loading: busy === `c${c.id}`}" :disabled="busy !== ''" @click="reconnect(c)">{{ t.reconnect }}</button>
        <button class="ui small basic red button" type="button" :disabled="busy !== ''" @click="disconnect(c)">{{ t.disconnect }}</button>
      </div>
    </div>

    <div class="agent-mcp-head flex-text-block">
      <span class="tw-flex-1">{{ t.in_repos }}</span>
      <div v-if="shownFilter" class="ui small input">
        <input v-model="filter" type="search" :placeholder="t.filter" :aria-label="t.filter" @input="onFilter">
      </div>
    </div>
    <div v-if="serversState === 'loading' && !servers.length" class="agent-mcp-row tw-text-text-light">{{ t.loading }}</div>
    <div v-else-if="serversState === 'failed'" class="agent-mcp-row tw-text-text-light">{{ t.load_failed }}</div>
    <div v-else-if="!servers.length" class="agent-mcp-row tw-text-text-light">{{ t.no_repo_servers }}</div>
    <div v-for="s in servers" :key="serverKey(s)" class="agent-mcp-row flex-text-block tw-flex-wrap" :data-server="s.url">
      <span class="agent-mcp-tile" aria-hidden="true">{{ tile(s.server) }}</span>
      <div class="agent-mcp-info">
        <div><strong>{{ s.server }}</strong> <span class="tw-text-text-light tw-font-mono tw-text-12">{{ s.url }}</span></div>
        <div class="tw-text-text-light tw-text-12">
          {{ format(t.listed_in, s.ci_repo) }}
          <template v-if="s.code_repo"> · {{ format(t.for_pipelines, s.code_repo) }}</template>
          · {{ s.used_unknown ? t.used_by_unknown : format(s.used_by === 1 ? t.used_by_1 : t.used_by_n, String(s.used_by)) }}
        </div>
        <div v-if="s.needs_app" class="tw-text-text-light tw-text-12">{{ format(t.needs_app, s.ci_repo) }}</div>
      </div>
      <div class="flex-text-block tw-flex-wrap">
        <span class="agent-mcp-state tw-text-text-light"><SvgIcon name="octicon-dot-fill"/> {{ t.not_connected }}</span>
        <button v-if="s.needs_app" class="ui small basic button" type="button" @click="openAdd(s.url, s.server)">{{ t.needs_app_connect }}</button>
        <button v-else class="ui small primary button" type="button" :class="{loading: busy === serverKey(s)}" :disabled="busy !== ''" @click="connectServer(s)">{{ t.connect }}</button>
      </div>
    </div>
    <div v-if="total > servers.length" class="agent-mcp-row tw-text-text-light tw-text-12">{{ format(t.showing, String(servers.length), String(total)) }}</div>

    <div class="agent-mcp-row">
      <button class="ui small basic button" type="button" @click="openAdd()"><SvgIcon name="octicon-plus"/> {{ t.add }}</button>
    </div>
    <p class="tw-text-text-light tw-mt-2 tw-mb-0">{{ t.privacy }}</p>

    <dialog ref="dialog" class="agent-mcp-dialog" aria-labelledby="agent-mcp-add-title" @cancel.prevent="closeAdd">
      <form class="ui form" @submit.prevent="submitAdd">
        <div id="agent-mcp-add-title" class="agent-mcp-dialog-head">{{ t.add_title }}</div>
        <div class="agent-mcp-dialog-body">
          <div class="field">
            <label for="agent-mcp-address">{{ t.address }}</label>
            <input id="agent-mcp-address" v-model="addURL" class="tw-font-mono" type="url" required placeholder="https://mcp.example.com/mcp" @change="discover">
            <div class="help">{{ checking ? t.checking : t.address_help }}</div>
          </div>
          <div class="field">
            <label for="agent-mcp-name">{{ t.name }} <span class="tw-text-text-light">{{ t.optional }}</span></label>
            <input id="agent-mcp-name" v-model="addName" type="text" maxlength="100">
            <div class="help">{{ t.name_help }}</div>
          </div>
          <details class="agent-mcp-advanced" :open="advanced" @toggle="advanced = ($event.target as HTMLDetailsElement).open">
            <summary>{{ t.advanced }}</summary>
            <div v-if="discovery?.needs_client" class="tw-text-12 tw-mt-2">{{ t.needs_client }}</div>
            <div class="two fields tw-mt-2 tw-mb-0">
              <div class="field">
                <label for="agent-mcp-client-id">{{ t.client_id }}</label>
                <input id="agent-mcp-client-id" v-model="clientID" class="tw-font-mono" type="text" autocomplete="off" :placeholder="t.client_id_placeholder">
              </div>
              <div class="field">
                <label for="agent-mcp-client-secret">{{ t.client_secret }}</label>
                <input id="agent-mcp-client-secret" v-model="clientSecret" class="tw-font-mono" type="password" autocomplete="new-password" :placeholder="t.client_secret_placeholder">
              </div>
            </div>
            <div class="help tw-text-12">
              <template v-if="discovery">{{ t.callback }} <code class="agent-mcp-callback">{{ discovery.callback }}</code></template>
              <template v-else>{{ t.callback_unknown }}</template>
            </div>
          </details>
          <div v-if="addError" class="ui negative message tw-my-0">{{ addError }}</div>
          <div v-if="replaceMsg" class="ui warning message tw-my-0">{{ replaceMsg }}</div>
        </div>
        <div class="agent-mcp-dialog-foot flex-text-block">
          <span class="tw-flex-1"/>
          <button class="ui small basic button" type="button" @click="closeAdd">{{ t.cancel }}</button>
          <button class="ui small primary button" type="submit" :class="{loading: busy === 'add'}" :disabled="busy !== '' || !addURL.trim()">{{ replaceMsg ? t.replace_connect : t.connect }}</button>
        </div>
      </form>
    </dialog>
  </div>
</template>

<style scoped>
.agent-mcp-row {
  padding: 8px 0;
  border-top: 1px solid var(--color-secondary);
}

.agent-mcp > .agent-mcp-row:first-child {
  border-top: 0;
  padding-top: 0;
}

.agent-mcp-head {
  margin-top: 12px;
  padding-bottom: 6px;
  font-size: 11px;
  font-weight: var(--font-weight-semibold);
  letter-spacing: 0.05em;
  text-transform: uppercase;
  color: var(--color-text-light);
}

.agent-mcp-tile {
  display: inline-grid;
  place-items: center;
  width: 24px;
  height: 24px;
  flex-shrink: 0;
  border-radius: var(--border-radius);
  font-weight: var(--font-weight-semibold);
  color: var(--color-white);
  background: var(--color-text-light);
}

.agent-mcp-info {
  flex: 1 1 12em;
  min-width: 0;
  overflow-wrap: anywhere;
}

.agent-mcp-state {
  white-space: nowrap;
}

.agent-mcp-chat {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-light);
  font-size: 12px;
  white-space: nowrap;
  cursor: pointer;
}

.agent-mcp-switch {
  position: relative;
  width: 28px;
  height: 16px;
  flex-shrink: 0;
  border-radius: 8px;
  background: var(--color-primary);
}

.agent-mcp-switch::after {
  content: "";
  position: absolute;
  top: 2px;
  right: 2px;
  width: 12px;
  height: 12px;
  border-radius: 50%;
  background: var(--color-white);
}

.agent-mcp-switch.off {
  background: var(--color-secondary-dark-2);
}

.agent-mcp-switch.off::after {
  right: auto;
  left: 2px;
}

.agent-mcp-dialog {
  width: 480px;
  max-width: calc(100vw - 32px);
  padding: 0;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius-medium);
  background: var(--color-box-body);
  color: var(--color-text);
  box-shadow: 0 20px 50px rgba(0, 0, 0, 0.4);
}

.agent-mcp-dialog::backdrop {
  background: var(--color-overlay-backdrop);
}

.agent-mcp-dialog-head {
  padding: 10px 12px;
  border-bottom: 1px solid var(--color-secondary);
  font-weight: var(--font-weight-semibold);
  background: var(--color-box-header);
}

.agent-mcp-dialog-body {
  padding: 12px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.agent-mcp-dialog-body .field {
  margin: 0 !important; /* the dialog's gap spaces fields */
}

.agent-mcp-dialog-foot {
  padding: 10px 12px;
  border-top: 1px solid var(--color-secondary);
}

.agent-mcp-advanced {
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  padding: 6px 8px;
}

.agent-mcp-advanced summary {
  cursor: pointer;
  color: var(--color-text-light);
}

.agent-mcp-callback {
  overflow-wrap: anywhere;
  user-select: all;
}
</style>
