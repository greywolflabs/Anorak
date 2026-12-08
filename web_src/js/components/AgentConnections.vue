<script lang="ts" setup>
import {onBeforeUnmount, onMounted, shallowRef, useTemplateRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentTerminal from './AgentTerminal.vue';
import {GET} from '../modules/fetch.ts';
import {onUserEvent} from '../modules/worker.ts';
import {confirmModal} from '../features/comp/ConfirmModal.ts';
import type {TerminalState} from '../features/agents/terminal-connection.ts';

// services/anorak/agents_connections.go
export type ConnectionState = {connected: boolean, runnable: boolean, login: string, account: string, checked: number};
export type EngineConnection = {name: string, version: string, connection: ConnectionState | null};
export type HostConnections = {id: number, name: string, builtin: boolean, online: boolean, sign_in: boolean, engines: EngineConnection[]};
type SignIn = {host: HostConnections, engine: string, action: 'login' | 'logout', key: number};

const props = defineProps<{
  hosts: HostConnections[],
  connectionsUrl: string,
  signInUrl: string,
  loginUrl: string,
  texts: Record<string, string>,
  terminalTexts: Record<string, string>,
}>();

const hosts = shallowRef(props.hosts);
const signIn = shallowRef<SignIn | null>(null);
const closeButton = useTemplateRef<HTMLButtonElement>('closeButton');
let signIns = 0;
let refreshes = 0;
let refreshTimer: ReturnType<typeof setInterval> | undefined;
let afterEnd: Array<ReturnType<typeof setTimeout>> = [];
const unsubscribe: Array<() => void> = [];

const engineNames: Record<string, string> = {claude: 'Claude', codex: 'Codex'};
const engineTiles: Record<string, string> = {claude: 'C', codex: 'X'}; // as the agents mockup has them
const engineName = (name: string) => engineNames[name] ?? name;
const engineTile = (name: string) => engineTiles[name] ?? name[0].toUpperCase();
const hostName = (host: HostConnections) => host.name || props.texts.unnamed;
const format = (text: string, ...args: string[]) => args.reduce((t, a, i) => t.replace(`%[${i + 1}]s`, () => a), text);
const label = (text: string, host: HostConnections, engine: string) => format(text, engineName(engine), hostName(host));
const canSignIn = (host: HostConnections) => host.online && host.sign_in;
const checkedAt = (c: ConnectionState) => new Date(c.checked * 1000).toISOString();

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
    hosts.value = state.hosts;
    const connected = [...new Set(hosts.value.flatMap((h) => h.engines.filter((e) => e.connection?.runnable).map((e) => e.name)))];
    document.dispatchEvent(new CustomEvent('agent-connections-changed', {detail: {connected}})); // the Your agents card's Add menu
  } catch {} // the next event or refresh tries again; what's shown stays meanwhile
}

function startRefresh(every: number) {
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
  if (state !== 'ended') return;
  for (const t of afterEnd) clearTimeout(t);
  afterEnd = [setTimeout(refresh, 3000), setTimeout(refresh, 10000)];
}

onMounted(() => {
  unsubscribe.push(
    onUserEvent('agent-connections', refresh),
    onUserEvent('worker-connected', () => {
      refresh();
      startRefresh(60000);
    }),
    onUserEvent('worker-unavailable', () => startRefresh(10000)),
  );
  // whether hosts are online, and when sign-ins were last checked; more often without live updates, which this page,
  // loaded after them, may have missed hearing about
  const live = document.documentElement.getAttribute('data-user-events-connected') === 'true';
  startRefresh(live ? 60000 : 10000);
});

onBeforeUnmount(() => {
  for (const off of unsubscribe) off();
  clearInterval(refreshTimer);
  for (const t of afterEnd) clearTimeout(t);
});
</script>

<template>
  <div class="agent-connections">
    <div v-if="!hosts.length" class="tw-text-text-light">{{ texts.no_hosts }}</div>
    <div v-for="host in hosts" :key="host.id" class="agent-host" :data-host="host.id">
      <div class="agent-host-head flex-text-block">
        <SvgIcon name="octicon-server"/>
        <strong>{{ hostName(host) }}</strong>
        <span v-if="host.builtin" class="ui small basic label">{{ texts.builtin }}</span>
        <span v-if="!host.online" class="ui small basic label tw-text-text-light">{{ texts.offline }}</span>
      </div>
      <div v-if="!host.sign_in" class="agent-host-note tw-text-text-light">{{ texts.no_sign_in }}</div>
      <div v-if="!host.engines.length" class="agent-host-note tw-text-text-light">{{ texts.no_engines }}</div>
      <div v-for="engine in host.engines" :key="engine.name" class="agent-engine flex-text-block tw-flex-wrap" :data-engine="engine.name">
        <span class="agent-engine-icon" :class="`agent-engine-${engine.name}`" aria-hidden="true">{{ engineTile(engine.name) }}</span>
        <div class="agent-engine-info">
          <div><strong>{{ engineName(engine.name) }}</strong> <span class="tw-text-text-light tw-text-12">{{ engine.version }}</span></div>
          <div v-if="engine.connection?.connected" class="tw-text-text-light tw-text-12">
            {{ details(engine.connection) }} · {{ texts.checked }} <relative-time :datetime="checkedAt(engine.connection)" prefix=""/>
          </div>
        </div>
        <div class="flex-text-block tw-flex-wrap">
          <span v-if="engine.connection?.connected" class="agent-engine-state tw-text-green"><SvgIcon name="octicon-dot-fill"/> {{ texts.connected }}</span>
          <span v-else class="agent-engine-state tw-text-text-light"><SvgIcon name="octicon-dot-fill"/> {{ texts.not_connected }}</span>
          <template v-if="engine.connection?.connected">
            <button class="ui small basic button" type="button" :disabled="!canSignIn(host)" :aria-label="label(texts.reconnect_label, host, engine.name)" @click="open(host, engine.name, 'login')">{{ texts.reconnect }}</button>
            <button class="ui small basic red button" type="button" :disabled="!canSignIn(host)" :aria-label="label(texts.disconnect_label, host, engine.name)" @click="disconnect(host, engine.name)">{{ texts.disconnect }}</button>
          </template>
          <button v-else class="ui small primary button" type="button" :disabled="!canSignIn(host)" :aria-label="label(texts.connect_label, host, engine.name)" @click="open(host, engine.name, 'login')">{{ texts.connect }}</button>
        </div>
      </div>
      <div v-if="signIn && signIn.host.id === host.id" class="agent-sign-in">
        <div class="agent-sign-in-head flex-text-block">
          <span class="tw-flex-1">{{ label(signIn.action === 'login' ? texts.sign_in_to : texts.sign_out_of, host, signIn.engine) }}</span>
          <button ref="closeButton" class="ui small basic button" type="button" @click="signIn = null"><SvgIcon name="octicon-x"/> {{ texts.close }}</button>
        </div>
        <AgentTerminal
          :key="signIn.key" :socket-url="socketUrl(signIn)" task="" :sign-in-url="loginUrl" :texts="terminalTexts" compact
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
  color: var(--color-white);
  background: var(--color-text-light);
}

/* the theme's nearest to the engines' own colours, which the agents mockup uses */
.agent-engine-claude {
  background: var(--color-orange);
}

.agent-engine-codex {
  background: var(--color-grey);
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

.agent-sign-in-head {
  padding: 6px 10px;
  background: var(--color-box-header);
  border-bottom: 1px solid var(--color-secondary);
}
</style>
