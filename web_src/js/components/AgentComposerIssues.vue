<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, shallowRef, triggerRef, useTemplateRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {GET} from '../modules/fetch.ts';
import {issueIcon, issueSearchUrl, maxIssueLinks} from '../features/agents/task-issues.ts';
import type {PromptSurface} from '../features/agents/prompt-surface.ts';
import {
  composerRef, foundComposerIssues, fromApiIssue, issueInfoUrl, issueRefs, issuesFieldValue, readIssuesField, refKey,
  type ComposerIssue,
} from '../features/agents/composer-issues.ts';

// The composer's linked issues: chips over its row, the Link issue button in the row (buttonSlot), and "Link #N?" for
// the issues the instruction names, which never link on their own. The picks live in the form's issues field (field),
// which its owner writes on change.
const emit = defineEmits<{change: [value: string]}>();
const props = defineProps<{
  field: HTMLInputElement, surface: PromptSurface, buttonSlot: HTMLElement, texts: Record<string, string>,
  repoId: number, repoName: string, busy: boolean,
}>();

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));

const picked = shallowRef<ComposerIssue[]>(readIssuesField(props.field.value));
const full = computed(() => picked.value.length >= maxIssueLinks);
const pickedKeys = computed(() => new Set(picked.value.map((i) => refKey(i.repo, i.number))));

function save(issues: ComposerIssue[]) {
  picked.value = issues;
  emit('change', issuesFieldValue(issues));
}
function add(issue: ComposerIssue) {
  if (props.busy || full.value || picked.value.some((i) => i.id === issue.id)) return;
  save([...picked.value, issue]);
}
function remove(issue: ComposerIssue) {
  if (!props.busy) save(picked.value.filter((i) => i !== issue));
}
function toggleCloses(issue: ComposerIssue) {
  if (!props.busy) save(picked.value.map((i) => (i === issue ? {...i, closes: !i.closes} : i)));
}

// the picker searches as the task page's card does
const picking = shallowRef(false);
const query = shallowRef('');
const results = shallowRef<ComposerIssue[]>([]);
const searching = shallowRef(false);
const active = shallowRef(-1);
const input = useTemplateRef<HTMLInputElement>('input');
let timer = 0;
let searches = 0;

async function search() {
  const n = ++searches;
  searching.value = true;
  let found: ComposerIssue[] = [];
  try {
    const resp = await GET(issueSearchUrl(window.config.appSubUrl, props.repoId, query.value.trim()));
    if (resp.ok) found = foundComposerIssues(await resp.json(), picked.value);
  } catch {}
  if (n !== searches) return; // a newer search answers
  results.value = found;
  searching.value = false;
  active.value = found.length ? 0 : -1;
}
function onInput() {
  clearTimeout(timer);
  searches++; // an answer for the previous text can't be picked
  results.value = [];
  active.value = -1;
  searching.value = true;
  timer = window.setTimeout(search, 300);
}
async function openPicker() {
  if (props.busy || full.value) return;
  picking.value = true;
  query.value = '';
  results.value = [];
  await nextTick();
  input.value!.focus();
  search();
}
function closePicker() {
  clearTimeout(timer);
  searches++;
  picking.value = false;
  searching.value = false;
}
function pick(issue: ComposerIssue) {
  add(issue);
  closePicker();
  props.surface.focus();
}
function onKey(e: KeyboardEvent) {
  const n = results.value.length;
  if (e.key === 'Escape') {
    closePicker();
    props.surface.focus();
  } else if (e.key === 'ArrowDown' && n) active.value = (active.value + 1) % n;
  else if (e.key === 'ArrowUp' && n) active.value = (active.value + n - 1) % n;
  else if (e.key === 'Enter') { // never the form's submit
    if (active.value >= 0) pick(results.value[active.value]);
  } else return;
  e.preventDefault();
}
watch(() => props.busy, (busy) => busy && closePicker());
watch(() => props.repoId, () => picking.value && onInput()); // Home's repo picked: its issues first, and no answer for the last one

// "Link #N?" for the first issues the instruction names that the doer reads and hasn't picked or dismissed; each ref's
// answer is kept by repo and number, so one coming late or for an earlier text names only that issue
const named = shallowRef<Array<{key: string, repo: string, number: number}>>([]);
const resolved = shallowRef(new Map<string, ComposerIssue | null>());
const asked = new Set<string>();
const dismissed = shallowRef(new Set<string>());
let reading = 0;

const suggestions = computed(() => named.value
  .filter((r) => !pickedKeys.value.has(r.key) && !dismissed.value.has(r.key))
  .map((r) => resolved.value.get(r.key))
  .filter((i): i is ComposerIssue => Boolean(i) && !picked.value.some((p) => p.id === i!.id))
  .slice(0, 3));

