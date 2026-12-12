<script lang="ts" setup>
import {computed, onBeforeUnmount, ref, shallowRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {GET, POST} from '../modules/fetch.ts';
import {engineLetter, engineName} from '../features/agents/agent-profiles.ts';
import type {HostConnections, ModelServerRow} from './AgentConnections.vue';

// services/anorak/model_server.go ModelServerCheckView
type CheckResult = {answered?: boolean, millis?: number, models?: Array<{id: string}>, kinds?: Record<string, string>, problem?: string};
type CheckView = {state: string, lapsed: boolean, result: CheckResult | null, kinds: string[]};
type Check = {url: string, key: string, id: number, view: CheckView};

const props = defineProps<{
  host: HostConnections,
  server: ModelServerRow | null,
  serversUrl: string,
  texts: Record<string, string>,
}>();
const emit = defineEmits<{saved: [hosts: HostConnections[]], close: []}>();

const url = ref(props.server?.url ?? '');
const name = ref(props.server?.name ?? '');
const key = ref('');
const ticks = ref<string[]>(props.server ? [...props.server.engines] : []);
const check = shallowRef<Check | null>(null);
const checking = ref(false);
const saving = ref(false);
const error = ref('');
const field = ref<'url' | 'name' | ''>('');
let stopped = false;

const format = (text: string, ...args: string[]) => args.reduce((t, a, i) => t.replace(`%[${i + 1}]s`, () => a), text);
const hostName = computed(() => props.host.name);
const matches = computed(() => check.value !== null && check.value.url === url.value.trim() && check.value.key === key.value);
const shownName = computed(() => name.value.trim() || hostPart(url.value) || url.value.trim());
const result = computed(() => check.value?.view.result ?? null);
const answers = computed(() => Boolean(result.value?.answered && !result.value.problem));
// a failed check of a new server leaves nothing to tick
const kinds = computed(() => {
  if (result.value && matches.value) return answers.value || props.server ? check.value!.view.kinds : null;
  return props.server?.kinds ?? null;
});
const works = (engine: string) => kinds.value!.includes(props.host.server_engines.find((e) => e.name === engine)!.kind);
const fresh = computed(() => matches.value && check.value!.view.state === 'done');
const needsCheck = computed(() => !props.server || url.value.trim() !== props.server.url || key.value !== '');
const cantUse = computed(() => kinds.value && answers.value ? props.host.server_engines.filter((e) => !works(e.name)) : []);

function hostPart(raw: string): string {
  try {
    return new URL(raw.trim()).hostname;
  } catch {
    return '';
  }
}

function hostPort(raw: string): string {
  try {
    return new URL(raw.trim()).host;
  } catch {
    return raw;
  }
}

function joined(names: string[]): string {
  if (names.length < 2) return names.join('');
  return format(props.texts.and, names.slice(0, -1).join(', '), names.at(-1)!);
}

const seconds = (millis: number) => millis % 1000 ? (millis / 1000).toFixed(1) : String(millis / 1000);
const kindText = (kind: string) => kind === 'anthropic' ? props.texts.kind_anthropic : props.texts.kind_openai;
const modelCount = (n: number) => n === 1 ? props.texts.answered_models_one : props.texts.answered_models_other;
const answeredDetail = computed(() => {
  const r = result.value!;
  const n = r.models?.length ?? 0;
  return n ? format(modelCount(n), seconds(r.millis ?? 0), String(n)) : format(props.texts.answered_no_models, seconds(r.millis ?? 0));
});
const canUseText = computed(() => format(props.texts.can_use, joined(props.host.server_engines.filter((e) => works(e.name)).map((e) => engineName(e.name)))));

function form(extra: Record<string, string> = {}): FormData {
  const data = new FormData();
  data.set('host', String(props.host.id));
  if (props.server) data.set('id', String(props.server.id));
  data.set('url', url.value.trim());
  data.set('key', key.value);
  for (const [k, v] of Object.entries(extra)) data.set(k, v);
  return data;
}

async function refusal(resp: Response) {
  let code = '';
  try {
    code = (await resp.json()).error ?? '';
  } catch {}
  field.value = code === 'url' ? 'url' : code === 'name' || code === 'name_taken' ? 'name' : '';
  error.value = props.texts[`error_${code}`] ?? props.texts.error_failed;
}

const wait = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

// runCheck checks the form's address and key from the host and waits for the result, at most 100 seconds
async function runCheck(): Promise<boolean> {
  error.value = '';
  field.value = '';
  if (!/^https?:\/\//i.test(url.value.trim())) {
    field.value = 'url';
    return false;
  }
  checking.value = true;
  const at = {url: url.value.trim(), key: key.value};
  try {
    const resp = await POST(`${props.serversUrl}/check`, {data: form()});
    if (!resp.ok) {
      await refusal(resp);
      return false;
    }
    const {id} = await resp.json();
    for (let i = 0; i < 200 && !stopped; i++) {
      await wait(500);
      const got = await GET(`${props.serversUrl}/checks/${id}`);
      if (!got.ok) continue;
      const view: CheckView = await got.json();
      if (view.state !== 'done' && !view.lapsed) continue;
      check.value = {...at, id, view};
      if (!props.server && view.result) ticks.value = props.host.server_engines.filter((e) => view.kinds.includes(e.kind)).map((e) => e.name);
      return answers.value;
    }
    check.value = {...at, id, view: {state: 'queued', lapsed: true, result: null, kinds: []}};
    return false;
  } catch {
    error.value = props.texts.error_failed;
    return false;
  } finally {
    checking.value = false;
  }
}

async function save(anyway = false) {
  if (needsCheck.value && !fresh.value && !(await runCheck())) return;
  if (needsCheck.value && !answers.value && !anyway) return;
  saving.value = true;
  error.value = '';
  field.value = '';
  try {
    const data = form({name: name.value.trim()});
    if (fresh.value) data.set('check', String(check.value!.id));
    for (const e of ticks.value) data.append('engines', e);
    const resp = await POST(props.serversUrl, {data});
    if (!resp.ok) {
      await refusal(resp);
      return;
    }
    emit('saved', (await resp.json()).hosts);
  } catch {
    error.value = props.texts.error_failed;
  } finally {
    saving.value = false;
  }
}

onBeforeUnmount(() => {
  stopped = true;
});

const problem = computed(() => {
  if (!matches.value) return '';
  return check.value!.view.lapsed ? 'lapsed' : result.value?.problem ?? '';
});
</script>

<template>
  <div class="model-server-panel">
    <div class="model-server-panel-head flex-text-block">
      <span class="tw-flex-1">{{ server ? format(texts.edit_title, server.name, hostName) : format(texts.add_title, hostName) }}</span>
      <button class="ui mini basic button" type="button" @click="emit('close')"><SvgIcon name="octicon-x"/> {{ texts.cancel }}</button>
    </div>
    <div class="model-server-panel-body">
      <div class="model-server-fields">
        <div class="model-server-field">
          <label :for="`model-server-url-${host.id}`">{{ texts.address }}</label>
          <input :id="`model-server-url-${host.id}`" v-model="url" class="model-server-input tw-font-mono" :class="{error: field === 'url'}" type="text" autocomplete="off" spellcheck="false" maxlength="2048">
          <div v-if="field === 'url'" class="model-server-help error">{{ error || texts.error_url }}</div>
          <div v-else class="model-server-help">{{ texts.address_help }}</div>
        </div>
        <div class="model-server-field">
          <label :for="`model-server-name-${host.id}`">{{ texts.name }} <span class="model-server-optional">{{ texts.optional }}</span></label>
          <input :id="`model-server-name-${host.id}`" v-model="name" class="model-server-input" :class="{error: field === 'name'}" type="text" maxlength="64" :placeholder="hostPart(url)">
          <div v-if="field === 'name'" class="model-server-help error">{{ error }}</div>
          <div v-else class="model-server-help">{{ texts.name_help }}</div>
        </div>
      </div>
      <div class="model-server-field">
        <label :for="`model-server-key-${host.id}`">{{ texts.key }} <span class="model-server-optional">{{ texts.optional }}</span></label>
        <input :id="`model-server-key-${host.id}`" v-model="key" class="model-server-input" type="password" autocomplete="new-password" :placeholder="server?.key_set ? texts.key_placeholder_set : texts.key_placeholder">
      </div>

      <div v-if="checking" class="model-server-msg info">{{ format(texts.checking, hostName) }}</div>
      <template v-else-if="matches">
        <div v-if="problem === 'no_answer'" class="model-server-msg err">
          <b class="model-server-err-text">✕ {{ format(texts.no_answer, hostPort(check!.url)) }}</b>
          {{ result!.millis! >= 1000 ? format(texts.no_answer_after, hostName, seconds(result!.millis!)) : format(texts.no_answer_on, hostName) }}
          <ul>
            <li>{{ texts.no_answer_tip_on }}</li>
            <li>{{ texts.no_answer_tip_ollama.split('%[1]s')[0] }}<code>OLLAMA_HOST=0.0.0.0</code>{{ texts.no_answer_tip_ollama.split('%[1]s')[1] }}</li>
            <li>{{ format(texts.no_answer_tip_firewall, hostName) }}</li>
          </ul>
        </div>
        <div v-else-if="problem === 'key_refused'" class="model-server-msg warn">
          <b class="model-server-warn-text">{{ texts.problem_key_refused }}</b> {{ texts.problem_key_refused_body }}
        </div>
        <div v-else-if="problem === 'lapsed'" class="model-server-msg err">
          <b class="model-server-err-text">{{ format(texts.problem_lapsed, hostName) }}</b> {{ texts.problem_lapsed_body }}
        </div>
        <div v-else-if="problem" class="model-server-msg err">
          <b class="model-server-err-text">{{ texts[`problem_${problem}`] ?? texts.problem_check_failed }}</b> {{ texts[`problem_${problem}_body`] ?? texts.problem_check_failed_body }}
        </div>
        <template v-else>
          <div class="model-server-msg ok" :class="{'tw-mb-2': cantUse.length}">
            <b class="model-server-ok-text">✓ {{ format(texts.answered_from, shownName, hostName) }}</b> {{ answeredDetail }}
            <template v-if="result!.models?.length"><span class="tw-font-mono tw-text-12">{{ result!.models.map((m) => m.id).join(', ') }}</span>.</template>
          </div>
          <div v-if="cantUse.length" class="model-server-msg warn">
            <template v-for="e in cantUse" :key="e.name">
              <b class="model-server-warn-text">{{ format(texts.cant_use, engineName(e.name)) }}</b> {{ format(texts.cant_use_why, engineName(e.name), kindText(e.kind)) }}{{ ' ' }}
            </template>
            <template v-if="cantUse.length < host.server_engines.length">{{ canUseText }}</template>
          </div>
        </template>
      </template>
      <div v-if="error && !field" class="model-server-msg err">{{ error }}</div>

      <div v-if="kinds && host.server_engines.length" class="model-server-field">
        <div class="model-server-label">{{ texts.which }}</div>
        <div class="model-server-checks">
          <label v-for="e in host.server_engines" :key="e.name" class="flex-text-inline" :class="{'tw-text-text-light-2': !works(e.name)}">
            <input v-model="ticks" type="checkbox" :value="e.name" :disabled="!works(e.name)">
            <span class="model-server-tile" :class="`agent-engine-${e.name}`" aria-hidden="true">{{ engineLetter(e.name) }}</span>
            {{ engineName(e.name) }}
          </label>
        </div>
        <div class="model-server-help">{{ texts.which_help }}</div>
      </div>

      <div class="model-server-msg warn"><b class="model-server-warn-text">{{ texts.small_title }}</b> {{ texts.small_body }}</div>

      <div class="flex-text-block">
        <button class="ui small basic button" type="button" :disabled="checking || saving" @click="runCheck">{{ check ? texts.check_again : texts.check }}</button>
        <span class="tw-flex-1"/>
        <button class="ui small basic button" type="button" @click="emit('close')">{{ texts.cancel }}</button>
        <button v-if="fresh && problem && needsCheck" class="ui small basic button" type="button" :disabled="checking || saving" @click="save(true)">{{ texts.save_anyway }}</button>
        <button v-else class="ui small primary button" type="button" :disabled="checking || saving" @click="save()">{{ texts.save }}</button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.model-server-panel {
  margin-top: 8px;
  border: 1px solid var(--color-secondary);
  border-radius: 4px;
  overflow: hidden;
}

.model-server-panel-head {
  padding: 8px 12px;
  background: var(--color-box-header);
  border-bottom: 1px solid var(--color-secondary);
  font-weight: var(--font-weight-semibold);
}

.model-server-panel-body {
  padding: 12px;
}

.model-server-fields {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 12px;
}

@media (max-width: 767.98px) {
  .model-server-fields {
    grid-template-columns: 1fr;
    gap: 0;
  }
}

.model-server-field {
  margin-bottom: 12px;
}

.model-server-field > label,
.model-server-label {
  display: block;
  font-weight: var(--font-weight-semibold);
  font-size: 13px;
  margin-bottom: 4px;
}

.model-server-optional {
  font-weight: var(--font-weight-normal);
  color: var(--color-text-light-2);
}

.model-server-input {
  width: 100%;
  min-height: 34px;
  padding: 7px 10px;
  border: 1px solid var(--color-input-border);
  border-radius: 4px;
  background: var(--color-input-background);
  color: var(--color-text);
}

.model-server-input.error {
  border-color: var(--color-error-border);
}

.model-server-input::placeholder {
  color: var(--color-text-light-3);
}

.model-server-help {
  font-size: 12px;
  color: var(--color-text-light-2);
  margin-top: 4px;
}

.model-server-help.error {
  color: var(--color-error-text);
}

.model-server-checks {
  display: flex;
  flex-wrap: wrap;
  gap: 18px;
}

.model-server-tile {
  display: inline-grid;
  place-items: center;
  width: 16px;
  height: 16px;
  border-radius: 3px;
  font-size: 10px;
  line-height: 1;
  font-weight: var(--font-weight-semibold);
  color: var(--color-white);
  background: var(--color-grey);
}

/* as the engine rows' tiles */
.model-server-tile.agent-engine-claude {
  background: var(--color-orange);
}

.model-server-tile.agent-engine-opencode {
  background: var(--color-black);
}

.model-server-msg {
  border: 1px solid;
  border-radius: 4px;
  padding: 10px 12px;
  margin: 0 0 12px;
}

.model-server-msg.ok {
  background: var(--color-success-bg);
  border-color: var(--color-success-border);
}

.model-server-msg.warn {
  background: var(--color-warning-bg);
  border-color: var(--color-warning-border);
}

.model-server-msg.err {
  background: var(--color-error-bg);
  border-color: var(--color-error-border);
}

.model-server-msg.info {
  background: var(--color-info-bg);
  border-color: var(--color-info-border);
}

.model-server-msg ul {
  margin: 6px 0 0;
  padding-left: 18px;
}

.model-server-err-text {
  color: var(--color-error-text);
}

.model-server-ok-text {
  color: var(--color-success-text);
}

.model-server-warn-text {
  color: var(--color-warning-text);
}
</style>
