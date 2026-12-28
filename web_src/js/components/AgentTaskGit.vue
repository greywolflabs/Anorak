<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, shallowRef, useTemplateRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentTaskChanges from './AgentTaskChanges.vue';
import AgentTaskFiles from './AgentTaskFiles.vue';
import AgentTaskRepos from './AgentTaskRepos.vue';
import AgentRepoAddMenu from './AgentRepoAddMenu.vue';
import AgentTaskSide from './AgentTaskSide.vue';
import {cardTitles, foldLine, gitCards, type SideCard, type TaskLayout} from '../features/agents/side-layout.ts';
import {localUserSettings} from '../modules/user-settings.ts';
import type {LineNotes} from '../features/agents/line-notes.ts';
import {unsavedDo, unsavedText} from '../features/agents/project-saves.ts';
import {
  changesHead, checkSeconds, checkStateIcon as stateIcon, formatSeconds, maxClashPaths, offersAdd, offersPull,
  type AddFailure, type ClashSide, type GitCommit, type StateIcon, type TaskDiff, type TaskGit, type UpstreamPreview,
} from '../features/agents/task-git.ts';

// The task page's side column: where the agent's work stands in git, as the task's git route answers it, and sending it
// upstream for a repo imported from GitHub. Its cards are units of the column's order beside the page's other cards,
// which come in as slots named by their ids.
const {appSubUrl} = window.config;
const props = defineProps<{
  layout: TaskLayout | null, layoutUrl: string, has: Partial<Record<SideCard, boolean>>, active: boolean,
  git: TaskGit | null, failed: boolean, texts: Record<string, string>, taskUrl: string,
  upstream?: UpstreamPreview | null, sending?: boolean, fetching?: boolean, opening?: boolean, expanded?: boolean, fileRoom?: boolean,
  homeId: number, homeName: string, taskIndex: number, drives: boolean, busy: string, working: boolean, notes: LineNotes | null, driver: string, addFailure: AddFailure | null,
}>();
const emit = defineEmits<{
  'send': [], 'fetch-upstream': [], 'open-pull': [], 'add': [keep?: ClashSide], 'merge-clash': [], 'leave-clash': [], 'expand': [], 'order': [ids: number[]], 'merge-all': [],
  'add-repo': [body: {repo: string, name?: string, expect?: string}], 'remove-repo': [repo: string], 'restore-repo': [repo: string], 'ask-fix': [text: string], 'send-notes': [paths: string[]],
  'stale': [], 'file-open': [], 'file-close': [],
}>();

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const shortSha = (sha: string) => sha.slice(0, 10);
const shownCommits = 5;

// below 1024 px the column sits above the chat as one line, which unfolds, and its changes open full screen
const changesDialog = useTemplateRef<HTMLDialogElement>('changesDialog');
const full = shallowRef(false);
const wideQuery = window.matchMedia('(min-width: 1024px)');
const wide = shallowRef(wideQuery.matches);
let fullFromStack = false; // opened from the stacked column, it closes once the page is wide enough for the side panel
const onWide = (e: MediaQueryListEvent) => {
  wide.value = e.matches;
  if (e.matches && full.value && fullFromStack) changesDialog.value!.close();
};
onMounted(() => wideQuery.addEventListener('change', onWide));
onBeforeUnmount(() => wideQuery.removeEventListener('change', onWide));

const allCommits = shallowRef(false);
const commits = computed(() => (allCommits.value ? props.git!.commits : props.git!.commits.slice(0, shownCommits)));

const stateText = (state: string) => props.texts[`git_state_${state}`] ?? state;

// beside the chat, Expand widens the side panel and full screen moves the same markup into the dialog, as stacked
// its one button does, since a laptop's widest side panel is too narrow for side by side
// the Changes card's two tabs: Changes, and Files, the tree of
// the commit /git names, which before the task has a branch is the one it opens on
type Tab = 'changes' | 'files';
const storedTab = localUserSettings.getString('agents-git-tab', 'changes') === 'files' ? 'files' : 'changes';
const picked = shallowRef<Tab | null>(null);
const hasHead = computed(() => Boolean(changesHead(props.git)));
const linkedFile = new URLSearchParams(window.location.search).has('file'); // a link to a file opens Files
const tab = computed((): Tab => picked.value ?? (hasHead.value && !linkedFile ? storedTab : 'files'));
function selectTab(t: Tab) {
  picked.value = t;
  localUserSettings.setString('agents-git-tab', t);
}
const tabs = computed((): Tab[] => ['changes', 'files']);
function onTabKey(e: KeyboardEvent) {
  const at = tabs.value.indexOf(tab.value);
  const to = {ArrowLeft: at - 1, ArrowRight: at + 1, Home: 0, End: tabs.value.length - 1}[e.key];
  if (to === undefined) return;
  const next = tabs.value[(to + tabs.value.length) % tabs.value.length];
  selectTab(next);
  e.preventDefault();
  nextTick(() => document.querySelector<HTMLElement>(`#agent-git-tab-${next}`)?.focus());
}
const diff = shallowRef<TaskDiff | null>(null); // the list Changes loaded, which Files marks its tree with
const changedCount = computed(() => (diff.value && diff.value.head_sha === changesHead(props.git) ? diff.value.files.length + diff.value.more : null));
const changesPanel = useTemplateRef<InstanceType<typeof AgentTaskChanges>>('changesPanel');
async function showChange(path: string) { // a deleted file of Files: its old lines, in Changes
  selectTab('changes');
  await nextTick();
  changesPanel.value?.revealChange(path);
}

