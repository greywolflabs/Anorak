<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, shallowRef, useTemplateRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentTaskChanges from './AgentTaskChanges.vue';
import AgentTaskRepos from './AgentTaskRepos.vue';
import AgentRepoAddMenu from './AgentRepoAddMenu.vue';
import {
  checkSeconds, checkStateIcon as stateIcon, formatSeconds,
  type GitCommit, type StateIcon, type TaskGit, type UpstreamPreview,
} from '../features/agents/task-git.ts';

// The task page's side column: where the agent's work stands in git, as the task's git route answers it, and sending it
// upstream for a repo imported from GitHub.
const props = defineProps<{
  git: TaskGit | null, failed: boolean, texts: Record<string, string>, taskUrl: string,
  upstream?: UpstreamPreview | null, sending?: boolean, opening?: boolean, expanded?: boolean,
  homeId: number, homeName: string, taskIndex: number, drives: boolean, busy: string,
}>();
const emit = defineEmits<{
  'send': [], 'open-pull': [], 'expand': [], 'order': [ids: number[]], 'merge-all': [],
  'add-repo': [body: {repo: string, name?: string, expect?: string}], 'remove-repo': [repo: string], 'restore-repo': [repo: string], 'ask-fix': [text: string],
}>();

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const shortSha = (sha: string) => sha.slice(0, 10);
const shownCommits = 5;

// below 1024 px the column sits above the chat as one line, which unfolds, and its changes open full screen
const changesDialog = useTemplateRef<HTMLDialogElement>('changesDialog');
const full = shallowRef(false);
const wideQuery = window.matchMedia('(min-width: 1024px)');
const wide = shallowRef(wideQuery.matches);
const unfolded = shallowRef(false);
let fullFromStack = false; // opened from the stacked column, it closes once the page is wide enough for the side panel
const onWide = (e: MediaQueryListEvent) => {
  wide.value = e.matches;
  if (e.matches && full.value && fullFromStack) changesDialog.value!.close();
};
onMounted(() => wideQuery.addEventListener('change', onWide));
onBeforeUnmount(() => wideQuery.removeEventListener('change', onWide));
const onToggle = (e: Event) => { if (!wide.value) unfolded.value = (e.target as HTMLDetailsElement).open };

const allCommits = shallowRef(false);
const commits = computed(() => (allCommits.value ? props.git!.commits : props.git!.commits.slice(0, shownCommits)));

const stateText = (state: string) => props.texts[`git_state_${state}`] ?? state;

// beside the chat, Expand widens the side panel and full screen moves the same markup into the dialog, as stacked
// its one button does, since a laptop's widest side panel is too narrow for side by side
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
  await nextTick();
  (wide.value && !fullFromStack ? fullButton : expandButton).value?.focus(); // also after the page widened, when the browser's own return may land elsewhere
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

const summary = computed(() => {
  const git = props.git;
  if (!git) return props.failed ? props.texts.git_failed : props.texts.git_loading;
  if (!git.branch) return props.texts.git_no_branch;
  const count = git.commits.length + git.more;
  const parts = [git.branch.name, count === 1 ? props.texts.git_commit_count_one : format(props.texts.git_commit_count, count)];
  if (git.pull) parts.push(`#${git.pull.index} ${props.texts[`git_pull_${git.pull.state}`] ?? git.pull.state}`);
  else if (git.checks && git.checks.state !== 'none') parts.push(stateText(git.checks.state));
  return parts.join(' · ');
});
</script>

