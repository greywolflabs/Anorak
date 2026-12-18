<script setup lang="ts">
import {computed, nextTick, ref} from 'vue';
import {POST} from '../modules/fetch.ts';
import {leavePage} from './pipelineDraft.ts';

type Param = {name: string; type: string; description: string; required: boolean; has_default: boolean; default: string; choices: string[] | null};
type TryCheck = {
  head: string; files: string[]; file: string; repos: {id: number; name: string}[]; repo_id: number;
  branches: string[]; tags: string[]; pulls: {index: number; title: string; ref: string}[]; params: Param[]; problem?: string;
};

// Try draft's dialog: which pipeline, where and on what to run the saved draft, and its inputs; Try opens the page that
// draws the run
const props = defineProps<{
  link: string; page: string; branch: string; texts: Record<string, string>;
  rows?: () => {path: string; version: number}[]; // Try first: the person's unsaved changes, read when each request goes
}>();
const picks = () => props.rows ? {rows: props.rows()} : {};
const emit = defineEmits<{close: []}>();
const t = props.texts;

const dialog = ref<HTMLDialogElement | null>(null);
const check = ref<TryCheck | null>(null);
const on = ref('');
const values = ref<Record<string, string>>({});
const fields = ref<Record<string, string>>({});
const error = ref('');
const busy = ref(false);
const repoName = computed(() => check.value?.repos.find((r) => r.id === check.value!.repo_id)?.name ?? '');
const name = (p: string) => p.split('/').pop()!.replace(/\.ya?ml$/, '');

// ask reads what the dialog offers for a pipeline and repo, keeping the ref and inputs typed while they still apply
async function ask(file = '', repoID = 0): Promise<void> {
  busy.value = true;
  try {
    const resp = await POST(props.link, {data: {check: true, page: props.page, file, repo_id: repoID, branch: props.branch, ...picks()}});
    const json = await resp.json();
    if (!resp.ok) {
      error.value = json.errorMessage ?? resp.statusText;
      return;
    }
    const c = json as TryCheck;
    const refs = [...c.branches.map((b) => `refs/heads/${b}`), ...c.tags.map((tag) => `refs/tags/${tag}`), ...c.pulls.map((p) => p.ref)];
    if (!refs.includes(on.value)) on.value = refs[0] ?? '';
    values.value = Object.fromEntries(c.params.map((p) => [p.name, values.value[p.name] ?? (p.has_default ? p.default : '')]));
    check.value = c;
  } catch (err) {
    error.value = String(err);
  } finally {
    busy.value = false;
  }
}

async function open() {
  error.value = '';
  fields.value = {};
  await ask(check.value?.file, check.value?.repo_id);
  await nextTick();
  dialog.value!.showModal();
}
defineExpose({open});

function pick(file: string, repoID: number) {
  fields.value = {};
  error.value = '';
  ask(file, repoID);
}

async function go() {
  const c = check.value!;
  busy.value = true;
  error.value = '';
  fields.value = {};
  try {
    const params = Object.fromEntries(Object.entries(values.value).filter(([, v]) => v !== ''));
    const resp = await POST(props.link, {data: {file: c.file, repo_id: c.repo_id, ref: on.value, params, head: c.head, branch: props.branch, ...picks()}});
    const json = await resp.json();
    if (resp.ok) {
      leavePage(json.link); // the page draws the run, live
      return;
    }
    if (resp.status === 409 && json.moved) await ask(c.file, c.repo_id);
    if (resp.status === 422 && json.fields) fields.value = json.fields;
    else error.value = json.errorMessage ?? resp.statusText;
  } catch (err) {
    error.value = String(err);
  }
  busy.value = false;
}

function close() {
  if (busy.value) return;
  dialog.value?.close();
  emit('close');
}
</script>

