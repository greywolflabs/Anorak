<script setup lang="ts">
import {computed, onBeforeUnmount, onMounted, ref, toRaw} from 'vue';
import {POST} from '../modules/fetch.ts';
import PipelineProposeBar from './PipelineProposeBar.vue';
import {usePipelineDraft} from './pipelineDraft.ts';
import {format} from './PipelineNodeEditor.utils.ts';
import {useAppliedText} from './pipelineNodeFile.ts';
import PipelineOnEvents, {type EventSpec, type OnInput, type OnOp, type OnView} from './PipelineOnEvents.vue';

// StartRule is a pipeline file's start rule: its status, cancel-older, and why it can't be used as written; in a shared
// pipeline repository also whether it runs there, and who else uses it
type StartRule = {
  status: string; cancel_older: boolean; problems?: string[]; notes?: string[]; shared?: boolean; runs_here?: boolean;
  used_by?: number; used_by_link?: string; here?: string; runs_link?: string;
};
// Switch is the pipeline's On switch, which repository admins flip at once, outside the draft
type Switch = {on: boolean; can: boolean; pending?: boolean; link?: string; also?: string};
// StartsIn is a code repository linking the pipeline repository, with the file's row there and its own On switch
type StartsIn = {
  repo: string; link: string; on: boolean; can: boolean; switch?: string; events?: string; off?: string;
  blocked?: string; use_link?: string; to_linked?: string; taken?: string; error?: string;
};
type StartsOnData = {
  view: OnView; content: string; blob: string; repo: string; branch?: string; file: string; edit_link?: string; propose_link?: string;
  propose_off?: string; node_link?: string; files_link?: string; read_only?: string; events: EventSpec[]; input_types: string[];
  file_link: string; texts: Record<string, string>; rule?: StartRule; switch?: Switch; starts_in?: StartsIn[];
};

const props = defineProps<{data: StartsOnData; page: HTMLElement}>();
const t = props.data.texts;
const editable = !props.data.read_only;
const view = ref<OnView>(props.data.view);
const rule = ref<StartRule | undefined>(props.data.rule); // a pipeline file: its on: is its start rule
const pipelineFile = Boolean(props.data.rule);
const sw = ref<Switch | undefined>(props.data.switch);
const startsIn = ref<StartsIn[]>(props.data.starts_in ?? []);
const d = usePipelineDraft(props.data, editable, onReset);
const {draft, stale, busy, frozen, locked} = d;
const error = ref('');

const eventOf = (name: string) => view.value.events.find((e) => e.name === name)!;

function answered(json: {content: string; on: OnView; rule?: StartRule}, changes: number) {
  view.value = json.on;
  if (json.rule) rule.value = {...rule.value!, ...json.rule}; // who uses it and the links stay as the page read them
  if (json.content !== draft.value.content) d.commit(json.content, changes);
}

// the YAML tab edits the whole file's draft through the page's queue, as a node file's page does
const f = useAppliedText(props.data.content, d.queue, async (content, live) => {
  const resp = await POST(props.data.edit_link!, {data: {branch: props.data.branch, file: props.data.file, content, starts_on: true, overlay: d.overlay()}});
  const json = await resp.json();
  if (!live()) return null;
  if (!resp.ok) return json.errorMessage ?? resp.statusText;
  answered(json, 1);
  return '';
});
const {text, apply} = f;
function onReset() {
  view.value = props.data.view;
  rule.value = props.data.rule;
  f.reset(props.data.content);
  error.value = '';
}

