<script lang="ts" setup>
import {computed, nextTick, shallowRef, useTemplateRef} from 'vue';
import {GET, POST} from '../modules/fetch.ts';
import {acpTileClass, formatText} from '../modules/acp-agents.ts';

// Site Administration → Agents → Add from the ACP list: services/anorak/acp_admin.go ACPAddList
type Entry = {
  id: string, name: string, letter: string, version: string, description: string, authors: string, license: string, repository: string, source?: string,
  built_in?: boolean, engine?: string, added?: boolean, package?: string, kind: string, platforms: string[], sums: Record<string, string>, cmd?: string, args?: string[],
};
type Host = {id: number, name: string, platform?: string};
type Check = {id: number, state: string, program: string, result: {problem?: string, version?: string, sign_in?: string[], modes?: string[], others?: number}};

const props = defineProps<{url: string, back: string, connect: string, texts: Record<string, string>}>();
const connectUrl = (e: Entry) => `${props.connect}?${new URLSearchParams({connect: e.engine!})}`; // its row on Settings → AI → Agents
const t = props.texts;
const format = formatText;
const entries = shallowRef<Entry[]>([]);
const hosts = shallowRef<Host[]>([]);
const read = shallowRef(0);
const listError = shallowRef('');
const query = shallowRef('');
const picked = shallowRef<Entry | null>(null);
const detail = useTemplateRef<HTMLElement>('detail');
const host = shallowRef(0);
const pasted = shallowRef<Record<string, string>>({});
const check = shallowRef<Check | null>(null);
const checking = shallowRef(false);
const signIn = shallowRef('');
const mode = shallowRef(''); // the session mode turns start in: one that asks before the agent acts
// one named for asking, as a whole word: approve, then smart_approve; never task
const askingName = /^(approve|ask|confirm|manual)$/i;
const askingWord = /(^|[^a-z])(approve|ask|confirm|manual)([^a-z]|$)/i;
const modeName = (m: string) => m.split('#').pop()!.split('/').pop()!; // a URL id's fragment, else its last part
const askingMode = (modes: string[]) => modes.find((m) => askingName.test(modeName(m))) ?? modes.find((m) => askingWord.test(modeName(m))) ?? '';
const terms = shallowRef(false);
const error = shallowRef('');

