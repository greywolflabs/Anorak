<script lang="ts" setup>
import {computed, onBeforeUnmount, shallowRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentTaskFileActs from './AgentTaskFileActs.vue';
import {copyToClipboardWithFeedback} from '../modules/clipboard.ts';
import {localUserSettings} from '../modules/user-settings.ts';
import {formatBytes} from '../utils.ts';
import {ChangedReader, FileReader, diffIgnoreSpace, fileEdit, marksLines, statusIcon, type ChangedLines, type TaskFile} from '../features/agents/task-files.ts';
import type {DiffFile} from '../features/agents/task-git.ts';

// A file of the Files tab opened next to the chat, read-only.
const props = defineProps<{
  sha: string, path: string, mark: DiffFile | null, codeUrl: string, taskUrl: string, texts: Record<string, string>,
  back: boolean, phone: boolean, ask: boolean, editUrl?: string, working: boolean,
}>();
const emit = defineEmits<{'back': [], 'folder': [path: string], 'stale': [], 'missing': [], 'ask': [], 'show-change': []}>();

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));

const wrapSetting = shallowRef(localUserSettings.getBoolean('agents-file-wrap'));
watch(wrapSetting, (v) => localUserSettings.setBoolean('agents-file-wrap', v));
const wrap = computed(() => props.phone || wrapSetting.value); // a phone always wraps

const file = shallowRef<TaskFile | null>(null); // the shown answer: kept while the next commit's is read
const state = shallowRef<'loading' | 'shown' | 'gone' | 'failed'>('loading');
const refreshFailed = shallowRef(false); // the shown lines are an older commit's: the newer read failed
const reader = new FileReader(props.taskUrl);
async function read() {
  const {sha, path} = props;
  if (file.value?.path !== path) {
    file.value = null;
    state.value = 'loading';
  }
  const answer = await reader.read(sha, path);
  if (!answer) return;
  refreshFailed.value = false;
  if ('file' in answer) {
    file.value = answer.file;
    state.value = 'shown';
  } else if (answer.refused === 'stale') {
    emit('stale'); // the git answer that follows names the commit to read again at
  } else if (answer.refused === 'not_found') {
    if (!file.value) emit('missing');
    file.value = null;
    state.value = 'gone';
  } else if (!file.value) {
    state.value = 'failed';
  } else {
    refreshFailed.value = true;
  }
}
watch(() => [props.sha, props.path], read, {immediate: true});

// green bars beside the lines the task added, only once known for
// the shown lines: a line without one is never a changed line not marked yet
const changed = shallowRef<ChangedLines | null>(null);
const changedFailed = shallowRef(false);
const changedReader = new ChangedReader(props.taskUrl);
async function readChanged() {
  changed.value = null;
  changedFailed.value = false;
  const {sha, path, mark} = props;
  if (!marksLines(mark)) {
    changedReader.drop();
    return;
  }
  const answer = await changedReader.read(sha, path, diffIgnoreSpace.value); // as Changes counts them
  if (answer === 'failed') changedFailed.value = true;
  else if (answer === 'stale') emit('stale'); // the git answer that follows names the commit to read again at
  else if (answer) changed.value = answer;
}
watch(() => [props.sha, props.path, props.mark, diffIgnoreSpace.value], readChanged, {immediate: true}); // a new mark: Changes read again
const marked = computed(() => {
  const c = changed.value, f = file.value;
  return c && f && c.sha === f.sha && c.path === f.path && c.ignoreSpace === diffIgnoreSpace.value ? c.lines : null;
});
onBeforeUnmount(() => {
  reader.drop();
  changedReader.drop();
});

