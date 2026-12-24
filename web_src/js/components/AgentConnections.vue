<script lang="ts" setup>
import {nextTick, onBeforeUnmount, onMounted, shallowRef, useTemplateRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentTerminal from './AgentTerminal.vue';
import AgentModelServerForm from './AgentModelServerForm.vue';
import AgentModelServerRow from './AgentModelServerRow.vue';
import AgentOwnHost from './AgentOwnHost.vue';
import {GET, POST} from '../modules/fetch.ts';
import {onUserEvent} from '../modules/worker.ts';
import {confirmModal} from '../features/comp/ConfirmModal.ts';
import type {TerminalState} from '../features/agents/terminal-connection.ts';
import {engineLetter, engineName, tileClass} from '../features/agents/agent-profiles.ts';
import {acpTileClass} from '../modules/acp-agents.ts';
import {installStep, type InstallWait} from '../features/agents/engine-install.ts';
import {ownHostPolls, pendingSignIn, setPendingSignIn, type OwnHost, type OwnHostError} from '../features/agents/own-host.ts';

// services/anorak/agents_connections.go
export type ConnectionState = {connected: boolean, runnable: boolean, login: string, account: string, checked: number, unusable?: boolean, check_failed?: boolean, note?: string};
export type EngineConnection = {name: string, version: string, problem: string, min_version: string, from_list?: boolean, no_sign_in?: boolean, connection: ConnectionState | null, servers: string[]};
export type ModelServerRow = {
  id: number, name: string, source: string, on: boolean, url: string, status: string, problem: string, checked: number, answered: number,
  model_count: number, engines: string[], kinds: string[], usable: string[], key_set: boolean, used_by: number, people: number,
};
export type HostConnections = {
  id: number, name: string, builtin: boolean, own?: boolean, online: boolean, sign_in: boolean, engines: EngineConnection[],
  server_engines: Array<{name: string, kind: string}>, model_servers: ModelServerRow[],
};
type Install = InstallWait & {failed: string}; // a sign-in waiting for the host to install the engine
type SignIn = {host: HostConnections, engine: string, action: 'login' | 'logout', key: number, install?: Install};
type Editing = {host: number, server: number}; // server 0 adds one

const props = defineProps<{
  hosts: HostConnections[],
  connectionsUrl: string,
  signInUrl: string,
  loginUrl: string,
  texts: Record<string, string>,
  serverTexts: Record<string, string>,
  serversUrl: string,
  terminalTexts: Record<string, string>,
  ownHost: OwnHost | null, // a multi-user server's: the person's own agent host
  ownHostUrl: string,
  ownTexts: Record<string, string>,
  adminUrl: string,
  userId: number,
}>();

const hosts = shallowRef(props.hosts);
const signIn = shallowRef<SignIn | null>(null);
const editing = shallowRef<Editing | null>(null);
const closeButton = useTemplateRef<HTMLButtonElement>('closeButton');
let signIns = 0;
let refreshes = 0;
let refreshTimer: ReturnType<typeof setInterval> | undefined;
let afterEnd: Array<ReturnType<typeof setTimeout>> = [];
const unsubscribe: Array<() => void> = [];

const ownHost = shallowRef(props.ownHost);
const ownError = shallowRef<OwnHostError | null>(null);
const ownBusy = shallowRef(false);
const pending = shallowRef(props.ownHost ? pendingSignIn(props.userId) : '');
const hostName = (host: HostConnections) => host.own ? props.texts.your_host : host.name || props.texts.unnamed;
const format = (text: string, ...args: string[]) => args.reduce((t, a, i) => t.replace(`%[${i + 1}]s`, () => a), text);
const label = (text: string, host: HostConnections, engine: string) => format(text, engineName(engine), hostName(host));
const installable = ['not_installed', 'install_failed']; // an engine the host installs when someone connects it
const canSignIn = (host: HostConnections, engine: EngineConnection) => host.online && host.sign_in && !engine.no_sign_in &&
  (!engine.problem || !engine.from_list && installable.includes(engine.problem));
const listProblems = ['installing', 'install_failed', 'no_download', 'blocked']; // an agent from the ACP list on its host
const pinProblems: Record<string, string> = {not_installed: 'not_installed', installing: 'pin_installing', install_failed: 'pin_install_failed', no_download: 'no_download'};
const canSignOut = (host: HostConnections, engine: EngineConnection) => host.online && host.sign_in && engine.problem !== 'missing' && !engine.from_list; // an old program still signs out; Anorak knows no sign-out of a list agent's
function problem(e: EngineConnection): string {
  if (e.problem === 'blocked') return props.texts.not_available;
  if (!e.from_list && pinProblems[e.problem]) return props.texts[pinProblems[e.problem]];
  if (listProblems.includes(e.problem)) return props.texts.missing;
  if (e.problem === 'too_old') return format(props.texts.too_old, e.version, e.min_version);
  if (e.problem === 'unsupported_cpu') return props.texts.unsupported_cpu;
  return e.problem === 'needs_setup' ? props.texts.needs_setup : props.texts.missing;
}
const checkedAt = (c: ConnectionState) => new Date(c.checked * 1000).toISOString();
const signedIn = (e: EngineConnection) => Boolean(e.connection?.connected || e.connection?.unusable);

// noteLine says why an engine's sign-in can't be used or its last check failed, in the engine's own words when it gave some
function noteLine(e: EngineConnection): string {
  const c = e.connection;
  if (c?.check_failed) return c.note ? format(props.texts.check_failed_says, engineName(e.name), c.note) : props.texts.check_failed; // the latest word, also on an unusable sign-in
  if (c?.unusable) return format(props.texts[c.note ? 'unusable_says' : 'unusable_why'], engineName(e.name), c.note ?? '');
  return '';
}
const isEditing = (host: HostConnections, server: number) => editing.value?.host === host.id && editing.value.server === server;

function details(c: ConnectionState): string {
  const parts = [c.login === 'api_key' ? props.texts.api_key : props.texts.subscription];
  if (c.account) parts.push(c.account[0].toUpperCase() + c.account.slice(1));
  return parts.join(' · ');
}

// refresh shows the latest state; an answer that comes after a later request's is dropped, being older
async function refresh() {
  const n = ++refreshes;
  try {
    const resp = await GET(props.connectionsUrl);
    if (!resp.ok) return;
    const state = await resp.json();
    if (n !== refreshes) return;
    const waiting = ownBusy.value && state.own_host?.state === 'none'; // the sign-in waits for Podman before its host exists
    if (!waiting) ownHost.value = state.own_host ?? null;
    show(state.hosts);
  } catch {} // the next event or refresh tries again; what's shown stays meanwhile
}

function show(list: HostConnections[]) {
  hosts.value = list;
  openPending();
  followInstall();
  pace();
  const connected = [...new Set(list.flatMap((h) => h.engines.filter((e) => e.connection?.runnable).map((e) => e.name)))];
  document.dispatchEvent(new CustomEvent('agent-connections-changed', {detail: {connected}})); // the Your agents card's Add menu
}

function onSaved(list: HostConnections[]) {
  editing.value = null;
  refreshes++; // an answer to an earlier request is older
  show(list);
}

// setOn turns the admin's server on or off for the person's own agents
async function setOn(s: ModelServerRow, on: boolean) {
  const data = new FormData();
  data.set('off', String(!on));
  try {
    const resp = await POST(`${props.serversUrl}/${s.id}/off`, {data});
    if (resp.ok) {
      onSaved((await resp.json()).hosts);
      return;
    }
  } catch {}
  refresh(); // the switch shows what's saved
}

async function removeServer(host: HostConnections, s: ModelServerRow) {
  const confirmed = await confirmModal({
    header: format(props.serverTexts.remove_header, s.name),
    content: format(props.serverTexts.remove_body, s.name, hostName(host)),
    confirmButtonColor: 'red',
  });
  if (!confirmed) return;
  const resp = await POST(`${props.serversUrl}/${s.id}/delete`);
  if (resp.ok) onSaved((await resp.json()).hosts);
}

// openPending opens the sign-in the person asked for once their own host is ready to run it; an engine whose install
// failed shows as missing instead
function openPending() {
  if (!pending.value || ownHost.value?.state !== 'ready' || signIn.value) return;
  pending.value = pendingSignIn(props.userId); // another tab may have opened it already
  const host = hosts.value.find((h) => h.own);
  const engine = host?.engines.find((e) => e.name === pending.value);
  if (!host || !engine) return;
  setPending('');
  if (canSignIn(host, engine)) open(host, engine.name, 'login');
}
// followInstall opens the sign-in once the host installed the engine it waits for, or says why it can't
function followInstall() {
  const s = signIn.value;
  if (!s?.install || s.install.failed) return;
  const host = hosts.value.find((h) => h.id === s.host.id);
  const engine = host?.engines.find((e) => e.name === s.engine);
  const fail = (text: string) => {
    signIn.value = {...s, install: {...s.install!, failed: text}};
  };
  const step = installStep(s.install, host, engine?.problem, Date.now());
  if (step === 'open') open(host!, s.engine, 'login');
  else if (step === 'seen') signIn.value = {...s, install: {...s.install, seen: true}};
  else if (step === 'gone') fail(props.texts.missing);
  else if (step === 'offline') fail(props.texts.offline);
  else if (step === 'failed') fail(problem(engine!));
}

function setPending(engine: string) {
  pending.value = engine;
  setPendingSignIn(props.userId, engine);
}
// ensureOwnHost makes the person's own host and its container, or starts it again
async function ensureOwnHost(engine?: string) {
  if (engine) setPending(engine);
  ownBusy.value = true;
  ownError.value = null;
  if (ownHost.value?.state === 'none') ownHost.value = {...ownHost.value, state: 'making'};
  try {
    const resp = await POST(props.ownHostUrl);
    const answer = await resp.json();
    if (answer.own_host) ownHost.value = answer.own_host;
    const shown = answer.own_host?.state === 'upgrading' || answer.own_host?.state === 'removing'; // the card says why
    if (answer.error && !shown) ownError.value = {error: answer.error, message: answer.message};
  } catch {
    ownError.value = {error: 'failed', message: props.ownTexts.cant};
  } finally {
    ownBusy.value = false;
  }
  if (ownError.value && ownHost.value?.state === 'making') ownHost.value = {...ownHost.value, state: 'none'};
  refresh();
}
let every = 0;
let live = document.documentElement.getAttribute('data-user-events-connected') === 'true';
// pace asks often while the person's own host gets ready, else as live updates allow
function pace() {
  const installing = signIn.value?.install && !signIn.value.install.failed;
  const want = installing || ownHost.value && ownHostPolls(ownHost.value.state) ? 3000 : live ? 60000 : 10000;
  if (want !== every) startRefresh(want);
}
function startRefresh(ms: number) {
  every = ms;
  clearInterval(refreshTimer);
  refreshTimer = setInterval(refresh, every);
}

function open(host: HostConnections, engine: string, action: SignIn['action']) {
  signIn.value = {host, engine, action, key: ++signIns};
}

async function disconnect(host: HostConnections, engine: string) {
  const confirmed = await confirmModal({
    header: format(props.texts.disconnect_header, engineName(engine)),
    content: label(props.texts.disconnect_body, host, engine),
    confirmButtonColor: 'red',
  });
  if (confirmed) open(host, engine, 'logout');
}

function socketUrl(s: SignIn): string {
  const params = new URLSearchParams({host: String(s.host.id), engine: s.engine, action: s.action});
  return `${props.signInUrl}?${params}`;
}

// once the engine's program ends, the host checks the sign-in at once and reports it; an unchanged sign-in sends no
// event, and a changed one's may be missed, so ask while that check is likely done
function onTerminalState(state: TerminalState) {
  if (state === 'installing' && signIn.value) {
    signIn.value = {...signIn.value, install: {since: Date.now(), seen: false, failed: ''}};
    pace();
    refresh();
    return;
  }
  if (state !== 'ended') return;
  for (const t of afterEnd) clearTimeout(t);
  afterEnd = [setTimeout(refresh, 3000), setTimeout(refresh, 10000)];
}

// openWanted opens the Connect a link asked for (the ACP list's built-in cards): at once on the one host that runs the
// engine, else its rows stand out, or a note says no host runs it yet
const wanted = shallowRef('');
const noneRuns = shallowRef('');
function openWanted() {
  const params = new URLSearchParams(window.location.search);
  const engine = params.get('connect');
  if (!engine) return;
  params.delete('connect');
  const rest = params.toString();
  window.history.replaceState(window.history.state, '', `${window.location.pathname}${rest ? `?${rest}` : ''}`);
  const runs = hosts.value.filter((h) => h.engines.some((e) => e.name === engine));
  if (!runs.length) {
    noneRuns.value = engine;
    return;
  }
  wanted.value = engine;
  const only = runs.length === 1 ? runs[0].engines.find((e) => e.name === engine)! : null;
  if (only && !signedIn(only) && canSignIn(runs[0], only)) open(runs[0], engine, 'login');
  nextTick(() => document.querySelector(`.agent-host[data-host="${runs[0].id}"] .agent-engine[data-engine="${CSS.escape(engine)}"]`)?.scrollIntoView({block: 'center'}));
}

onMounted(() => {
  openWanted();
  unsubscribe.push(
    onUserEvent('agent-connections', refresh),
    onUserEvent('worker-connected', () => {
      live = true;
      refresh();
      pace();
    }),
    onUserEvent('worker-unavailable', () => {
      live = false;
      pace();
    }),
  );
  // whether hosts are online, and when sign-ins were last checked; more often without live updates, which this page,
  // loaded after them, may have missed hearing about
  pace();
  openPending();
});

onBeforeUnmount(() => {
  for (const off of unsubscribe) off();
  clearInterval(refreshTimer);
  for (const t of afterEnd) clearTimeout(t);
});
</script>

<template>
  <div class="agent-connections">
    <AgentOwnHost
      v-if="ownHost && ownHost.state !== 'ready'" :own-host="ownHost" :error="ownError" :pending="pending" :busy="ownBusy"
      :admin-url="adminUrl" :texts="ownTexts" @sign-in="ensureOwnHost" @start="ensureOwnHost()"
    />
    <div v-if="!hosts.length && !ownHost" class="tw-text-text-light">{{ texts.no_hosts }}</div>
    <div v-if="noneRuns" class="ui info message">
      <div class="header">{{ format(texts.connect_none, engineName(noneRuns)) }}</div>
      <p>{{ texts.connect_none_help }}</p>
    </div>
    <div v-for="host in hosts" :key="host.id" class="agent-host" :data-host="host.id">
      <div class="agent-host-head flex-text-block">
        <SvgIcon name="octicon-server"/>
        <strong>{{ hostName(host) }}</strong>
        <span v-if="host.builtin" class="ui small basic label">{{ texts.builtin }}</span>
        <span v-if="!host.online" class="ui small basic label tw-text-text-light">{{ texts.offline }}</span>
      </div>
      <div v-if="!host.sign_in" class="agent-host-note tw-text-text-light">{{ texts.no_sign_in }}</div>
      <div v-if="!host.engines.length" class="agent-host-note tw-text-text-light">{{ texts.no_engines }}</div>
      <div v-for="engine in host.engines" :key="engine.name" class="agent-engine flex-text-block tw-flex-wrap" :class="{'agent-engine-wanted': engine.name === wanted}" :data-engine="engine.name">
        <span v-if="engine.from_list" class="acp-tile" :class="acpTileClass(engine.name)" aria-hidden="true">{{ engineLetter(engine.name) }}</span>
        <span v-else class="agent-engine-icon" :class="tileClass(engine.name)" aria-hidden="true">{{ engineLetter(engine.name) }}</span>
        <div class="agent-engine-info">
          <div>
            <strong>{{ engineName(engine.name) }}</strong> <span class="tw-text-text-light tw-text-12">{{ engine.version }}</span>
            <span v-if="engine.from_list" class="acp-lbl acp-lbl-list">{{ texts.from_list }}</span>
          </div>
          <div v-if="engine.from_list && listProblems.includes(engine.problem)" class="tw-text-12">{{ texts[engine.problem] }}</div>
          <template v-else-if="engine.from_list">
            <div class="tw-text-text-light tw-text-12">
              <template v-if="engine.connection?.connected">{{ texts.signed_in }} · {{ texts.checked }} <relative-time :datetime="checkedAt(engine.connection)" prefix=""/></template>
              <template v-else>{{ engine.no_sign_in ? texts.terminal_sign_in : texts.not_signed_in }}</template>
            </div>
            <div class="tw-text-text-light-2 tw-text-12">{{ texts.work_only }}</div>
          </template>
          <div v-else-if="engine.connection?.connected" class="tw-text-text-light tw-text-12">
            {{ details(engine.connection) }} · {{ texts.checked }} <relative-time :datetime="checkedAt(engine.connection)" prefix=""/>
            <template v-if="engine.servers.length"> · <span class="tw-text-text-light-2">{{ format(serverTexts.also, engine.servers.join(', ')) }}</span></template>
          </div>
          <div v-else-if="engine.servers.length" class="tw-text-text-light tw-text-12">
            {{ serverTexts.model_server }} · {{ engine.servers.join(', ') }} · {{ serverTexts.not_signed_in }}
          </div>
          <div v-if="noteLine(engine)" class="agent-engine-note tw-text-12">{{ noteLine(engine) }}</div>
        </div>
        <div class="flex-text-block tw-flex-wrap">
          <span v-if="engine.problem === 'not_installed' || engine.problem === 'installing' && !engine.from_list" class="agent-engine-state tw-text-text-light"><SvgIcon name="octicon-dot-fill"/> {{ problem(engine) }}</span>
          <span v-else-if="engine.problem && engine.from_list" class="agent-engine-state" :class="engine.problem === 'blocked' ? 'tw-text-yellow' : 'tw-text-text-light'"><SvgIcon name="octicon-dot-fill"/> {{ problem(engine) }}</span>
          <span v-else-if="engine.problem" class="agent-engine-state tw-text-yellow"><SvgIcon name="octicon-alert"/> {{ problem(engine) }}</span>
          <span v-else-if="engine.connection?.unusable" class="agent-engine-state tw-text-yellow"><SvgIcon name="octicon-alert"/> {{ texts.unusable }}</span>
          <span v-else-if="engine.connection?.connected || engine.servers.length" class="agent-engine-state tw-text-green"><SvgIcon name="octicon-dot-fill"/> {{ texts.connected }}</span>
          <span v-else class="agent-engine-state tw-text-text-light"><SvgIcon name="octicon-dot-fill"/> {{ texts.not_connected }}</span>
          <template v-if="signedIn(engine)">
            <button class="ui small basic button" type="button" :disabled="!canSignIn(host, engine)" :aria-label="label(texts.reconnect_label, host, engine.name)" @click="open(host, engine.name, 'login')">{{ texts.reconnect }}</button>
            <button v-if="!engine.from_list" class="ui small basic red button" type="button" :disabled="!canSignOut(host, engine)" :aria-label="label(texts.disconnect_label, host, engine.name)" @click="disconnect(host, engine.name)">{{ texts.disconnect }}</button>
          </template>
          <button v-else-if="engine.servers.length" class="ui small basic button" type="button" :disabled="!canSignIn(host, engine)" :aria-label="label(serverTexts.sign_in_too_label, host, engine.name)" @click="open(host, engine.name, 'login')">{{ serverTexts.sign_in_too }}</button>
          <button v-else-if="!(engine.from_list && (engine.problem || engine.no_sign_in))" class="ui small primary button" type="button" :disabled="!canSignIn(host, engine)" :aria-label="label(texts.connect_label, host, engine.name)" @click="open(host, engine.name, 'login')">{{ texts.connect }}</button>
        </div>
      </div>
      <template v-if="host.server_engines.length || host.model_servers.length">
        <div class="agent-servers-head tw-text-12 tw-font-semibold tw-uppercase tw-text-text-light">{{ format(serverTexts.section, hostName(host)) }}</div>
        <template v-for="s in host.model_servers" :key="s.id">
          <AgentModelServerRow v-if="s.source === 'admin'" :server="s" place="admin" :host-name="hostName(host)" :texts="serverTexts">
            <label class="agent-server-switch">
              <input type="checkbox" role="switch" :checked="s.on" :aria-label="format(serverTexts.use_for_mine_label, s.name)" @change="setOn(s, ($event.target as HTMLInputElement).checked)">
              {{ serverTexts.use_for_mine }}
            </label>
          </AgentModelServerRow>
          <AgentModelServerForm v-else-if="isEditing(host, s.id)" :host="host" :server="s" :servers-url="serversUrl" :texts="serverTexts" @saved="onSaved" @close="editing = null"/>
          <AgentModelServerRow v-else :server="s" place="own" :host-name="hostName(host)" :texts="serverTexts">
            <button class="ui small basic button" type="button" :aria-label="format(serverTexts.edit_label, s.name)" @click="editing = {host: host.id, server: s.id}">{{ serverTexts.edit }}</button>
            <button class="ui small basic red button" type="button" :aria-label="format(serverTexts.remove_label, s.name)" @click="removeServer(host, s)">{{ serverTexts.remove }}</button>
          </AgentModelServerRow>
        </template>
        <AgentModelServerForm v-if="isEditing(host, 0)" :host="host" :server="null" :servers-url="serversUrl" :texts="serverTexts" @saved="onSaved" @close="editing = null"/>
        <div v-else-if="host.server_engines.length" class="tw-pt-2">
          <button class="ui small basic button" type="button" :disabled="!host.online" @click="editing = {host: host.id, server: 0}"><SvgIcon name="octicon-plus"/> {{ serverTexts.add }}</button>
        </div>
      </template>
      <div v-if="signIn && signIn.host.id === host.id" class="agent-sign-in">
        <div class="agent-sign-in-head flex-text-block">
          <span class="tw-flex-1">{{ label(signIn.action === 'login' ? texts.sign_in_to : texts.sign_out_of, host, signIn.engine) }}</span>
          <button ref="closeButton" class="ui small basic button" type="button" @click="signIn = null"><SvgIcon name="octicon-x"/> {{ texts.close }}</button>
        </div>
        <div v-if="signIn.install" class="agent-install tw-text-13">
          <div class="flex-text-block">
            <template v-if="signIn.install.failed"><SvgIcon name="octicon-alert" class="tw-text-yellow"/> {{ signIn.install.failed }}</template>
            <template v-else><SvgIcon name="octicon-download"/> {{ label(texts.installing_on, host, signIn.engine) }}</template>
          </div>
          <div v-if="!host.own && !host.builtin" class="tw-text-text-light tw-text-12 tw-mt-1">{{ texts.install_shared }}</div>
        </div>
        <AgentTerminal
          v-else :key="signIn.key" :socket-url="socketUrl(signIn)" task="" :sign-in-url="loginUrl" :texts="terminalTexts" compact
          :once="signIn.action === 'logout'" :hints="signIn.action === 'login'"
          @state="onTerminalState" @leave="closeButton!.focus()"
        />
      </div>
    </div>
  </div>
</template>

<style scoped>
.agent-host + .agent-host {
  margin-top: 16px;
}

.agent-host-head {
  padding-bottom: 6px;
}

.agent-host-note {
  padding: 4px 0;
}

.agent-engine {
  padding: 8px 0;
  border-top: 1px solid var(--color-secondary);
}

.agent-engine-icon {
  display: inline-grid;
  place-items: center;
  width: 24px;
  height: 24px;
  flex-shrink: 0;
  border-radius: var(--border-radius);
  font-weight: var(--font-weight-semibold);
  color: var(--eng-fg, var(--color-white));
  background: var(--eng-bg, var(--color-grey)); /* dark in both themes, for an engine without a colour of its own */
}

.agent-server-switch {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  color: var(--color-text-light);
  white-space: nowrap;
  cursor: pointer;
}

.agent-server-switch input {
  appearance: none;
  position: relative;
  width: 30px;
  height: 17px;
  margin: 0;
  border: 0;
  border-radius: 9px;
  background: var(--color-grey);
  overflow: visible;
  cursor: pointer;
}

.agent-server-switch input::before {
  content: none; /* the checkbox's tick */
}

.agent-server-switch input::after {
  content: "";
  position: absolute;
  top: 2px;
  left: 2px;
  width: 13px;
  height: 13px;
  border-radius: 50%;
  background: var(--color-white);
}

.agent-server-switch input:checked {
  background: var(--color-primary);
}

.agent-server-switch input:checked::after {
  left: 15px;
}

.agent-server-switch input:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 2px;
}

.agent-servers-head {
  margin: 16px 0 4px;
  letter-spacing: 0.04em;
}

.agent-engine-info {
  flex: 1 1 12em; /* the basis makes the state and buttons wrap instead of squeezing the name */
  min-width: 0;
  overflow-wrap: anywhere;
}

.agent-engine-state {
  white-space: nowrap;
}

.agent-sign-in {
  margin-top: 8px;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  overflow: hidden;
}

.agent-install {
  padding: 10px;
}

.agent-engine-wanted {
  background: var(--color-hover);
}

.agent-sign-in-head {
  padding: 6px 10px;
  background: var(--color-box-header);
  border-bottom: 1px solid var(--color-secondary);
}
</style>