const dialogTabs = useTemplateRef<HTMLElement>('dialogTabs');
const expandButton = useTemplateRef<HTMLButtonElement>('expandButton');
const fullButton = useTemplateRef<HTMLButtonElement>('fullButton');
const closeButton = useTemplateRef<HTMLButtonElement>('closeButton');
const expandLabel = computed(() => props.texts[wide.value ? (props.expanded ? 'git_restore' : 'git_expand') : 'git_full_screen']);
const expandIcon = computed(() => (!wide.value ? 'octicon-screen-full' : props.expanded ? 'octicon-sidebar-collapse' : 'octicon-sidebar-expand'));
async function openFull() {
  fullFromStack = !wide.value;
  full.value = true;
  await nextTick();
  changesDialog.value!.showModal();
  closeButton.value!.focus();
}
function expand() {
  if (wide.value) emit('expand');
  else openFull();
}
async function onDialogClose() {
  full.value = false;
  const asked = pendingReply; // closed to reach the reply box: the focus goes there, not back here
  pendingReply = null;
  const forFile = fullForFile && openFile.value && tab.value === 'files'; // after See changes: on Changes, not back to the row
  const noRoom = openFile.value && !(wide.value && props.fileRoom); // no room for it beside the chat
  fullForFile = false;
  await nextTick();
  if (forFile) { // opened for the file: back to its row
    await filesPanel.value?.closeFile(!asked);
  } else {
    if (noRoom) await filesPanel.value?.closeFile(false);
    if (!asked) (wide.value && !fullFromStack ? fullButton : expandButton).value?.focus(); // also after the page widened, when the browser's own return may land elsewhere
  }
  asked?.();
}

// what writes in the reply box, which full screen covers, so it closes first
let pendingReply: (() => void) | null = null;
function toReply(write: () => void) {
  if (!full.value) {
    write();
    return;
  }
  pendingReply = write;
  changesDialog.value!.close();
}
// Ask about this file: its path in the reply box
const askAbout = (path: string) => toReply(() => emit('ask-fix', props.texts.about_path.replace('%s', path)));
async function openInFiles(path: string) { // Open file on a row of Changes
  selectTab('files');
  await nextTick();
  filesPanel.value?.openFile(path);
}

// an open file of Files widens the side panel; without the room beside the chat it opens full screen, and closing it
// there closes full screen too, back where it was clicked
const filesPanel = useTemplateRef<InstanceType<typeof AgentTaskFiles>>('filesPanel');
const openFile = shallowRef<string | null>(null);
const linkPending = shallowRef(Boolean(new URLSearchParams(window.location.search).get('file'))); // the link's file opens once Files is there, also when the card is hidden
let fullForFile = false;
const phoneQuery = window.matchMedia('(max-width: 767.98px)');
const phone = shallowRef(phoneQuery.matches);
const onPhone = (e: MediaQueryListEvent) => { phone.value = e.matches };
onMounted(() => phoneQuery.addEventListener('change', onPhone));
onBeforeUnmount(() => phoneQuery.removeEventListener('change', onPhone));
function onDialogCancel(e: Event) { // Esc closes an open file before the full screen the person opened
  if (!openFile.value || fullForFile || tab.value !== 'files') return;
  e.preventDefault();
  filesPanel.value?.closeFile();
}
const openFileName = computed(() => openFile.value?.slice(openFile.value.lastIndexOf('/') + 1) ?? '');
const fileHead = computed(() => phone.value && openFile.value && tab.value === 'files'); // See changes shows the tabs again
async function onFile(path: string | null) {
  const was = openFile.value;
  openFile.value = path;
  linkPending.value = false;
  if (path && !was) {
    if (wide.value && props.fileRoom && !full.value) emit('file-open');
    else if (!full.value) {
      await openFull();
      fullForFile = true;
    }
  } else if (!path && was) {
    if (!fullForFile) emit('file-close'); // the panel's width back, also when it closed in full screen
    else if (full.value) changesDialog.value!.close();
  }
}

function commitBy(c: GitCommit): string {
  return c.build ? format(props.texts.git_build, c.build) : props.texts[`git_note_${c.note}`] ?? '';
}

const mergeIcon = computed((): StateIcon => {
  switch (props.git?.merge?.state) {
    case 'clean': return {icon: 'octicon-check', color: 'tw-text-green'};
    case 'conflict': return {icon: 'octicon-x', color: 'tw-text-red'};
    default: return {icon: 'octicon-dot-fill', color: 'tw-text-text-light'};
  }
});

function pullStateIcon(state?: string): StateIcon {
  switch (state) {
    case 'merged': return {icon: 'octicon-git-merge', color: 'tw-text-purple'};
    case 'closed': return {icon: 'octicon-git-pull-request-closed', color: 'tw-text-red'};
    default: return {icon: 'octicon-git-pull-request', color: 'tw-text-green'};
  }
}
const pullIcon = computed(() => pullStateIcon(props.git?.pull?.state));

const upstreamIcon = computed((): StateIcon => {
  switch (props.upstream?.pr_state) {
    case 'merged': return {icon: 'octicon-git-merge', color: 'tw-text-purple'};
    case 'closed': return {icon: 'octicon-git-pull-request-closed', color: 'tw-text-red'};
    default: return {icon: 'octicon-git-pull-request', color: 'tw-text-green'};
  }
});