const folders = computed(() => {
  const parts = props.path.split('/');
  return parts.slice(0, -1).map((name, i) => ({name, path: parts.slice(0, i + 1).join('/')}));
});
const name = computed(() => props.path.slice(props.path.lastIndexOf('/') + 1));
const sizeLine = computed(() => {
  const f = file.value;
  if (!f) return '';
  if (f.kind !== 'text') return formatBytes(f.size);
  return `${f.lines === 1 ? props.texts.git_file_line_one : format(props.texts.git_file_lines, f.lines ?? 0)} · ${formatBytes(f.size)}`;
});
const counts = (f: DiffFile) => !f.binary && Boolean(f.additions || f.deletions);
const statusText = (f: DiffFile) => (f.old_path ? format(props.texts.git_status_renamed, f.old_path) : props.texts[`git_status_${f.status}`] ?? props.texts.git_status_modified);
const numWidth = computed(() => `${Math.max(3, String(file.value?.rows?.length ?? 0).length)}ch`);
const kindText = computed(() => {
  const f = file.value;
  if (!f || f.kind === 'text' || f.kind === 'image') return '';
  return f.kind === 'link' ? props.texts.git_file_link : props.texts[`git_file_${f.kind}`];
});

const edit = computed(() => fileEdit(props.editUrl, props.path, props.working, file.value?.kind === 'text' && state.value === 'shown'));

function copyPath(e: MouseEvent) {
  copyToClipboardWithFeedback(e.currentTarget as HTMLElement, props.path);
}
</script>

<template>
  <div class="agent-file" :class="{phone}" role="region" :aria-label="path">
    <div v-if="phone" class="agent-file-acts">
      <AgentTaskFileActs look="phone" :path="path" :texts="texts" :ask="ask" :edit="edit" @ask="emit('ask')"/>
      <button type="button" class="agent-file-tb sq" :aria-label="texts.git_copy_path" :title="texts.git_copy_path" @click="copyPath">
        <SvgIcon name="octicon-copy" :size="14"/>
      </button>
      <a class="agent-file-tb sq agent-file-ext" :href="codeUrl" :aria-label="texts.git_files_code_view" :title="texts.git_files_code_view">
        <SvgIcon name="octicon-link-external" :size="14"/>
      </a>
    </div>
    <div class="agent-file-crumbs">
      <button v-if="back && !phone" type="button" class="agent-file-back" :aria-label="texts.git_file_back_label" @click="emit('back')">
        <SvgIcon name="octicon-chevron-left" :size="14"/>{{ texts.git_file_back }}
      </button>
      <template v-for="(d, i) in folders" :key="d.path">
        <span v-if="i" aria-hidden="true">/</span>
        <button type="button" class="agent-file-dir" :title="format(texts.git_file_folder, d.path)" @click="emit('folder', d.path)">{{ d.name }}</button>
      </template>
      <template v-if="!phone">
        <span v-if="folders.length" aria-hidden="true">/</span>
        <b class="agent-file-name">{{ name }}</b>
        <button type="button" class="agent-file-copy" :aria-label="texts.git_copy_path" :title="texts.git_copy_path" @click="copyPath">
          <SvgIcon name="octicon-copy" :size="13"/>
        </button>
      </template>
      <span class="tw-flex-1"/>
      <span class="agent-file-size">{{ sizeLine }}</span>
    </div>
    <div class="agent-file-bar">
      <span class="agent-file-state">
        <template v-if="mark">
          <SvgIcon :name="statusIcon(mark).icon" :class="statusIcon(mark).color" :size="14"/>
          <span class="agent-file-what">
            <span class="agent-file-status">{{ statusText(mark) }}<template v-if="counts(mark)"> ·</template></span>
            <template v-if="counts(mark)"><span class="tw-text-green">+{{ mark.additions }}</span> <span class="tw-text-red">−{{ mark.deletions }}</span></template><template v-if="!phone"> ·</template>
          </span>
          <button type="button" class="agent-file-link agent-file-see" @click="emit('show-change')">
            {{ texts.git_file_see_changes }}<SvgIcon v-if="phone" name="octicon-chevron-right" :size="14"/>
          </button>
        </template>
        <template v-else>{{ texts.git_file_unchanged }}</template>
      </span>
      <template v-if="!phone">
        <span class="tw-flex-1"/>
        <AgentTaskFileActs look="bar" :path="path" :texts="texts" :ask="ask" :edit="edit" @ask="emit('ask')"/>
        <button
          v-if="file?.kind === 'text'" type="button" class="agent-file-tb sq" :aria-pressed="wrapSetting" :aria-label="texts.git_file_wrap" :title="texts.git_file_wrap"
          @click="wrapSetting = !wrapSetting"
        >
          <SvgIcon name="octicon-wrap" :size="13"/>
        </button>
        <a class="agent-file-tb sq agent-file-ext" :href="codeUrl" :aria-label="texts.git_files_code_view" :title="texts.git_files_code_view">
          <SvgIcon name="octicon-link-external" :size="13"/>
        </a>
      </template>
    </div>
    <div v-if="changedFailed && state === 'shown' && file?.kind === 'text'" class="agent-file-note" role="status">
      {{ texts.git_file_marks_failed }} <button type="button" class="agent-file-link" @click="readChanged">{{ texts.git_file_retry }}</button>
    </div>
    <div v-if="refreshFailed" class="agent-file-note" role="status">
      {{ texts.git_file_refresh_failed }} <button type="button" class="agent-file-link" @click="read">{{ texts.git_file_retry }}</button>
    </div>
    <div class="agent-file-code" :class="{wrap}" tabindex="0" role="region" :aria-label="format(texts.git_file_code, path)">
      <div v-if="state === 'loading'" class="agent-file-note">{{ texts.git_loading }}</div>
      <div v-else-if="state === 'failed'" class="agent-file-note">
        {{ texts.git_file_failed }} <button type="button" class="agent-file-link" @click="read">{{ texts.git_file_retry }}</button>
      </div>
      <div v-else-if="state === 'gone'" class="agent-file-note">
        {{ texts.git_file_gone }} <button type="button" class="agent-file-link" @click="emit('back')">{{ texts.git_file_back_label }}</button>
      </div>
      <template v-else-if="file?.kind === 'text'">
        <div class="chroma" :style="{'--agent-file-num': numWidth}">
          <div v-for="(row, i) in file.rows" :key="i" class="agent-file-line" :class="{chg: marked?.has(i + 1)}">
            <span class="agent-file-num">{{ i + 1 }}</span><span class="agent-file-mark"/>
            <!-- eslint-disable-next-line vue/no-v-html -- escaped and coloured by the server, as the code view's file page -->
            <span class="agent-file-text" v-html="row"/>
          </div>
        </div>
        <div v-if="file.truncated" class="agent-file-note agent-file-cut">
          {{ file.rows!.length < file.lines! ? format(texts.git_file_truncated, file.rows!.length, file.lines!) : texts.git_file_truncated_part }}
          <a :href="codeUrl">{{ texts.git_files_code_view }}</a>
        </div>
      </template>
      <div v-else-if="file?.kind === 'image'" class="agent-file-image"><img :src="file.raw_url" :alt="path"></div>
      <div v-else-if="file" class="agent-file-note">
        <template v-if="file.kind === 'link'">{{ kindText }} <span class="tw-font-mono tw-break-anywhere">{{ file.target }}</span></template>
        <template v-else>{{ kindText }} · {{ formatBytes(file.size) }}</template>
        <div class="tw-mt-2"><a class="agent-file-tb" :href="codeUrl"><SvgIcon name="octicon-link-external" :size="13"/>{{ texts.git_files_code_view }}</a></div>
      </div>
    </div>
  </div>
