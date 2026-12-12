<script setup lang="ts">
import {computed, nextTick, ref} from 'vue';
import {GET, POST} from '../modules/fetch.ts';
import SvgIcon from './SvgIcon.vue';
import {pickTemplate, withBranch, type Branch, type Template} from './FleetTrialDialog.utils.ts';

type Hint = {before: string; code: string; after: string};
type Job = {id: number; name: string; where: string; link: string; dot: string; state: string; rerun: boolean; hints: Hint[]};

const props = defineProps<{data: {link: string; texts: Record<string, string>}}>();
const emit = defineEmits<{started: []}>();
const t = props.data.texts;

const dialog = ref<HTMLDialogElement | null>(null);
const shown = ref(false);
const branches = ref<Branch[]>([]);
const branch = ref('');
const templates = ref<Template[]>([]);
const template = ref('');
const jobs = ref<Job[]>([]);
const commit = ref(''); // the branch head the templates and jobs were read at, which Start sends
const job = ref(0);
const error = ref('');
const loading = ref(0);
const sending = ref(false);
const fixed = ref(false); // opened on one branch, a draft's: no branch list
let seq = 0; // each pick bumps it, so the answer to an older pick is dropped

const branchHead = computed(() => (commit.value || branches.value.find((b) => b.name === branch.value)?.commit || '').slice(0, 7));
const changed = computed(() => templates.value.find((x) => x.name === template.value)?.changed ?? false);
const canStart = computed(() => job.value > 0 && commit.value !== '' && !sending.value && !loading.value);

async function getJSON(path: string, query: Record<string, string> = {}) {
  const q = new URLSearchParams(query).toString();
  const resp = await GET(`${props.data.link}${path}${q ? `?${q}` : ''}`);
  const json = await resp.json();
  if (!resp.ok) throw new Error(json.errorMessage ?? resp.statusText);
  return json;
}

// load runs one step of the dialog's reads for the pick it was started for
async function load(at: number, step: () => Promise<void>) {
  loading.value++;
  try {
    await step();
  } catch (err) {
    if (at === seq) error.value = err instanceof Error ? err.message : String(err);
  } finally {
    loading.value--;
  }
}

// loadJobs reads the template's jobs at the commit its templates were read at
async function loadJobs(at: number, keepJob = 0) {
  jobs.value = [];
  job.value = 0;
  if (!template.value || !commit.value) return;
  await load(at, async () => {
    const json = await getJSON('/jobs', {branch: branch.value, commit: commit.value, template: template.value});
    if (at !== seq) return;
    jobs.value = json.jobs;
    job.value = jobs.value.some((j) => j.id === keepJob) ? keepJob : jobs.value[0]?.id ?? 0;
  });
}

// loadTemplates reads the branch's templates at its head, then the jobs at that same commit
async function loadTemplates(at: number, keep = '', keepJob = 0) {
  templates.value = [];
  template.value = '';
  commit.value = '';
  jobs.value = [];
  job.value = 0;
  if (!branch.value) return;
  let ok = false;
  await load(at, async () => {
    const json = await getJSON('/templates', {branch: branch.value});
    if (at !== seq) return;
    templates.value = json.templates;
    commit.value = json.commit;
    template.value = pickTemplate(templates.value, keep);
    ok = true;
  });
  if (ok) await loadJobs(at, keepJob);
}

// loadBranches lists the branches, with want picked even when it isn't listed, then reads its templates and jobs; a
// fixed branch is the one list entry
async function loadBranches(at: number, want = '', keep = '', keepJob = 0) {
  if (fixed.value) {
    branches.value = [{name: want, commit: ''}];
    branch.value = want;
    await loadTemplates(at, keep, keepJob);
    return;
  }
  let ok = false;
  await load(at, async () => {
    const json = await getJSON('/branches');
    if (at !== seq) return;
    ({branches: branches.value, branch: branch.value} = withBranch(json.branches, want));
    ok = true;
  });
  if (ok) await loadTemplates(at, keep, keepJob);
}

async function onBranch() {
  error.value = '';
  await loadTemplates(++seq);
}

async function onTemplate() {
  error.value = '';
  await loadJobs(++seq);
}

// open shows the dialog, with a branch and template filled in; fixed keeps it on that branch, as the Edit tab's Try
// template does for a draft
async function open(want: {branch?: string; template?: string; fixed?: boolean} = {}) {
  const at = ++seq;
  error.value = '';
  fixed.value = Boolean(want.fixed && want.branch);
  shown.value = true;
  await nextTick();
  if (!dialog.value!.open) dialog.value!.showModal();
  branches.value = [];
  branch.value = '';
  await loadBranches(at, want.branch, want.template);
}