// the Own branch card of a chat in a project: whether its work is in the project, and what brings it in
const project = computed(() => props.git?.project);
const unsaved = computed(() => props.git?.same_files?.unsaved);
const lastSave = computed(() => props.git?.same_files?.saves[0]);
const maxSavedPaths = 5;
const filesText = (n: number) => (n === 1 ? props.texts.project_files_one : format(props.texts.project_files_many, n));
const added = computed(() => (project.value?.state === 'added' ? project.value.added : undefined));
// the chat and the project changed the same lines: which to keep, asked while the work could be added and neither moved on
const clash = computed(() => {
  const c = props.addFailure?.clash;
  return c && props.busy !== 'add' && offersAdd(props.git) && c.head === project.value!.head && c.base === project.value!.base ? c : null;
});
const allClashes = shallowRef(false);
const clashPaths = computed(() => (clash.value?.paths ?? []).slice(0, allClashes.value ? undefined : 5));
const clashLeft = computed(() => (clash.value?.paths ?? []).length - clashPaths.value.length);
const projectStatus = useTemplateRef<HTMLElement>('projectStatus');
watch(clash, async (now, before) => {
  if (now) allClashes.value = false;
  const at = document.activeElement;
  if (Boolean(now) === Boolean(before) || (at !== document.body && !projectStatus.value?.parentElement!.contains(at))) return;
  await nextTick();
  projectStatus.value?.focus(); // the button pressed goes with the question's coming or going, and focus with it
});
const addReason = computed(() => (project.value?.blocker ? format(props.texts[`project_blocker_${project.value.blocker}`] ?? project.value.blocker, props.driver) : ''));

const showsUpstream = computed(() => Boolean(props.git && props.upstream && (props.upstream.may_send || props.upstream.blocker || props.upstream.pr_url)));
const hasCards = computed((): Partial<Record<SideCard, boolean>> => {
  const git = props.git;
  return {
    ...props.has,
    repos: Boolean(git?.repos?.length), project: Boolean(git?.project), branch: Boolean(git && !git.project && !git.repos?.length), commits: Boolean(git?.branch && !git.project), changes: Boolean(git && (git.files || git.branch)),
    pull: Boolean(git?.branch && !git.project), ci: Boolean(git?.ci_branches?.length), upstream: showsUpstream.value,
  };
});
const outerCards = computed(() => Object.keys(props.has).filter((id) => !gitCards.includes(id as SideCard)) as SideCard[]);

// stacked with the chat, a run of Git cards folds under one line made of its cards' short parts
const shortParts = computed((): Partial<Record<SideCard, string>> => {
  const git = props.git;
  if (!git) return {};
  const branch = git.branch ? git.branch.name : git.same_files ? props.texts.project_same_files_title : props.texts.git_no_branch;
  const count = git.commits.length + git.more;
  let pull: string | undefined;
  if (git.pull) pull = `#${git.pull.index} ${props.texts[`git_pull_${git.pull.state}`] ?? git.pull.state}`;
  else if (git.checks && git.checks.state !== 'none') pull = stateText(git.checks.state);
  return {repos: branch, project: git.project && props.texts[`project_state_${git.project.state}`], branch, commits: count === 1 ? props.texts.git_commit_count_one : format(props.texts.git_commit_count, count), pull};
});
const foldText = (ids: SideCard[], only: boolean) => foldLine(ids, only, shortParts.value, (id) => props.texts[cardTitles[id]]);

const side = useTemplateRef<InstanceType<typeof AgentTaskSide>>('side');
watch(openFile, (path) => { if (path) side.value?.close() }); // a file opened in the widened panel
const viewIn = computed((): SideCard | null => (openFile.value || full.value || (linkPending.value && props.git?.files) ? 'changes' : null));
const onHide = (id: SideCard) => { if (id === 'changes') filesPanel.value?.closeFile(false) }; // as closing it does, the column's width included
// what else the page shows in the side panel's place, a sub-agent, closes an open file and full screen and keeps the focus
function leave() {
  if (full.value) pendingReply = () => {};
  filesPanel.value?.closeFile(false);
  if (full.value) changesDialog.value!.close();
}
function showFile(path: string | null) { // the page's address changed, as Back does
  if (path === openFile.value) return;
  if (path) openInFiles(path);
  else leave();
}
defineExpose({leave, showFile});
</script>