</template>

<style scoped>
/* the mockup's open file (docs/anorak/design/agents/task-files.html: .crumbs, .vbar, .tb, .code, .cl) */
.agent-file {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
}

.agent-file-crumbs {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-bottom: 7px;
  overflow: hidden;
  color: var(--color-text-light-3);
  font: 12px var(--fonts-monospace);
  white-space: nowrap;
}

.agent-file-back {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  flex: none;
  margin-inline-end: 2px;
  padding: 0 8px 0 0;
  border: 0;
  border-right: 1px solid var(--color-secondary);
  background: none;
  color: var(--color-primary);
  font: 12px var(--fonts-regular);
  cursor: pointer;
}

.agent-file-dir {
  padding: 0;
  border: 0;
  background: none;
  color: inherit;
  font: inherit;
  cursor: pointer;
}

.agent-file-dir:hover {
  color: var(--color-primary);
  text-decoration: underline;
}

.agent-file-name {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  color: var(--color-text);
  font-weight: var(--font-weight-semibold);
}

.agent-file-copy {
  display: inline-grid;
  place-items: center;
  flex: none;
  width: 20px;
  height: 20px;
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-light-2);
  cursor: pointer;
}

.agent-file-size {
  flex: none;
  font: 11.5px var(--fonts-regular);
}