const shown = computed(() => {
  const q = query.value.trim().toLowerCase();
  return entries.value.filter((e) => !q || `${e.name} ${e.id} ${e.description}`.toLowerCase().includes(q));
});
const missing = computed(() => picked.value?.platforms.filter((p) => !picked.value!.sums[p]) ?? []);
const noChecksum = (e: Entry) => e.platforms.length > 0 && e.platforms.every((p) => !e.sums[p]);
const addable = (e: Entry) => !e.built_in && !e.added;
const registry = (e: Entry) => (e.kind === 'npm' ? 'npm' : 'PyPI');
const others = (n: number) => (n === 0 ? t.others_none : n === 1 ? t.others_one : format(t.others_other, n));
const runs = (e: Entry) => [e.package ? `${e.kind === 'npm' ? 'npx' : 'uvx'} ${e.package}` : e.cmd, ...(e.args ?? [])].join(' ');
const platform = (p?: string) => (p ? t[`platform_${p}`] ?? p : '');
const hostName = computed(() => hosts.value.find((h) => h.id === host.value)?.name ?? '');
const passed = computed(() => check.value?.state === 'done' && !check.value.result.problem);
const at = (unix: number) => new Date(unix * 1000).toISOString();
const repo = (e: Entry) => e.repository.replace(/^https?:\/\//, '');
// the kinds of machine a download is for, by their short names: musl builds and both Mac chips folded in
const machines = (e: Entry) => [...new Set(e.platforms.map((p) => (p.startsWith('darwin') ? t.platform_macos : platform(p.replace('-musl', '')))))];
// the checksum shown: the one for the host the check runs on, which the check compares; with no host, the first one
const shownSum = (e: Entry) => {
  const p = hosts.value.length ? hosts.value.find((h) => h.id === host.value)?.platform ?? '' : e.platforms.find((x) => e.sums[x]) ?? '';
  return e.sums[p] ? {platform: platform(p), sum: e.sums[p]} : null;
};
const readParts = computed(() => t.list_read.split('%s'));

async function load() {
  try {
    const resp = await GET(`${props.url}/list`);
    if (resp.ok) {
      const list = await resp.json();
      entries.value = list.entries;
      hosts.value = list.hosts;
      read.value = list.read ?? 0;
      listError.value = list.error ?? '';
      host.value = list.hosts[0]?.id ?? 0;
      return;
    }
  } catch {}
  error.value = t.error_failed;
}

function pick(e: Entry) {
  if (!addable(e)) return;
  picked.value = e;
  pasted.value = {};
  check.value = null;
  signIn.value = '';
  mode.value = '';
  terms.value = false;
  error.value = '';
  if (window.matchMedia('(max-width: 991.98px)').matches) nextTick(() => detail.value?.scrollIntoView({block: 'start'})); // stacked below the list, as .acp-add's breakpoint
}

const wait = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

async function runCheck() {
  if (!picked.value || !host.value) return;
  checking.value = true;
  check.value = null;
  error.value = '';
  try {
    const form = new FormData();
    form.set('agent', picked.value.id);
    form.set('host', String(host.value));
    for (const [p, sum] of Object.entries(pasted.value)) form.set(`sum_${p}`, sum);
    const resp = await POST(`${props.url}/checks`, {data: form});
    const body = await resp.json();
    if (!resp.ok) {
      error.value = body.message ?? t.error_failed;
      return;
    }
    for (;;) {
      await wait(2000);
      const poll = await GET(`${props.url}/checks/${body.id}`);
      if (!poll.ok) throw new Error('poll');
      const c: Check = await poll.json();
      if (c.state === 'done' || c.state === 'lapsed') {
        check.value = c;
        if (!c.result.problem && c.result.sign_in) signIn.value = [c.program, ...c.result.sign_in].join(' ');
        if (!c.result.problem) mode.value = askingMode(c.result.modes ?? []);
        return;
      }
    }
  } catch {
    error.value = t.error_failed;
  } finally {
    checking.value = false;
  }
}

async function allow() {
  if (!check.value || !terms.value || !signIn.value.trim()) return;
  error.value = '';
  try {
    const form = new FormData();
    form.set('check', String(check.value.id));
    form.set('sign_in', signIn.value);
    form.set('mode', mode.value.trim());
    form.set('terms', 'on');
    const resp = await POST(`${props.url}/allow`, {data: form});
    if (resp.ok) {
      window.location.href = props.back;
      return;
    }
    error.value = (await resp.json()).message ?? t.error_failed;
  } catch {
    error.value = t.error_failed;
  }
}

const problemKey = computed(() => (check.value?.state === 'lapsed' ? 'lapsed' : check.value?.result.problem ?? ''));

load();
</script>

<template>
  <div class="acp-add">
    <div class="acp-box">
      <div class="acp-hd">{{ t.add_title }}</div>
      <div class="acp-bd">
        <label class="acp-input acp-search"><span class="acp-faint" aria-hidden="true">⌕</span><input v-model="query" type="search" :placeholder="t.search" :aria-label="t.search"></label>
        <div class="acp-pick">
          <template v-for="e in shown" :key="e.id">
            <div v-if="e.built_in && e.engine" class="acp-it acp-dis acp-row">
              <div class="tw-flex-1">
                <span class="acp-tile acp-mini" :class="acpTileClass(e.id)">{{ e.letter }}</span> <span>{{ e.name }}</span> <span class="acp-lbl acp-lbl-built">{{ t.built_in }}</span>
                <small>{{ format(t.built_in_desc, e.name) }}</small>
              </div>
              <a class="ui small primary button" :href="connectUrl(e)">{{ t.connect }}</a>
            </div>
            <button
              v-else type="button" class="acp-it" :class="{'acp-sel': picked?.id === e.id, 'acp-dis': !addable(e)}"
              :aria-disabled="!addable(e)" @click="pick(e)"
            >
              <span class="acp-tile acp-mini" :class="acpTileClass(e.id)">{{ e.letter }}</span> <b v-if="addable(e) && !noChecksum(e)">{{ e.name }}</b><span v-else>{{ e.name }}</span> <span v-if="e.built_in" class="acp-lbl acp-lbl-built">{{ t.built_in }}</span><span v-else-if="e.added" class="acp-lbl acp-lbl-built">{{ t.added }}</span><span v-else-if="noChecksum(e)" class="acp-lbl acp-lbl-built">{{ t.no_checksum }}</span><span v-else class="acp-dim acp-small">{{ [e.version, e.authors, e.license].filter(Boolean).join(' · ') }}</span>
              <small>{{ e.built_in ? format(t.built_in_desc, e.name) : e.added ? t.added_desc : noChecksum(e) ? t.no_checksum_desc : e.description }}</small>
            </button>
          </template>
        </div>
        <p class="acp-faint acp-small acp-foot">
          <template v-if="read">{{ readParts[0] }}<relative-time :datetime="at(read)" prefix=""/>{{ readParts[1] }}</template>
          {{ t.list_builtins }}
        </p>
        <div v-if="listError" class="ui warning message">{{ format(t.list_error, listError) }}</div>
      </div>
    </div>

    <div v-if="picked" ref="detail" class="acp-box">
      <div class="acp-hd acp-hd-flex">
        <span class="acp-tile acp-mini" :class="acpTileClass(picked.id)">{{ picked.letter }}</span><span class="tw-flex-1">{{ picked.name }}</span>
        <button type="button" class="ui tiny basic button" @click="picked = null">✕ {{ t.cancel }}</button>
      </div>
      <div class="acp-bd">
        <div class="acp-kv">
          <span class="acp-k">{{ t.made_by }}</span><span>{{ [picked.authors, picked.license].filter(Boolean).join(' · ') }}<template v-if="picked.repository"> · <span class="acp-mono acp-small">{{ repo(picked) }}</span></template></span>
          <span class="acp-k">{{ t.version }}</span><span><b>{{ picked.version }}</b> <span class="acp-dim">{{ t.pinned }}</span></span>
          <span class="acp-k">{{ t.comes_from }}</span>
          <span v-if="picked.package">{{ format(t.package_comes_from, registry(picked), picked.package) }}</span>
          <span v-else>{{ format(t.download_from, picked.source ?? '') }} <span class="acp-dim">{{ machines(picked).join(', ') }}</span></span>
          <template v-if="picked.package">
            <span class="acp-k">{{ t.checksum }}</span><span>{{ format(t.package_checksum, registry(picked)) }}</span>
          </template>
          <template v-else-if="shownSum(picked)">
            <span class="acp-k">{{ t.checksum }}</span>
            <span class="acp-hash"><span class="acp-dim acp-plain">{{ shownSum(picked)!.platform }}:</span> sha256 {{ shownSum(picked)!.sum }}</span>
          </template>
          <span class="acp-k">{{ t.runs }}</span><span class="acp-mono acp-small">{{ runs(picked) }}</span>
        </div>
        <div v-if="missing.length" class="field acp-field">
          <label>{{ t.paste }}</label>
          <div v-for="p in missing" :key="p" class="acp-paste">
            <span class="acp-dim acp-small">{{ platform(p) }}</span>
            <input v-model="pasted[p]" class="acp-input acp-mono" type="text" spellcheck="false" maxlength="64" :aria-label="`${t.paste}: ${platform(p)}`">
          </div>
          <div class="acp-help">{{ format(t.paste_help, picked.name) }}</div>
        </div>

        <div v-if="checking" class="ui info message">{{ format(t.checking, hostName) }}</div>
        <div v-else-if="passed" class="acp-msg acp-msg-ok"><b class="acp-okc">✓ {{ format(t.checked_ok, hostName) }}</b>: {{ format(t.checked_ok_body, picked.name, check!.result.version || picked.version) }}<template v-if="picked.package"> {{ format(t.package_pinned, others(check!.result.others ?? 0)) }}</template></div>
        <div v-else-if="check" class="acp-msg acp-msg-err"><b class="acp-errc">✕ {{ t[`check_${problemKey}`] }}</b> {{ format(t[`check_${problemKey}_body`], hostName) }}</div>
        <div v-if="!hosts.length" class="ui warning message">{{ t.no_hosts }}</div>

        <template v-if="passed">
          <div class="field acp-field">
            <label for="acp-sign-in">{{ t.sign_in }}</label>
            <input id="acp-sign-in" v-model="signIn" class="acp-input acp-mono" type="text" spellcheck="false" required>
            <div class="acp-help">{{ format(check!.result.sign_in ? t.sign_in_named : t.sign_in_typed, picked.name) }}</div>
          </div>
          <div class="field acp-field">
            <label for="acp-mode">{{ t.mode }}</label>
            <input id="acp-mode" v-model="mode" class="acp-input acp-mono" type="text" list="acp-modes" spellcheck="false" maxlength="128">
            <datalist id="acp-modes"><option v-for="m in check!.result.modes ?? []" :key="m" :value="m"/></datalist>
            <div class="acp-help">{{ format(check!.result.modes?.length ? t.mode_named : t.mode_typed, picked.name, (check!.result.modes ?? []).join(', ')) }}</div>
          </div>
          <div class="field acp-field acp-field-tight">
            <label>{{ format(t.can, picked.name) }}</label>
            <div class="acp-feat">
              <span class="acp-y">✓ {{ t.feat_work }}</span><span class="acp-y">✓ {{ t.feat_model }}</span><span class="acp-y">✓ {{ t.feat_tools }}</span><span class="acp-y">✓ {{ t.feat_approvals }}</span>
              <span class="acp-n">{{ t.feat_plan }}</span><span class="acp-n">{{ t.feat_reviews }}</span><span class="acp-n">{{ t.feat_nodes }}</span><span class="acp-n">{{ t.feat_effort }}</span><span class="acp-n">{{ t.feat_resume }}</span>
            </div>
            <div class="acp-help">{{ format(t.crossed, picked.name) }}</div>
          </div>
          <div class="field acp-field">
            <div class="ui checkbox"><input id="acp-terms" v-model="terms" type="checkbox"><label for="acp-terms">{{ format(t.terms, picked.name) }}</label></div>
            <div class="acp-help">{{ format(t.terms_help, picked.name) }}</div>
          </div>
        </template>

        <div v-if="error" class="ui negative message">{{ error }}</div>
        <div class="acp-actions">
          <template v-if="hosts.length > 1">
            <label for="acp-host" class="acp-dim">{{ t.check_on }}</label>
            <select id="acp-host" v-model="host" class="ui compact dropdown">
              <option v-for="h in hosts" :key="h.id" :value="h.id">{{ h.name }}</option>
            </select>
          </template>
          <button type="button" class="ui small basic button" :disabled="checking || !hosts.length" @click="runCheck">{{ check ? t.check_again : hosts.length === 1 ? `${t.check_on} ${hosts[0].name}` : t.check }}</button>
          <span class="tw-flex-1"/>
          <button type="button" class="ui small basic button" @click="picked = null">{{ t.cancel }}</button>
          <button type="button" class="ui small primary button" :disabled="!passed || !terms || !signIn.trim()" @click="allow">{{ format(t.allow, picked.name, picked.version) }}</button>
        </div>
      </div>
    </div>
    <div v-else class="acp-box">
      <div class="acp-bd acp-dim">{{ t.pick }}</div>
    </div>
  </div>
</template>

<style scoped>
/* the values of docs/anorak/design/agents/acp-agents.html, in the theme's colours */
.acp-add {
  display: grid;
  grid-template-columns: 380px minmax(0, 1fr);
  gap: 16px;
  align-items: start;
}

@media (max-width: 991.98px) {
  .acp-add {
    grid-template-columns: minmax(0, 1fr);
  }
}

.acp-box {
  border: 1px solid var(--color-secondary);
  border-radius: 6px;
  overflow: hidden;
  background: var(--color-box-body);
}

.acp-hd {
  padding: 10px 14px;
  background: var(--color-box-header);
  border-bottom: 1px solid var(--color-secondary);
  font-weight: var(--font-weight-semibold);
}

.acp-hd-flex {
  display: flex;
  align-items: center;
  gap: 8px;
}

.acp-bd {
  padding: 12px 14px;
}

.acp-pick {
  margin-top: 8px;
  border: 1px solid var(--color-input-border);
  border-radius: 4px;
  overflow: hidden auto;
  max-height: 560px;
}

.acp-it {
  display: block;
  width: 100%;
  text-align: left;
  padding: 7px 10px;
  border: 0;
  border-top: 1px solid var(--color-secondary);
  background: none;
  color: inherit;
  font: inherit;
  cursor: pointer;
}

.acp-row {
  display: flex;
  align-items: center;
  gap: 8px;
}

.acp-it:first-child {
  border-top: 0;
}

.acp-it small {
  display: block;
  font-size: 12px;
  color: var(--color-text-light-3);
}

.acp-sel {
  background: var(--color-hover);
}

.acp-dis {
  color: var(--color-text-light-3);
  cursor: default;
}

.acp-foot {
  margin: 10px 0 0;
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

.acp-mono {
  font-family: var(--fonts-monospace);
}

.acp-kv {
  display: grid;
  grid-template-columns: 150px minmax(0, 1fr);
  gap: 4px 12px;
  font-size: 13px;
  margin: 0 0 12px;
}

.acp-k {
  color: var(--color-text-light-2);
}

.acp-hash {
  display: block;
  font-family: var(--fonts-monospace);
  font-size: 12px;
  color: var(--color-text-light);
  word-break: break-all;
}

.acp-field {
  margin-bottom: 12px;
}

.acp-field-tight {
  margin-bottom: 6px;
}

.acp-field > label {
  display: block;
  font-weight: var(--font-weight-semibold);
  font-size: 13px;
  margin-bottom: 4px;
}

.acp-field input[type="text"] {
  width: 100%;
}

.acp-input {
  border: 1px solid var(--color-input-border);
  background: var(--color-input-background);
  border-radius: 4px;
  padding: 7px 10px;
  color: var(--color-input-text);
  min-height: 34px;
}

.acp-search {
  display: flex;
  align-items: center;
  gap: 8px;
}

.acp-search input {
  flex: 1;
  border: 0;
  background: none;
  outline: none;
  color: inherit;
  font: inherit;
}

.acp-plain {
  font-family: var(--fonts-regular);
}

.acp-paste {
  display: grid;
  grid-template-columns: 150px minmax(0, 1fr);
  gap: 12px;
  align-items: center;
  margin-bottom: 4px;
}

.acp-help {
  font-size: 12px;
  color: var(--color-text-light-2);
  margin-top: 4px;
}

.acp-msg {
  border: 1px solid;
  border-radius: 4px;
  padding: 10px 12px;
  margin: 0 0 12px;
}

.acp-msg-ok {
  background: var(--color-success-bg);
  border-color: var(--color-success-border);
}

.acp-msg-err {
  background: var(--color-error-bg);
  border-color: var(--color-error-border);
}

.acp-okc {
  color: var(--color-success-text);
}

.acp-errc {
  color: var(--color-error-text);
}

.acp-feat {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
  margin-top: 4px;
}

.acp-feat span {
  border: 1px solid var(--color-secondary);
  border-radius: 99px;
  padding: 1px 9px;
  font-size: 12px;
}

.acp-feat .acp-y {
  color: var(--color-green);
  border-color: color-mix(in srgb, var(--color-green) 45%, transparent);
}

.acp-feat .acp-n {
  color: var(--color-text-light-3);
  text-decoration: line-through;
}

.acp-actions {
  display: flex;
  gap: 8px;
  align-items: center;
}
</style>