async function resolve(ref: {key: string, repo: string, number: number}) {
  asked.add(ref.key);
  let issue: ComposerIssue | null = null;
  try {
    const resp = await GET(issueInfoUrl(window.config.appSubUrl, ref.repo, ref.number));
    if (resp.ok) {
      issue = fromApiIssue((await resp.json()).convertedIssue);
    } else if (resp.status !== 404) {
      asked.delete(ref.key); // a failure, not an answer: asked again with the next edit
      return;
    }
  } catch {
    asked.delete(ref.key);
    return;
  }
  resolved.value.set(ref.key, issue);
  triggerRef(resolved);
}
function readRefs() {
  clearTimeout(reading);
  named.value = issueRefs(props.surface.value(), props.repoName).slice(0, maxIssueLinks);
  for (const ref of named.value) {
    if (!asked.has(ref.key) && !pickedKeys.value.has(ref.key) && !dismissed.value.has(ref.key)) resolve(ref);
  }
}
const onTyped = () => {
  clearTimeout(reading);
  reading = window.setTimeout(readRefs, 500);
};
function dismiss(issue: ComposerIssue) {
  dismissed.value = new Set([...dismissed.value, refKey(issue.repo, issue.number)]);
}
watch(() => props.repoName, readRefs);

onMounted(() => {
  props.surface.field.addEventListener('input', onTyped);
  if (props.surface.value()) readRefs();
});
onBeforeUnmount(() => {
  props.surface.field.removeEventListener('input', onTyped);
  clearTimeout(timer);
  clearTimeout(reading);
});
</script>

<template>
  <div v-if="picked.length || suggestions.length" class="agent-composer-issues-chips">
    <span v-for="issue in picked" :key="issue.id" class="agent-issue-chip" :title="`${composerRef(issue, repoName)} ${issue.title}`">
      <SvgIcon :name="issueIcon(issue.state).icon" :class="issueIcon(issue.state).color" :size="14"/>
      <span class="agent-issue-chip-ref">{{ composerRef(issue, repoName) }}</span>
      <span class="gt-ellipsis">{{ issue.title }}</span>
      <button
        type="button" class="agent-issue-chip-closes" :class="{on: issue.closes}" :disabled="busy" :aria-pressed="issue.closes"
        :aria-label="texts.issues_closes" :data-tooltip-content="texts.issues_closes" @click="toggleCloses(issue)"
      >
        {{ issue.closes ? texts.issues_chip_closes : texts.issues_chip_refs }}
      </button>
      <button
        type="button" class="agent-upload-remove" :disabled="busy" :aria-label="format(texts.issues_remove, composerRef(issue, repoName))"
        @click="remove(issue)"
      >
        <SvgIcon name="octicon-x" :size="12"/>
      </button>
    </span>
    <span v-for="issue in suggestions" :key="`s${issue.id}`" class="agent-issue-chip agent-issue-suggest">
      <button type="button" class="agent-issue-suggest-link" :disabled="busy || full" @click="add(issue)">
        <SvgIcon name="octicon-link" :size="12"/> {{ format(texts.issues_suggest, composerRef(issue, repoName)) }}
      </button>
      <button type="button" class="agent-upload-remove" :aria-label="format(texts.issues_dismiss, composerRef(issue, repoName))" @click="dismiss(issue)">
        <SvgIcon name="octicon-x" :size="12"/>
      </button>
    </span>
  </div>
  <Teleport :to="buttonSlot">
    <span class="agent-issue-pick">
      <button
        type="button" class="agent-composer-icon" :disabled="busy || full" :aria-label="texts.issues_link"
        :data-tooltip-content="full ? format(texts.issues_full, maxIssueLinks) : texts.issues_link" @click="openPicker"
      >
        <SvgIcon name="octicon-issue-opened" :size="16"/>
      </button>
      <div v-if="picking" class="agent-issue-picker">
        <input
          ref="input" v-model="query" type="search" class="agent-issue-picker-search" role="combobox" autocomplete="off"
          aria-autocomplete="list" aria-controls="agent-issue-picker-results" :aria-expanded="results.length > 0"
          :aria-activedescendant="active >= 0 ? `agent-issue-picker-result-${results[active].id}` : undefined"
          :placeholder="texts.issues_search" :aria-label="texts.issues_search" @input="onInput" @keydown="onKey" @blur="closePicker"
        >
        <ul id="agent-issue-picker-results" class="agent-issue-picker-results" role="listbox" :aria-label="texts.issues_search" :aria-busy="searching">
          <li
            v-for="(issue, i) in results" :id="`agent-issue-picker-result-${issue.id}`" :key="issue.id" role="option" :aria-selected="i === active"
            :class="{active: i === active}" @mousedown.prevent="pick(issue)" @mousemove="active = i"
          >
            <SvgIcon :name="issueIcon(issue.state).icon" :class="issueIcon(issue.state).color" :size="14"/>
            <span class="gt-ellipsis"><span class="agent-issue-chip-ref">{{ composerRef(issue, repoName) }}</span> {{ issue.title }}</span>
          </li>
        </ul>
        <div v-if="!searching && !results.length" class="agent-issue-picker-empty">{{ texts.issues_no_results }}</div>
      </div>
    </span>
  </Teleport>
</template>