<template>
  <dialog ref="dialog" class="pb-mbox" aria-labelledby="pb-try-h" @cancel.prevent="close">
    <div>
      <div id="pb-try-h" class="pb-mbox-h">{{ t.try_title }}</div>
      <div class="pb-mbox-b" data-testid="try-dialog">
        <template v-if="check">
          <div v-if="check.files.length > 1">
            <label class="pb-lbl" for="pb-try-file">{{ t.try_pipeline }}</label>
            <select id="pb-try-file" class="pb-in tw-font-mono" :value="check.file" :disabled="busy" @change="pick(($event.target as HTMLSelectElement).value, check.repo_id)">
              <option v-for="f in check.files" :key="f" :value="f">{{ name(f) }}</option>
            </select>
          </div>
          <div v-if="check.repos.length > 1">
            <label class="pb-lbl" for="pb-try-repo">{{ t.try_repo }}</label>
            <select id="pb-try-repo" class="pb-in" :value="check.repo_id" :disabled="busy" @change="pick(check.file, Number(($event.target as HTMLSelectElement).value))">
              <option v-for="r in check.repos" :key="r.id" :value="r.id">{{ r.name }}</option>
            </select>
          </div>
          <div>
            <label class="pb-lbl" for="pb-try-on">{{ check.repos.length > 1 ? t.try_on : `${t.try_on} · ${repoName}` }}</label>
            <select id="pb-try-on" v-model="on" class="pb-in tw-font-mono" :disabled="busy" @change="delete fields.ref">
              <optgroup :label="t.try_branches">
                <option v-for="b in check.branches" :key="b" :value="`refs/heads/${b}`">{{ b }}</option>
              </optgroup>
              <optgroup v-if="check.tags.length" :label="t.try_tags">
                <option v-for="tag in check.tags" :key="tag" :value="`refs/tags/${tag}`">{{ tag }}</option>
              </optgroup>
              <optgroup v-if="check.pulls.length" :label="t.try_pulls">
                <option v-for="p in check.pulls" :key="p.ref" :value="p.ref">#{{ p.index }} {{ p.title }}</option>
              </optgroup>
            </select>
            <div v-if="fields.ref" class="pb-err">{{ fields.ref }}</div>
          </div>
          <div v-for="p in check.params" :key="p.name">
            <label class="pb-lbl tw-font-mono" :for="`pb-try-param-${p.name}`">{{ p.name }}{{ p.required ? ' *' : '' }}</label>
            <select v-if="p.type === 'choice'" :id="`pb-try-param-${p.name}`" v-model="values[p.name]" class="pb-in tw-font-mono" :disabled="busy">
              <option v-if="!p.required" value=""/>
              <option v-for="o in p.choices ?? []" :key="o" :value="o">{{ o }}</option>
            </select>
            <select v-else-if="p.type === 'boolean'" :id="`pb-try-param-${p.name}`" v-model="values[p.name]" class="pb-in tw-font-mono" :disabled="busy">
              <option value="true">true</option>
              <option value="false">false</option>
            </select>
            <input v-else :id="`pb-try-param-${p.name}`" v-model="values[p.name]" class="pb-in tw-font-mono" :type="p.type === 'number' ? 'number' : 'text'" :title="p.description" :disabled="busy">
            <div v-if="fields[`params.${p.name}`]" class="pb-err">{{ fields[`params.${p.name}`] }}</div>
          </div>
          <div class="pb-note">{{ t.try_note }}</div>
          <div v-if="check.problem" class="pb-err">{{ check.problem }}</div>
        </template>
        <div v-if="error" class="pb-err">{{ error }}</div>
        <div class="pb-row">
          <span class="tw-flex-1"/>
          <button type="button" class="pb-btn" :disabled="busy" @click="close">{{ t.cancel }}</button>
          <button type="button" class="pb-btn on" :disabled="busy || !check || Boolean(check.problem) || !on" data-testid="try-go" @click="go">{{ busy ? t.trying : t.try_go }}</button>
        </div>
      </div>
    </div>
  </dialog>
</template>