// new event objects draw every field again, so a refused one shows what the draft has
const resync = () => { view.value = structuredClone(toRaw(view.value)) };
function edit(ops: OnOp[]) {
  if (!editable) return Promise.resolve();
  return d.queue(async (live, markFailed) => {
    try {
      const resp = await POST(props.data.edit_link!, {data: {branch: props.data.branch, file: props.data.file, content: draft.value.content, on_ops: ops, overlay: d.overlay()}});
      const json = await resp.json();
      if (!live()) return;
      if (!resp.ok) {
        markFailed();
        error.value = json.errorMessage ?? resp.statusText;
        resync();
        return;
      }
      error.value = '';
      answered(json, ops.length);
      f.reset(json.content);
    } catch (err) {
      markFailed();
      error.value = String(err);
      resync();
    }
  });
}
// the anorak: block: the status the file's name gives is left out, and so is letting both runs go on
const stem = props.data.file.split('/').pop()!.replace(/\.ya?ml$/, '');
function setAnorak(change: {status?: string; cancel_older?: boolean; runs_here?: boolean}) {
  const r = rule.value!;
  let status = (change.status ?? r.status).trim().replace(/^anorak\//, '');
  if (status === stem) status = '';
  return edit([{op: 'set_anorak', status, cancel_older: change.cancel_older ?? r.cancel_older, runs_here: change.runs_here}]);
}
// a %s in a line is a link or a bold count, which the template puts between the line's two halves
const around = (line: string) => line.split('%s') as [string, string];
const usedCount = computed(() => format(rule.value?.used_by === 1 ? t.runs_here_count_1 : t.runs_here_count_n, rule.value?.used_by ?? 0));

// the On switch works at once, as the Triggers page's enable and disable do
const switching_ = ref(false);
async function flip() {
  const s = sw.value!;
  if (!s.can || s.pending || !s.link || switching_.value) return;
  switching_.value = true;
  try {
    const resp = await POST(`${s.link}${s.on ? 'disable' : 'enable'}`);
    if (resp.ok) s.on = !s.on;
    else error.value = resp.statusText;
  } catch (err) {
    error.value = String(err);
  } finally {
    switching_.value = false;
  }
}

// a linked repository's switch works at once too, in that repository, for its admins
async function flipIn(r: StartsIn) {
  if (!r.can || !r.switch || switching_.value) return;
  switching_.value = true;
  try {
    const resp = await POST(`${r.switch}${r.on ? 'disable' : 'enable'}`);
    if (resp.ok) r.on = !r.on;
    else error.value = resp.statusText;
  } catch (err) {
    error.value = String(err);
  } finally {
    switching_.value = false;
  }
}

// Switch to linked stops the use there, so the file gets its linked row instead
async function toLinked(r: StartsIn) {
  if (!r.to_linked || switching_.value || !window.confirm(format(t.starts_in_switch_confirm, r.blocked!))) return;
  switching_.value = true;
  try {
    const resp = await POST(r.to_linked);
    if (resp.ok) window.location.reload();
    else error.value = (await resp.json().catch(() => ({})))?.errorMessage || resp.statusText;
  } catch (err) {
    error.value = String(err);
  } finally {
    switching_.value = false;
  }
}

const inputs = computed(() => eventOf('workflow_dispatch')?.inputs ?? []);
const setInput = (input: OnInput, change: Partial<OnInput>) => {
  const next = {...input, ...change};
  if (next.type !== 'choice') delete next.options;
  return edit([{op: 'set_input', input: next}]);
};
const optionsOf = (s: string) => s.split(',').map((x) => x.trim()).filter(Boolean);
function addInput(e: Event) {
  const input = e.target as HTMLInputElement;
  const name = input.value.trim();
  input.value = '';
  if (!name) return;
  if (inputs.value.some((i) => i.name === name)) {
    error.value = format(t.input_taken, name);
    return;
  }
  edit([{op: 'add_input', input: {name, type: 'string'}}]);
}

// the bar's Visual | Edit in YAML tabs belong to the page template; the form opens unless on: can't be edited there
const tabs = Array.from(props.page.querySelectorAll<HTMLButtonElement>('[data-pb-view]'));
const tab = ref<'form' | 'yaml'>(props.data.view.locked ? 'yaml' : 'form');
function showTab(name: 'form' | 'yaml') {
  tab.value = name;
  for (const b of tabs) {
    const on = b.getAttribute('data-pb-view') === name;
    b.classList.toggle('on', on);
    b.setAttribute('aria-selected', String(on));
    b.tabIndex = on ? 0 : -1;
  }
}
const switching = ref(false);
async function switchTab(name: 'form' | 'yaml') {
  if (name === tab.value || switching.value) return;
  switching.value = true;
  try {
    if (name === 'form' && f.dirty.value) {
      await apply(true);
      if (f.failed.value) return;
    }
    await d.drain();
    if (name === 'yaml' && !f.dirty.value) text.value = draft.value.content;
    if (name === 'form' && view.value.locked) return;
  } finally {
    switching.value = false;
  }
  showTab(name);
}
const onTabClick = (e: Event) => switchTab((e.currentTarget as HTMLElement).getAttribute('data-pb-view') as 'form' | 'yaml');

const blocked = computed(() => props.data.propose_off || (stale.value ? t.stale : '') || (f.failed.value ? t.unapplied : ''));
const showBar = computed(() => d.cs.live !== null || d.cs.total.value > 0 || d.opened.value !== null || d.bar !== null);
const onBeforeUnload = (e: BeforeUnloadEvent) => {
  if (busy.value > 0 || f.dirty.value || !d.storable.value && d.cs.total.value > 0) e.preventDefault();
};
onMounted(async () => {
  for (const b of tabs) b.addEventListener('click', onTabClick);
  window.addEventListener('beforeunload', onBeforeUnload);
  const stored = d.restore();
  if (stored && stored.content !== props.data.content) {
    text.value = stored.content;
    await apply(true);
  }
  showTab(f.failed.value || view.value.locked ? 'yaml' : 'form');
});
onBeforeUnmount(() => {
  for (const b of tabs) b.removeEventListener('click', onTabClick);
  window.removeEventListener('beforeunload', onBeforeUnload);
});
</script>

<template>
  <div :class="['pb-ep', {'pb-ep-side': !pipelineFile}]">
    <div class="pb-ep-main">
      <div class="pb-form">
        <div v-if="stale" class="pb-warn">{{ t.stale }} <button type="button" class="pb-addl" @click="d.reload">{{ t.stale_reload }}</button></div>
        <div v-if="error" class="pb-warn" role="alert">{{ error }}</div>
        <template v-if="tab === 'form' && !view.locked">
          <div class="tw-flex tw-flex-col tw-gap-[10px]" :inert="switching || frozen || locked || undefined">
            <div v-if="rule && (rule.shared || startsIn.length)" class="pb-card pb-here" data-testid="starts-in">
              <div class="pb-card-h">{{ t.starts_in }}</div>
              <div class="pb-card-b tw-flex tw-flex-col tw-gap-2">
                <div v-for="r in startsIn" :key="r.repo" class="tw-flex tw-flex-col tw-gap-1" data-testid="starts-in-repo">
                  <div class="pb-row">
                    <a :href="r.link" class="tw-font-mono">{{ r.repo }}</a>
                    <span class="pb-faint">{{ t.starts_in_linked }}</span>
                    <span class="pb-faint tw-flex-1 gt-ellipsis">{{ r.events }}</span>
                    <template v-if="r.switch">
                      <span class="pb-faint">{{ r.on ? t.on : t.off }}</span>
                      <button type="button" :class="['pb-tog', {off: !r.on}]" role="switch" :aria-checked="r.on" :aria-label="`${r.repo} ${t.on}`" :disabled="!r.can || switching_" @click="flipIn(r)"/>
                    </template>
                  </div>
                  <div v-if="r.off" class="pb-note">{{ r.off }}</div>
                  <div v-if="r.blocked" class="pb-note">
                    {{ format(t.starts_in_blocked, r.blocked) }} · <a :href="r.use_link">{{ t.starts_in_open }}</a>
                    <template v-if="r.to_linked"> · <button type="button" class="pb-addl" :disabled="switching_" @click="toLinked(r)">{{ t.starts_in_switch }}</button></template>
                  </div>
                  <div v-else-if="r.taken" class="pb-note">{{ format(t.starts_in_taken, r.taken) }}</div>
                  <div v-else-if="!r.switch" class="pb-note">{{ t.starts_in_pending }}</div>
                  <div v-if="r.error" class="pb-warn">{{ format(t.starts_in_error, r.error) }}</div>
                </div>
                <div v-if="!startsIn.length && rule.shared" class="pb-note">{{ t.starts_in_none }}</div>
                <div v-if="rule.shared" class="tw-flex tw-flex-col tw-gap-1" data-testid="runs-here">
                  <div class="pb-row">
                    <span id="pb-here-label" class="tw-font-mono">{{ rule.here }}</span>
                    <span class="pb-faint tw-flex-1">{{ t.starts_in_this }}</span>
                    <span class="pb-seg" role="radiogroup" aria-labelledby="pb-here-label">
                      <button type="button" :class="{on: !rule.runs_here}" role="radio" :aria-checked="!rule.runs_here" :disabled="!editable" @click="rule.runs_here && setAnorak({runs_here: false})">{{ t.off }}</button>
                      <button type="button" :class="{on: rule.runs_here}" role="radio" :aria-checked="Boolean(rule.runs_here)" :disabled="!editable" @click="!rule.runs_here && setAnorak({runs_here: true})">{{ t.on }}</button>
                    </span>
                  </div>
                  <div v-if="rule.runs_here">
                    {{ around(t.runs_here_on)[0] }}<b>{{ rule.here }}</b>{{ around(t.runs_here_on)[1] }}
                    {{ around(t.runs_here_runs)[0] }}<a :href="rule.runs_link">{{ t.runs_here_runs_link }}</a>{{ around(t.runs_here_runs)[1] }}
                  </div>
                  <div v-else>{{ t.runs_here_off }}</div>
                  <div v-if="rule.runs_here && rule.used_by" class="pb-note">
                    {{ around(rule.used_by === 1 ? t.runs_here_also_1 : t.runs_here_also_n)[0] }}<b>{{ usedCount }}</b>{{ around(rule.used_by === 1 ? t.runs_here_also_1 : t.runs_here_also_n)[1] }}
                  </div>
                  <div v-else-if="!rule.runs_here" class="pb-note">
                    <template v-if="rule.used_by">{{ format(t.runs_here_used, usedCount) }} · <a :href="rule.used_by_link">{{ t.runs_here_see }}</a></template>
                    <template v-else>{{ t.runs_here_unused }}</template>
                  </div>
                </div>
              </div>
            </div>
            <div v-if="rule?.problems?.length" class="pb-warn" role="alert">
              {{ t.problems }}
              <div v-for="pr in rule.problems" :key="pr" class="tw-font-mono">{{ pr }}</div>
            </div>
            <div v-if="rule?.notes?.length" class="pb-note">{{ t.notes }} <span class="tw-font-mono">{{ rule.notes.join(' · ') }}</span></div>
            <div v-if="sw?.also" class="pb-note">{{ format(t.also, sw.also) }}</div>
            <div v-if="pipelineFile && (!rule?.shared || rule.runs_here) && !view.events.some((v) => data.events.some((e) => e.name === v.name))" class="pb-note">
              {{ t.nothing_run }}
            </div>
            <PipelineOnEvents :view="view" :events="data.events" :texts="t" :editable="editable" :grid="pipelineFile" :keep-one="!pipelineFile" @edit="edit">
              <template #dispatch>
                <template v-if="!pipelineFile">
                  <div v-if="inputs.length" class="pb-inr pb-lbl"><span>{{ t.input }}</span><span>{{ t.type }}</span><span>{{ t.required }}</span><span>{{ t.default }}</span><span/></div>
                  <span v-else class="pb-faint">{{ t.no_inputs }}</span>
                  <template v-for="input in inputs" :key="input.name">
                    <div v-if="input.locked" class="pb-note">{{ format(t.input_locked, input.name) }}</div>
                    <template v-else>
                      <div class="pb-inr">
                        <input class="pb-in tw-font-mono" :value="input.name" disabled :aria-label="t.input">
                        <select class="pb-in" :value="input.type || 'string'" :disabled="!editable" :aria-label="`${input.name} ${t.type}`" @change="setInput(input, {type: ($event.target as HTMLSelectElement).value, ...(($event.target as HTMLSelectElement).value === 'choice' ? {options: input.options?.length ? input.options : ['a', 'b'], default: ''} : {})})">
                          <option v-for="ty in data.input_types" :key="ty" :value="ty">{{ ty }}</option>
                        </select>
                        <button type="button" :class="['pb-tog', {off: !input.required}]" :disabled="!editable" role="switch" :aria-checked="Boolean(input.required)" :aria-label="`${input.name} ${t.required}`" @click="setInput(input, {required: !input.required})"/>
                        <input class="pb-in" :value="input.default ?? ''" :disabled="!editable" :aria-label="`${input.name} ${t.default}`" @change="setInput(input, {default: ($event.target as HTMLInputElement).value.trim()})">
                        <button v-if="editable" type="button" class="pb-x" :aria-label="format(t.remove_x, input.name)" @click="edit([{op: 'remove_input', name: input.name}])">×</button>
                        <span v-else/>
                      </div>
                      <input class="pb-in" :value="input.description ?? ''" :disabled="!editable" :placeholder="t.description" :aria-label="`${input.name} ${t.description}`" @change="setInput(input, {description: ($event.target as HTMLInputElement).value.trim()})">
                      <div v-if="input.type === 'choice'" class="pb-note">
                        <label :for="`pb-opts-${input.name}`">{{ format(t.options_hint, input.name) }}</label>
                        <input :id="`pb-opts-${input.name}`" class="pb-in" :value="(input.options ?? []).join(', ')" :disabled="!editable" @change="setInput(input, {options: optionsOf(($event.target as HTMLInputElement).value)})">
                      </div>
                    </template>
                  </template>
                  <input v-if="editable" class="pb-in tw-font-mono" :placeholder="t.add_input" :aria-label="t.input_name" @keydown.enter.prevent="addInput" @change="addInput">
                </template>
              </template>
            </PipelineOnEvents>
            <template v-if="pipelineFile">
              <div class="pb-cmp">
                <div>
                  <label class="pb-lbl" for="pb-status">{{ t.status }}</label>
                  <div class="pb-prefixed tw-font-mono"><span>anorak/</span><input id="pb-status" class="pb-in tw-font-mono" :value="rule!.status" :disabled="!editable" @change="setAnorak({status: ($event.target as HTMLInputElement).value})"></div>
                </div>
                <div>
                  <label class="pb-lbl" for="pb-newer">{{ t.newer }}</label>
                  <select id="pb-newer" class="pb-in" :value="rule!.cancel_older ? 'cancel' : 'both'" :disabled="!editable" @change="setAnorak({cancel_older: ($event.target as HTMLSelectElement).value === 'cancel'})">
                    <option value="cancel">{{ t.newer_cancel }}</option>
                    <option value="both">{{ t.newer_both }}</option>
                  </select>
                </div>
              </div>
            </template>
            <div v-if="view.kept?.length" class="pb-kept">
              <div class="pb-row"><b>{{ t.kept }}</b><span class="tw-flex-1"/><button type="button" class="pb-btn" @click="switchTab('yaml')">{{ t.edit_as_text }}</button></div>
              <div v-for="k in view.kept" :key="k" class="tw-font-mono">{{ k }}</div>
              <div class="pb-note">{{ t.kept_note }}</div>
            </div>
          </div>
        </template>
        <template v-else>
          <div v-if="view.locked" class="pb-note">{{ format(t.locked, view.locked) }}</div>
          <div v-if="f.error.value" class="pb-warn" role="alert">{{ f.error.value }}</div>
          <textarea
            v-model="text" class="pb-yaml pb-yaml-edit" spellcheck="false" :readonly="!editable || switching || frozen || locked"
            :aria-label="t.edit_in_yaml" :rows="Math.max(8, text.split('\n').length + 1)" @input="f.dirty.value = true" @change="apply()"
          />
        </template>
      </div>
    </div>
    <aside v-if="!pipelineFile" class="pb-side" :aria-label="t.writes">
      <div class="pb-lbl">{{ t.writes }}</div>
      <pre class="pb-val tw-font-mono">{{ view.text || 'on:' }}</pre>
      <div class="pb-note">{{ t.writes_note }}</div>
    </aside>
  </div>
  <Teleport v-if="sw" to="#pb-starts-switch">
    <span class="pb-faint">{{ sw.pending ? t.goes_on : sw.on ? t.on : t.off }}</span>
    <button type="button" :class="['pb-tog', {off: !sw.on}]" role="switch" :aria-checked="sw.on" :aria-label="t.on" :disabled="!sw.can || sw.pending || switching_" @click="flip"/>
  </Teleport>
  <Teleport v-if="showBar" to="#pb-save-slot">
    <PipelineProposeBar :d="d" :file="data.file" :texts="t" :blocked="blocked" :files-link="data.files_link" @discard="d.reset"/>
  </Teleport>
</template>