function close() {
  if (sending.value) return;
  seq++;
  dialog.value?.close();
  shown.value = false;
}

async function start() {
  if (!canStart.value) return;
  sending.value = true;
  error.value = '';
  try {
    const resp = await POST(props.data.link, {data: {branch: branch.value, commit: commit.value, template: template.value, job_id: job.value}});
    const json = await resp.json();
    if (!resp.ok) {
      error.value = json.errorMessage ?? resp.statusText;
      sending.value = false;
      await loadBranches(++seq, branch.value, template.value, job.value); // read it all again, keeping the picks still there
      return;
    }
    sending.value = false;
    close();
    emit('started');
  } catch (err) {
    error.value = String(err);
  } finally {
    sending.value = false;
  }
}

defineExpose({open});
</script>

<template>
  <dialog v-if="shown" ref="dialog" class="fl-mbox" aria-labelledby="fl-try-h" @cancel.prevent="close">
    <div id="fl-try-h" class="fl-mh">{{ t.title }}</div>
    <div class="fl-mb">
      <div class="fl-g2">
        <div>
          <label class="fl-lbl" :for="fixed ? undefined : 'fl-try-branch'">{{ t.branch }}</label>
          <span class="fl-in fl-sel">
            <span class="fl-mono">{{ branch }}</span>
            <span v-if="branchHead" class="fl-faint">· {{ t.head }} <span class="fl-sha">{{ branchHead }}</span></span>
            <span class="tw-flex-1"/>
            <SvgIcon v-if="!fixed" name="octicon-chevron-down" :size="12"/>
            <select v-if="!fixed" id="fl-try-branch" v-model="branch" :disabled="sending" @change="onBranch">
              <option v-for="b in branches" :key="b.name" :value="b.name">{{ b.name }}{{ b.commit ? ` · ${t.head} ${b.commit}` : '' }}</option>
            </select>
          </span>
        </div>
        <div>
          <label class="fl-lbl" for="fl-try-template">{{ t.template }}</label>
          <span class="fl-in fl-sel">
            <span class="fl-mono">{{ template }}</span>
            <span v-if="changed" class="fl-faint">· {{ t.changed }}</span>
            <span class="tw-flex-1"/>
            <SvgIcon name="octicon-chevron-down" :size="12"/>
            <select id="fl-try-template" v-model="template" :disabled="sending" @change="onTemplate">
              <option v-for="x in templates" :key="x.name" :value="x.name">{{ x.name }}{{ x.changed ? ` · ${t.changed}` : '' }}</option>
            </select>
          </span>
        </div>
      </div>
      <div>
        <span id="fl-try-job" class="fl-lbl fl-lbl-tight">{{ t.job }}</span>
        <div class="fl-pnote">{{ t.job_hint }}</div>
      </div>
      <div class="fl-jl" role="radiogroup" aria-labelledby="fl-try-job" :aria-busy="loading > 0">
        <label v-for="j in jobs" :key="j.id" class="fl-jr" :class="{on: j.id === job}">
          <input v-model="job" type="radio" name="fl-try-job" class="fl-rad" :value="j.id" :disabled="sending">
          <span class="fl-jl1">
            <span class="fl-jn">{{ j.name }}</span><span class="fl-faint">·</span>
            <span class="fl-dim">{{ j.where }}</span><span class="fl-faint">·</span>
            <span class="fl-jst"><i class="fl-dot" :class="j.dot"/>{{ j.state }}</span>
          </span>
          <span v-if="j.rerun" class="fl-jw fl-faint">{{ t.rerun }}</span>
          <span v-for="(h, i) in j.hints" :key="i" class="fl-jw">
            <SvgIcon name="octicon-alert" :size="12" class="fl-jwi"/><span>{{ h.before }}<span class="fl-tcode">{{ h.code }}</span>{{ h.after }}</span>
          </span>
        </label>
        <div v-if="!jobs.length" class="fl-jr fl-jr-none fl-faint">
          {{ loading ? t.reading : !branches.length ? t.no_branches : template ? t.no_jobs : '' }}
        </div>
      </div>
      <div class="fl-pnote">{{ t.note }}</div>
      <div v-if="error" class="fl-err fl-pre">{{ error }}</div>
      <div class="fl-row">
        <span class="tw-flex-1"/>
        <button type="button" class="fl-btn" :disabled="sending" @click="close">{{ t.cancel }}</button>
        <button type="button" class="fl-btn fl-bp" :disabled="!canStart" @click="start">{{ t.start }}</button>
      </div>
    </div>
  </dialog>
</template>