<template>
  <div class="agent-git">
    <AgentTaskSide
      ref="side" :layout="layout" :url="layoutUrl" :has="hasCards" :note="!git || failed" :wide="wide" :active="active" :view-in="viewIn"
      :fold-text="foldText" :texts="texts" @hide="onHide"
    >
      <template v-for="id in outerCards" #[id]><slot :name="id"/></template>
      <template #note>
        <div :class="git || wide ? 'agent-git-card tw-text-text-light' : 'agent-git-summary'">{{ git ? texts.git_stale : failed ? texts.git_failed : texts.git_loading }}</div>
      </template>
      <template #repos>
        <template v-if="git && hasCards.repos">
          <AgentTaskRepos
            :git="git" :home-id="homeId" :home-name="homeName" :task-index="taskIndex" :texts="texts" :drives="drives" :busy="busy"
            @order="emit('order', $event)" @merge-all="emit('merge-all')" @add="emit('add-repo', $event)" @remove="emit('remove-repo', $event)"
            @restore="emit('restore-repo', $event)" @ask-fix="emit('ask-fix', $event)"
          />
        </template>
      </template>
      <template #project>
        <section v-if="project" class="agent-git-card">
          <h3 class="agent-git-head agent-side-handle"><SvgIcon name="octicon-git-branch" :size="14"/> {{ texts.project_own_branch }}</h3>
          <div ref="projectStatus" role="status" tabindex="-1" :class="{'agent-git-clash-title': clash}" :aria-describedby="clash ? 'agent-git-clash-files agent-git-clash-ask' : undefined">
            {{ clash ? texts.project_clash_title : busy === 'add' ? texts.project_adding : texts[`project_state_${project.state}`] }}
          </div>
          <template v-if="clash">
            <div id="agent-git-clash-files">
              <div v-for="path in clashPaths" :key="path" class="agent-git-clash-file"><SvgIcon name="octicon-file" :size="14"/> {{ path }}</div>
              <div v-if="clash.paths.length >= maxClashPaths" class="agent-git-meta">{{ texts.project_clash_maybe_more }}</div>
            </div>
            <button v-if="clashLeft > 0" class="agent-git-link" type="button" @click="allClashes = true">{{ format(texts.project_clash_more, clashLeft) }}</button>
            <div id="agent-git-clash-ask" class="agent-git-meta tw-mt-1">{{ clash.kept ? texts.project_clash_folder : texts.project_clash_ask }}</div>
            <div class="agent-git-clash-answers">
              <button class="ui tiny compact primary button" type="button" :class="{loading: busy === 'merge_clash'}" :disabled="Boolean(busy)" @click="emit('merge-clash')">{{ texts.project_clash_merge }}</button>
              <button v-for="keep in (['chat', 'project'] as const)" :key="keep" class="ui tiny compact button" type="button" :disabled="Boolean(busy)" @click="emit('add', keep)">{{ texts[`project_clash_keep_${keep}`] }}</button>
            </div>
            <div class="agent-git-clash-rest">{{ texts.project_clash_rest }} · <button class="agent-git-link" type="button" @click="emit('leave-clash')">{{ texts.project_clash_not_now }}</button></div>
          </template>
          <div v-else-if="project.state === 'not_added'" class="agent-git-meta">
            {{ filesText(project.files) }}
            <template v-if="project.changed_at"> · {{ texts.project_last_change }} <relative-time :datetime="project.changed_at" prefix=""/></template>
            · <a :href="project.compare_url">{{ texts.git_compare }}</a>
          </div>
          <div v-else-if="added" class="agent-git-meta">
            <a :href="taskUrl.replace(/\/agents\/\d+$/, `/commit/${added.commit}`)">{{ filesText(added.files.added + added.files.changed + added.files.deleted) }}</a>
            · <relative-time :datetime="added.time" prefix=""/>
            <template v-if="added.on_clash"> · {{ texts[`project_kept_${added.on_clash}`] }}</template>
          </div>
          <div v-if="addFailure && addFailure.error !== 'clash' && busy !== 'add'" class="tw-mt-2" role="alert">
            {{ texts[`project_err_${addFailure.error}`] ?? texts.project_err_add_failed }}
            <div v-if="addFailure.error === 'protected' && addFailure.message" class="tw-text-text-light tw-break-anywhere">{{ addFailure.message }}</div>
          </div>
          <div v-if="project.state === 'not_added' && !clash" class="agent-git-add">
            <button
              class="ui tiny compact primary button" type="button" :class="{loading: busy === 'add'}" :disabled="Boolean(busy) || !offersAdd(git)" :aria-busy="busy === 'add'"
              aria-describedby="agent-git-add-note" @click="emit('add')"
            >
              {{ texts.project_add }}
            </button>
            <span id="agent-git-add-note" class="tw-text-text-light">{{ addReason || texts.project_keep_trying }}</span>
          </div>
        </section>
      </template>
      <template #branch>
        <template v-if="git?.same_files">
          <section class="agent-git-card agent-git-saved">
            <h3 class="agent-git-head agent-side-handle"><SvgIcon name="octicon-clock" :size="14"/> {{ texts.project_saved_title }}</h3>
            <template v-if="unsaved">
              <div class="agent-git-clash-title" role="status">{{ unsaved.reason === 'clash' ? texts.project_not_saved : unsavedText(unsaved, texts) }}</div>
              <div v-for="path in (unsaved.paths ?? []).slice(0, maxSavedPaths)" :key="path" class="agent-git-clash-file"><SvgIcon name="octicon-file" :size="14"/> {{ path }}</div>
              <div v-if="(unsaved.paths?.length ?? 0) > maxSavedPaths" class="agent-git-meta">{{ format(texts.project_saved_line_more, unsaved.paths!.length - maxSavedPaths) }}</div>
              <div v-if="unsaved.reason === 'protected' && unsaved.message" class="agent-git-meta tw-break-anywhere">{{ unsaved.message }}</div>
              <div class="agent-git-meta tw-mt-1">{{ unsavedDo(unsaved, texts) }}</div>
            </template>
            <div v-else-if="lastSave">{{ texts.project_saved_to_project }}</div>
            <div v-else class="tw-text-text-light">{{ texts.project_saved_none }}</div>
            <div v-if="lastSave" class="agent-git-meta" :class="{'tw-mt-1': unsaved}">
              <template v-if="unsaved">{{ texts.project_saved_last }} </template>
              <template v-else>{{ filesText(lastSave.files.added + lastSave.files.changed + lastSave.files.deleted) }} · </template>
              <relative-time :datetime="lastSave.time" prefix=""/>
              <template v-if="lastSave.build"> · {{ format(texts.project_saved_turn, lastSave.build) }}</template>
              · <a :href="git.same_files.history_url">{{ texts.project_saved_history }}</a>
            </div>
          </section>
        </template>
        <template v-else-if="git && hasCards.branch">
          <section class="agent-git-card">
            <h3 class="agent-git-head agent-side-handle">
              <SvgIcon name="octicon-git-branch" :size="14"/> {{ texts.git_branch }}
              <AgentRepoAddMenu
                v-if="drives" :home-id="homeId" :home-name="homeName" :task-index="taskIndex" :texts="texts" :busy="busy" :removable="[]"
                @add="emit('add-repo', $event)"
              />
            </h3>
            <template v-if="git.branch">
              <div class="tw-font-mono tw-break-anywhere">
                <a v-if="git.branch.state !== 'deleted' && git.branch.state !== 'missing'" :href="git.branch.url">{{ git.branch.name }}</a>
                <span v-else>{{ git.branch.name }}</span>
                ← <a :href="git.branch.base_url">{{ git.branch.base }}</a>
              </div>
              <div v-if="git.branch.state !== 'ok'" class="tw-text-text-light">{{ texts[`git_branch_${git.branch.state}`] }}</div>
              <div v-else-if="git.branch.base_upstream" class="agent-git-meta">
                {{ format(texts.git_ahead_behind_upstream, git.branch.ahead, git.branch.behind, git.branch.base) }}
              </div>
              <div v-else class="agent-git-meta">
                {{ format(texts.git_ahead_behind, git.branch.ahead, git.branch.behind, git.branch.base) }}
                · <a :href="git.branch.compare_url">{{ texts.git_compare }}</a>
              </div>
            </template>
            <div v-else class="tw-text-text-light">{{ texts.git_no_branch }}</div>
          </section>
        </template>
      </template>
      <template #commits>
        <template v-if="git?.branch">
          <section class="agent-git-card">
            <h3 class="agent-git-head agent-side-handle"><SvgIcon name="octicon-git-commit" :size="14"/> {{ texts.git_commits }}</h3>
            <div v-if="!git.commits.length" class="tw-text-text-light">{{ texts.git_no_commits }}</div>
            <ol v-else class="agent-git-commits">
              <li v-for="c in commits" :key="c.sha">
                <a class="agent-git-subject" :href="c.url" :title="c.summary">{{ c.summary }}</a>
                <div class="agent-git-meta">
                  <a class="tw-font-mono" :href="c.url">{{ shortSha(c.sha) }}</a>
                  · <relative-time :datetime="c.time" prefix=""/>
                  <template v-if="commitBy(c)"> · {{ commitBy(c) }}</template>
                  <span v-if="c.checkpoint" class="flex-text-inline" :title="texts.git_checkpoint">
                    <SvgIcon class="tw-text-green" name="octicon-check-circle" :size="12"/><span class="tw-sr-only">{{ texts.git_checkpoint }}</span>
                  </span>
                </div>
              </li>
            </ol>
            <div class="agent-git-meta">
              <button v-if="git.commits.length > shownCommits" class="agent-git-link" type="button" @click="allCommits = !allCommits">
                {{ allCommits ? texts.git_fewer : format(texts.git_show_all, git.commits.length) }}
              </button>
              <a v-if="git.more" :href="git.branch.commits_url">{{ format(texts.git_more, git.more) }}</a>
            </div>
          </section>
        </template>
      </template>
      <template #changes>
        <template v-if="git && hasCards.changes">
          <section class="agent-git-card">
            <div class="agent-git-tabs-row agent-side-handle flex-text-block">
              <Teleport v-if="dialogTabs" :to="dialogTabs" :disabled="!full">
                <div class="agent-git-tabs" role="tablist" :aria-label="texts.git_tabs" @keydown="onTabKey">
                  <button
                    id="agent-git-tab-changes" type="button" role="tab" class="agent-git-tab" :aria-selected="tab === 'changes'" :tabindex="tab === 'changes' ? 0 : -1"
                    aria-controls="agent-git-panel-changes" :title="git.branch ? format(texts.git_changes_vs, git.branch.base) : undefined" @click="selectTab('changes')"
                  >
                    {{ texts.git_changes }}<span v-if="changedCount !== null" class="agent-git-tab-count">{{ changedCount }}</span>
                  </button>
                  <button
                    id="agent-git-tab-files" type="button" role="tab" class="agent-git-tab" :aria-selected="tab === 'files'" :tabindex="tab === 'files' ? 0 : -1"
                    aria-controls="agent-git-panel-files" @click="selectTab('files')"
                  >
                    {{ texts.git_tab_files }}
                  </button>
                </div>
              </Teleport>
              <span class="tw-flex-1"/>
              <button ref="expandButton" type="button" class="btn interact-bg tw-p-1" :aria-label="expandLabel" :title="expandLabel" @click="expand">
                <SvgIcon :name="expandIcon" :size="14"/>
              </button>
              <button v-if="wide" ref="fullButton" type="button" class="btn interact-bg tw-p-1" :aria-label="texts.git_full_screen" :title="texts.git_full_screen" @click="openFull">
                <SvgIcon name="octicon-screen-full" :size="14"/>
              </button>
            </div>
            <Teleport v-if="changesDialog" :to="changesDialog" :disabled="!full">
              <div v-show="tab === 'changes'" id="agent-git-panel-changes" class="agent-git-panel" :class="{full}" role="tabpanel" aria-labelledby="agent-git-tab-changes">
                <AgentTaskChanges
                  v-if="hasHead" ref="changesPanel" class="agent-git-changes" :class="{full}" :git="git" :task-url="taskUrl" :texts="texts"
                  :ask="drives" :working="working" :notes="drives ? notes : null" @diff="diff = $event" @open-file="openInFiles" @ask="askAbout"
                  @send-notes="(paths) => toReply(() => emit('send-notes', paths))"
                />
                <div v-else class="tw-text-text-light">{{ git.same_files ? texts.project_saved_none : texts.git_no_changes_yet }}</div>
              </div>
              <div v-show="tab === 'files'" id="agent-git-panel-files" class="agent-git-panel" :class="{full}" role="tabpanel" aria-labelledby="agent-git-tab-files">
                <AgentTaskFiles
                  v-if="git.files" ref="filesPanel" :class="{full}" :files="git.files" :branch="git.branch" :same-files="Boolean(git.same_files)" :new-tags="Boolean(git.project || git.same_files)" :diff="diff" :working="working" :active="tab === 'files'"
                  :task-url="taskUrl" :texts="texts" :ask="drives" @show-change="showChange" @stale="emit('stale')" @file="onFile" @ask="askAbout"
                />
                <div v-else class="tw-text-text-light">{{ texts.git_files_none }}</div>
              </div>
            </Teleport>
          </section>
        </template>
      </template>
      <template #pull>
        <template v-if="git?.branch">
          <section class="agent-git-card">
            <h3 class="agent-git-head agent-side-handle"><SvgIcon name="octicon-git-pull-request" :size="14"/> {{ texts.git_pull }}</h3>
            <template v-if="git.pull">
              <a class="flex-text-inline" :href="git.pull.url">
                <SvgIcon :name="pullIcon.icon" :class="pullIcon.color" :size="14"/>
                <span class="tw-break-anywhere">#{{ git.pull.index }} {{ git.pull.title }}</span>
              </a>
              <div class="agent-git-meta">
                {{ texts[`git_pull_${git.pull.state}`] ?? git.pull.state }}
                <template v-if="git.pull.checks"> · {{ format(texts.git_pull_checks, stateText(git.pull.checks)) }}</template>
                <template v-if="git.pull.approvals"> · {{ format(texts.git_approvals, git.pull.approvals) }}</template>
                <template v-if="git.pull.changes_requested"> · {{ format(texts.git_changes_requested, git.pull.changes_requested) }}</template>
              </div>
            </template>
            <template v-else>
              <div v-if="git.merge" class="flex-text-block">
                <SvgIcon :name="mergeIcon.icon" :class="mergeIcon.color" :size="14"/>
                <span>{{ format(texts[`git_merge_${git.merge.state}`], git.branch.base) }}</span>
              </div>
              <ul v-if="git.merge?.files.length" class="agent-git-files tw-font-mono">
                <li v-for="f in git.merge.files" :key="f" class="tw-break-anywhere">{{ f }}</li>
                <li v-if="git.merge.more_files" class="tw-text-text-light">…</li>
              </ul>
            </template>
            <div v-if="git.checks" class="agent-git-checks">
              <div class="flex-text-block">
                <SvgIcon :name="stateIcon(git.checks.state).icon" :class="stateIcon(git.checks.state).color" :size="14"/>
                <span>{{ git.checks.state === 'none' ? texts.git_no_checks : format(texts.git_checks, stateText(git.checks.state)) }}</span>
                <span class="tw-font-mono tw-text-text-light">{{ shortSha(git.checks.sha) }}</span>
              </div>
              <ul v-if="git.checks.statuses.length" class="agent-git-statuses">
                <li v-for="s in git.checks.statuses" :key="s.context" class="flex-text-block" :title="s.description || stateText(s.state)">
                  <SvgIcon :name="stateIcon(s.state).icon" :class="stateIcon(s.state).color" :size="12"/>
                  <span class="tw-sr-only">{{ stateText(s.state) }}</span>
                  <a v-if="s.url" class="tw-font-mono tw-truncate tw-flex-1" :href="s.url" target="_blank" rel="noopener noreferrer">{{ s.context }}</a>
                  <span v-else class="tw-font-mono tw-truncate tw-flex-1">{{ s.context }}</span>
                  <span v-if="checkSeconds(s) !== null" class="tw-text-text-light">{{ formatSeconds(checkSeconds(s)!) }}</span>
                </li>
                <li v-if="git.checks.more" class="tw-text-text-light">{{ format(texts.git_more_checks, git.checks.more) }}</li>
              </ul>
            </div>
            <div class="agent-git-blocker">
              <template v-if="!offersPull(git)">{{ texts[`git_blocker_${git.blocker}`] ?? git.blocker }}</template>
              <button
                v-else class="ui small primary fluid button" type="button" :class="{loading: opening}" :disabled="opening" :aria-busy="opening"
                @click="emit('open-pull')"
              >
                {{ texts.git_open_pull }}
              </button>
            </div>
          </section>
        </template>
      </template>
      <template #ci>
        <section v-for="ci in git?.ci_branches ?? []" :key="ci.repo" class="agent-git-card agent-git-ci">
          <h3 class="agent-git-head agent-side-handle"><SvgIcon name="octicon-workflow" :size="14"/> {{ texts.git_ci_repo }}</h3>
          <a class="tw-break-anywhere" :href="ci.repo_url">{{ ci.repo }}</a>
          <div class="tw-font-mono tw-break-anywhere">
            <a v-if="ci.state === 'ok'" :href="ci.url">{{ ci.branch }}</a>
            <span v-else>{{ ci.branch }}</span>
            ← {{ ci.base }}
          </div>
          <div v-if="ci.state !== 'ok' && ci.pull?.state !== 'merged'" class="tw-text-text-light">{{ texts.git_branch_deleted }}</div>
          <div v-else-if="ci.state === 'ok'" class="agent-git-meta">
            <a :href="ci.draft_url">{{ texts.git_ci_open_draft }}</a>
            · {{ format(texts.git_ahead_behind, ci.ahead, ci.behind, ci.base) }}
            · <a :href="ci.compare_url">{{ texts.git_compare }}</a>
          </div>
          <template v-if="ci.pull">
            <a class="flex-text-inline" :href="ci.pull.url">
              <SvgIcon :name="pullStateIcon(ci.pull.state).icon" :class="pullStateIcon(ci.pull.state).color" :size="14"/>
              <span class="tw-break-anywhere">#{{ ci.pull.index }} {{ ci.pull.title }}</span>
            </a>
            <div class="agent-git-meta">
              {{ texts[`git_pull_${ci.pull.state}`] ?? ci.pull.state }}
              <template v-if="ci.pull.checks"> · {{ format(texts.git_pull_checks, stateText(ci.pull.checks)) }}</template>
              <template v-if="ci.pull.approvals"> · {{ format(texts.git_approvals, ci.pull.approvals) }}</template>
            </div>
          </template>
          <div v-else-if="ci.state === 'ok'" class="tw-text-text-light">{{ texts.git_ci_pull_none }}</div>
          <div v-if="ci.checks && ci.checks.state !== 'none'" class="flex-text-block">
            <SvgIcon :name="stateIcon(ci.checks.state).icon" :class="stateIcon(ci.checks.state).color" :size="14"/>
            <span>{{ format(texts.git_checks, stateText(ci.checks.state)) }}</span>
            <span class="tw-font-mono tw-text-text-light">{{ shortSha(ci.checks.sha) }}</span>
          </div>
        </section>
      </template>
      <template #upstream>
        <template v-if="upstream && hasCards.upstream">
          <section class="agent-git-card">
            <h3 class="agent-git-head agent-side-handle"><SvgIcon name="octicon-arrow-up" :size="14"/> {{ texts.git_upstream }}</h3>
            <template v-if="upstream.pr_url?.startsWith('https://')">
              <a class="flex-text-inline" :href="upstream.pr_url" target="_blank" rel="noopener noreferrer">
                <SvgIcon :name="upstreamIcon.icon" :class="upstreamIcon.color" :size="14"/>
                <span class="tw-break-anywhere">{{ upstream.upstream }}#{{ upstream.pr_number }}</span>
              </a>
              <div v-if="upstream.pr_state" class="agent-git-meta">
                {{ texts[`git_pull_${upstream.pr_state}`] ?? upstream.pr_state }}
                <template v-if="upstream.pr_checks"> · {{ format(texts.git_upstream_checks, stateText(upstream.pr_checks)) }}</template>
                <template v-if="upstream.pr_approvals"> · {{ format(texts.git_approvals, upstream.pr_approvals) }}</template>
                <template v-if="upstream.pr_changes_requested"> · {{ format(texts.git_changes_requested, upstream.pr_changes_requested) }}</template>
              </div>
            </template>
            <div v-if="upstream.target" class="agent-git-meta">{{ format(texts.git_upstream_to, upstream.target, upstream.head_branch) }}</div>
            <div v-if="upstream.sign_in" class="agent-git-meta">{{ format(texts[`git_upstream_sign_in_${upstream.sign_in}`], upstream.sign_in_login!) }}</div>
            <div v-if="upstream.sent_with" class="agent-git-meta">{{ format(texts[`git_upstream_sent_${upstream.sent_with}`], upstream.sent_by ?? '', upstream.sent_as ?? '') }}</div>
            <template v-if="upstream.commits.length">
              <div class="agent-git-meta">{{ format(texts.git_upstream_commits, `${upstream.commits.length}${upstream.more ? '+' : ''}`) }}</div>
              <ol class="agent-git-commits">
                <li v-for="c in upstream.commits.slice(0, shownCommits)" :key="c.sha">
                  <span class="agent-git-subject" :title="c.summary">{{ c.summary }}</span>
                  <div class="agent-git-meta"><span class="tw-font-mono">{{ shortSha(c.sha) }}</span> · {{ c.author }}</div>
                </li>
                <li v-if="upstream.commits.length > shownCommits || upstream.more" class="tw-text-text-light">…</li>
              </ol>
            </template>
            <button
              v-if="upstream.may_send" class="ui small primary button tw-mt-2" type="button" :class="{loading: sending}" :disabled="sending" :aria-busy="sending"
              @click="emit('send')"
            >
              {{ upstream.pr_number ? texts.git_upstream_send_again : texts.git_upstream_send }}
            </button>
            <template v-else-if="upstream.blocker">
              <div class="agent-git-blocker" role="status">{{ texts[`git_upstream_blocker_${upstream.blocker}`] ?? upstream.blocker }}</div>
              <a v-if="upstream.blocker === 'no_sign_in'" class="ui small basic button tw-mt-2" :href="`${appSubUrl}/user/settings/git-hosts`">{{ texts.git_upstream_git_hosts }}</a>
              <button
                v-else-if="upstream.blocker === 'no_upstream_base' && upstream.sign_in" class="ui small basic button tw-mt-2" type="button"
                :class="{loading: fetching}" :disabled="fetching" :aria-busy="fetching" @click="emit('fetch-upstream')"
              >
                {{ texts.git_upstream_fetch }}
              </button>
            </template>
          </section>
        </template>
      </template>
    </AgentTaskSide>
    <dialog ref="changesDialog" class="agent-full-dialog agent-git-changes-dialog" :aria-label="tab === 'files' ? texts.git_tab_files : texts.git_changes" @close="onDialogClose" @cancel="onDialogCancel">
      <div class="agent-git-dialog-head flex-text-block" :class="{'file-head': fileHead}">
        <template v-if="fileHead">
          <button type="button" class="agent-git-file-back" :aria-label="texts.git_file_back_label" @click="filesPanel?.closeFile()">
            <SvgIcon name="octicon-chevron-left" :size="14"/>{{ texts.git_file_back }}
          </button>
          <b class="agent-git-file-name">{{ openFileName }}</b>
        </template>
        <div v-show="!fileHead" ref="dialogTabs" class="tw-flex-1"/>
        <span v-if="fileHead" class="tw-flex-1"/>
        <button ref="closeButton" type="button" class="btn interact-bg tw-p-1" :aria-label="texts.git_close_full_screen" :title="texts.git_close_full_screen" @click="changesDialog!.close()">
          <SvgIcon name="octicon-x" :size="16"/>
        </button>
      </div>
    </dialog>
  </div>