<template>
  <aside class="agent-git" :aria-label="texts.git_title">
    <details :open="wide || unfolded" @toggle="onToggle">
      <summary class="agent-git-summary">{{ summary }}</summary>
      <div v-if="!git" class="agent-git-card tw-text-text-light">{{ failed ? texts.git_failed : texts.git_loading }}</div>
      <template v-else>
        <div v-if="failed" class="agent-git-card tw-text-text-light">{{ texts.git_stale }}</div>

        <AgentTaskRepos
          v-if="git.repos?.length" :git="git" :home-id="homeId" :home-name="homeName" :task-index="taskIndex" :texts="texts" :drives="drives" :busy="busy"
          @order="emit('order', $event)" @merge-all="emit('merge-all')" @add="emit('add-repo', $event)" @remove="emit('remove-repo', $event)"
          @restore="emit('restore-repo', $event)" @ask-fix="emit('ask-fix', $event)"
        />
        <section v-else class="agent-git-card">
          <h3 class="agent-git-head">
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

        <section v-if="git.branch" class="agent-git-card">
          <h3 class="agent-git-head"><SvgIcon name="octicon-git-commit" :size="14"/> {{ texts.git_commits }}</h3>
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

        <section v-if="git.branch?.head_sha" class="agent-git-card">
          <div class="agent-git-changes-head flex-text-block">
            <h3 class="agent-git-head tw-flex-1">
              <SvgIcon name="octicon-diff-modified" :size="14"/> {{ texts.git_changes }}
              <span class="tw-font-normal tw-text-text-light">{{ format(texts.git_changes_vs, git.branch.base) }}</span>
            </h3>
            <button ref="expandButton" type="button" class="btn interact-bg tw-p-1" :aria-label="expandLabel" :title="expandLabel" @click="expand">
              <SvgIcon :name="expandIcon" :size="14"/>
            </button>
            <button v-if="wide" ref="fullButton" type="button" class="btn interact-bg tw-p-1" :aria-label="texts.git_full_screen" :title="texts.git_full_screen" @click="openFull">
              <SvgIcon name="octicon-screen-full" :size="14"/>
            </button>
          </div>
          <Teleport v-if="changesDialog" :to="changesDialog" :disabled="!full">
            <AgentTaskChanges class="agent-git-changes" :class="{full}" :git="git" :task-url="taskUrl" :texts="texts"/>
          </Teleport>
        </section>

        <section v-if="git.branch" class="agent-git-card">
          <h3 class="agent-git-head"><SvgIcon name="octicon-git-pull-request" :size="14"/> {{ texts.git_pull }}</h3>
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
            <template v-if="git.blocker">{{ texts[`git_blocker_${git.blocker}`] ?? git.blocker }}</template>
            <button
              v-else class="ui small primary fluid button" type="button" :class="{loading: opening}" :disabled="opening" :aria-busy="opening"
              @click="emit('open-pull')"
            >
              {{ texts.git_open_pull }}
            </button>
          </div>
        </section>

        <section v-for="ci in git.ci_branches ?? []" :key="ci.repo" class="agent-git-card agent-git-ci">
          <h3 class="agent-git-head"><SvgIcon name="octicon-workflow" :size="14"/> {{ texts.git_ci_repo }}</h3>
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

        <section v-if="upstream && (upstream.may_send || upstream.blocker || upstream.pr_url)" class="agent-git-card">
          <h3 class="agent-git-head"><SvgIcon name="octicon-arrow-up" :size="14"/> {{ texts.git_upstream }}</h3>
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
          <div v-else-if="upstream.blocker" class="agent-git-blocker" role="status">{{ texts[`git_upstream_blocker_${upstream.blocker}`] ?? upstream.blocker }}</div>
        </section>
      </template>
    </details>
    <dialog ref="changesDialog" class="agent-git-changes-dialog" :aria-label="texts.git_changes" @close="onDialogClose">
      <div class="agent-git-changes-head flex-text-block">
        <h3 class="agent-git-head tw-flex-1">
          <SvgIcon name="octicon-diff-modified" :size="14"/> {{ texts.git_changes }}
          <span v-if="git?.branch" class="tw-font-normal tw-text-text-light">{{ format(texts.git_changes_vs, git.branch.base) }}</span>
        </h3>
        <button ref="closeButton" type="button" class="btn interact-bg tw-p-1" :aria-label="texts.git_close_full_screen" :title="texts.git_close_full_screen" @click="changesDialog!.close()">
          <SvgIcon name="octicon-x" :size="16"/>
        </button>
      </div>
    </dialog>
  </aside>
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
  margin-top: 12px;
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

.agent-git-changes-head {
  margin-bottom: 6px;
}

.agent-git-changes-head > .agent-git-head {
  margin: 0;
}

.agent-git-changes-dialog {
  width: 100%;
  height: 100dvh;
  max-width: none;
  max-height: none;
  margin: 0;
  padding: 0;
  border: 0;
  background: var(--color-body);
  color: var(--color-text);
  font-size: 13px;
  overscroll-behavior: contain;
}

.agent-git-changes-dialog[open] { /* a dialog's display: none is the browser's, which any display of the page's own would override */
  display: flex;
  flex-direction: column;
}

.agent-git-changes-dialog::backdrop {
  background: var(--color-overlay-backdrop);
}

.agent-git-changes-dialog > .agent-git-changes-head {
  margin: 0;
  padding: 8px 12px;
  border-bottom: 1px solid var(--color-secondary);
}

.agent-git-changes.full {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
  padding: 8px 12px;
  overflow: auto;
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

.agent-git-link {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-primary);
  cursor: pointer;
}

@media (min-width: 1024px) {
  .agent-git-summary {
    display: none;
  }

  .agent-git details > :nth-child(2) {
    margin-top: 0;
  }
}
</style>