.agent-file-bar {
  display: flex;
  align-items: center;
  gap: 5px;
  padding: 5px 6px 5px 8px;
  border: 1px solid var(--color-secondary);
  border-radius: 6px 6px 0 0;
  background: var(--color-box-header);
  font-size: 12px;
  white-space: nowrap;
}

.agent-file-state {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  color: var(--color-text-light-2);
}

.agent-file-what {
  display: inline-flex;
  align-items: center;
  gap: inherit;
  min-width: 0;
}

.agent-file-status { /* a long rename shortens, its counts and See changes stay */
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
}

.agent-file-see {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  flex: none;
}

.agent-file-tb {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  flex: none;
  height: 24px;
  padding: 0 8px;
  border: 1px solid var(--color-input-border);
  border-radius: 6px;
  background: var(--color-box-body);
  color: var(--color-text);
  font-size: 12px;
  cursor: pointer;
}

.agent-file-tb.sq {
  justify-content: center;
  width: 24px;
  padding: 0;
  color: var(--color-text-light-2);
}

.agent-file-tb[aria-pressed="true"] {
  background: var(--color-active);
  color: var(--color-text);
}

.agent-file-tb.agent-file-ext {
  color: var(--color-primary);
}

.agent-file-code {
  flex: 1;
  min-height: 0;
  max-height: max(240px, calc(100dvh - 280px)); /* scrolls inside the card, as the tree does */
  overflow: auto;
  padding: 4px 0;
  border: 1px solid var(--color-secondary);
  border-top: 0;
  border-radius: 0 0 6px 6px;
  font: 11.5px/1.6 var(--fonts-monospace);
}

.agent-files.full .agent-file,
.agent-files.full .agent-file-code { /* full screen: the file takes the dialog's height */
  flex: 1;
  max-height: none;
}

.agent-file-code:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: -2px;
}

.agent-file.phone .agent-file-code {
  border: 0;
  border-radius: 0;
}

.agent-file-line { /* its columns in agents.css, beside the number column's width */
  display: grid;
  column-gap: 0.9ch;
  padding: 0 8px 0 6px;
  white-space: pre;
}

.agent-file-code:not(.wrap) .chroma {
  width: max-content;
  min-width: 100%;
}

.agent-file-code.wrap .agent-file-line {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.agent-file-num {
  color: var(--color-text-light-3);
  text-align: right;
  user-select: none;
}

.agent-file-note {
  padding: 8px 10px;
  color: var(--color-text-light-2);
  font: 12px/1.45 var(--fonts-regular);
  white-space: normal;
}

.agent-file-cut {
  border-top: 1px solid var(--color-secondary);
}

.agent-file-link {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-primary);
  cursor: pointer;
}

.agent-file-image {
  padding: 8px;
}

.agent-file-image img {
  display: block;
  max-width: 100%;
  height: auto;
}

/* a phone: the mockup's .pacts row, buttons big enough to tap, the path's folders and size under it */
.agent-file-acts {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin: 0 -12px 7px;
  padding: 0 12px 8px;
  border-bottom: 1px solid var(--color-secondary);
}

.agent-file-acts .agent-file-tb {
  height: 32px;
  padding: 0 10px;
}

.agent-file-acts .agent-file-tb.sq {
  width: 32px;
  padding: 0;
}

.agent-file.phone .agent-file-crumbs {
  margin-bottom: 4px;
  font-size: 11.5px;
}

/* a phone: the mockup's .pstate line under the path, See changes at its right end, the line's full height to tap */
.agent-file.phone .agent-file-bar {
  gap: 6px;
  min-height: 36px;
  margin: 0 -12px;
  padding: 0 12px;
  border: 0;
  border-bottom: 1px solid var(--color-secondary);
  border-radius: 0;
  background: none;
  font-size: 12.5px;
}

.agent-file.phone .agent-file-state {
  flex: 1;
  gap: 6px;
}

.agent-file.phone .agent-file-see {
  min-height: 36px;
  margin-inline-start: auto;
  padding: 0 2px;
}
</style>