</template>

<style scoped>
.agent-git-summary {
  cursor: pointer;
  padding: 8px 12px;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  background: var(--color-box-body);
  font-size: 13px;
  overflow-wrap: anywhere;
}

.agent-git-card {
  padding: 10px 12px;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  background: var(--color-box-body);
  font-size: 13px;
}

.agent-git-head {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0 0 6px;
  font-size: 11px;
  font-weight: var(--font-weight-semibold);
  letter-spacing: 0.04em;
  text-transform: uppercase;
  color: var(--color-text-light);
}

.agent-git-tabs-row { /* the mockup's tab row: the tabs' line runs under the card's two buttons too */
  gap: 2px;
  margin: -4px 0 8px;
  border-bottom: 1px solid var(--color-secondary);
}

.agent-git-tabs {
  display: flex;
}

.agent-git-tab {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  margin: 0 14px -1px 0;
  padding: 7px 0 8px;
  border: 0;
  border-bottom: 2px solid transparent;
  background: none;
  color: var(--color-text-light-3);
  font-size: 11px;
  font-weight: var(--font-weight-semibold);
  line-height: 1;
  letter-spacing: 0.04em;
  text-transform: uppercase;
  cursor: pointer;
}

.agent-git-tab[aria-selected="true"] {
  color: var(--color-text);
}

.agent-git-tab-count {
  padding: 2px 6px;
  border-radius: 99px;
  background: var(--color-box-header);
  color: var(--color-text-light-2);
  font-size: 10px;
  letter-spacing: 0;
}

.agent-git-dialog-head {
  gap: 2px;
  padding: 2px 12px 0;
  border-bottom: 1px solid var(--color-secondary);
}

.agent-git-dialog-head.file-head { /* a phone's open file: the mockup's scene 3 */
  gap: 8px;
  padding: 6px 12px;
  white-space: nowrap;
}

.agent-git-file-back {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  flex: none;
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-primary);
  font-size: 13px;
  cursor: pointer;
}

.agent-git-file-name {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  font: var(--font-weight-semibold) 12px var(--fonts-monospace);
}

.agent-git-panel.full {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
  padding: 8px 12px;
  overflow: auto;
}

.agent-git-changes.full {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
}

.agent-git-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0 4px;
  font-size: 12px;
  color: var(--color-text-light);
}

.agent-git-commits,
.agent-git-files,
.agent-git-statuses {
  margin: 0;
  padding: 0;
  list-style: none;
}

.agent-git-commits li + li {
  margin-top: 6px;
}

.agent-git-subject {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--color-text);
}

.agent-git-files {
  margin: 4px 0 0 20px;
  font-size: 12px;
}

.agent-git-checks {
  margin-top: 8px;
}

.agent-git-statuses {
  margin: 4px 0 0 20px;
  font-size: 12px;
}

.agent-git-blocker {
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px solid var(--color-secondary);
  color: var(--color-text-light);
}

.agent-git-add { /* the mockup's .btnrow; a reason too long for the row goes under the button */
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 10px;
  margin-top: 8px;
  font-size: 12px;
}

.agent-git-add .button {
  flex: none;
  margin: 0;
}

@media (max-width: 640px) { /* the card's width on a phone, its reason centred under it */
  .agent-git-add {
    justify-content: center;
  }
  .agent-git-add .button,
  .agent-git-clash-answers .button {
    flex-basis: 100%;
    min-height: 36px;
  }
}

.agent-git-clash-title { /* from here to the rest, the drawing at issue 1387 */
  margin-bottom: 3px;
  color: var(--color-warning-text);
  font-weight: var(--font-weight-semibold);
}

.agent-git-clash-file {
  display: flex;
  gap: 6px;
  padding: 2px 0;
  overflow-wrap: anywhere;
}

.agent-git-clash-file .svg {
  flex: none;
  margin-top: 3px;
  color: var(--color-text-light);
}

.agent-git-clash-answers {
  display: grid;
  gap: 6px;
  margin-top: 9px;
}

.agent-git-clash-answers .button {
  margin: 0;
}

.agent-git-clash-rest {
  margin-top: 8px;
  color: var(--color-text-light);
  font-size: 11px;
}

.agent-git-link {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-primary);
  cursor: pointer;
}

</style>
