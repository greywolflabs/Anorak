<script lang="ts" setup>
import {computed, onBeforeUnmount, onMounted, shallowRef, useTemplateRef, watch, type Component} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {folderWords, retriesFolder, type TaskTerminal} from '../features/agents/task-terminal.ts';
import {format} from '../features/agents/added-repos.ts';
import {terminalRetryDelay} from '../features/agents/terminal-connection.ts';

const props = defineProps<{
  terminal: TaskTerminal, task: number, where?: string, branch?: string, restored?: boolean, agentWorking?: boolean,
  status: string, builds: number, project: boolean, savedUrl: string,
  page?: boolean, // the Terminal page opened from the task, rather than the task page's drawer
  theirs?: boolean, driver?: string, // the folder is the driver's: the drawer is only ever theirs, the page may be an old link
}>();
const emit = defineEmits<{hide: [], state: [string]}>();
const drives = computed(() => !props.theirs);
const focusFrom = document.activeElement; // where the keyboard was as the drawer opened, before xterm's script loads

// xterm is large and most visits to a task never open a terminal, so it loads on the first open
const AgentTerminal = shallowRef<Component | null>(null);
const failed = shallowRef(false);
// said once as the line appears, also when the drawer opens during a turn: a live region is heard only once it's in the
// page empty; it stays through xterm's load, which replaces the bar the line sits under
const announcing = shallowRef(false);

// the host's answer picks the words: only when it says the folder isn't ready does the task's history say why
const state = shallowRef('connecting');
const words = computed(() => folderWords(state.value, {status: props.status, builds: props.builds, working: Boolean(props.agentWorking), drives: drives.value}));
const view = useTemplateRef<{retryFolder: () => void}>('view');
let retryTimer: ReturnType<typeof setTimeout> | undefined;
let retries = 0;
function onState(s: string) {
  state.value = s;
  if (s === 'connected') retries = 0;
  emit('state', s);
}
// a build turn makes the folder after it starts, so the drawer tries again while one runs, and at once when one starts
function scheduleRetry() {
  clearTimeout(retryTimer);
  if (!drives.value || !retriesFolder(state.value, props.status, Boolean(props.agentWorking))) return;
  retryTimer = setTimeout(() => view.value?.retryFolder(), Math.min(5000, terminalRetryDelay(retries++)));
}
watch([state, () => props.status, () => props.agentWorking, drives], scheduleRetry);
watch(() => props.builds, (builds, old) => {
  if (builds <= old) return;
  retries = 0;
  view.value?.retryFolder();
});
onBeforeUnmount(() => clearTimeout(retryTimer));

onMounted(async () => {
  setTimeout(() => { announcing.value = true }, 100);
  try {
    AgentTerminal.value = (await import('./AgentTerminal.vue')).default;
  } catch (err) {
    console.error('AgentTerminal failed to load', err);
    failed.value = true;
  }
});
</script>

<template>
  <section id="agent-task-terminal" class="agent-task-terminal" :aria-label="terminal.texts.title">
    <component
      :is="AgentTerminal" v-if="AgentTerminal" ref="view" :drawer="!page" :quiet="Boolean(words)" :socket-url="terminal.socket_url" :task="String(props.task)"
      :sign-in-url="terminal.sign_in_url" :texts="terminal.texts" :where="where" :branch="branch" :no-focus="restored" :focus-from="focusFrom"
      @state="onState"
    >
      <template #label>
        <SvgIcon name="octicon-terminal"/><b class="agent-task-terminal-title">{{ terminal.texts.title }}</b>
      </template>
      <template #say>
        <template v-if="words === 'theirs'">{{ format(terminal.texts[status === 'done' ? 'task_theirs_done' : 'task_theirs'], driver ?? '') }}</template>
        <template v-else-if="words === 'no_folder'">{{ terminal.texts.task_no_folder }}</template>
        <template v-else>{{ terminal.texts.task_cleaned }} <a :href="savedUrl">{{ terminal.texts.saved_work }}</a></template>
      </template>
      <template #end>
        <a v-if="words === 'no_folder'" class="ui mini basic button" :href="terminal.repo_page_url">{{ terminal.texts.repo_terminal }}</a>
        <a v-if="!words && !page" class="agent-task-terminal-icon" :href="terminal.page_url" target="_blank" rel="noopener" :aria-label="terminal.texts.own_page" :data-tooltip-content="terminal.texts.own_page"><SvgIcon name="octicon-link-external"/></a>
        <button v-if="!page" class="agent-task-terminal-icon" type="button" :aria-label="terminal.texts.hide" :data-tooltip-content="terminal.texts.hide" @click="emit('hide')"><SvgIcon name="octicon-x"/></button>
      </template>
      <template #notice="{screen}">
        <div v-if="project && screen" class="agent-task-terminal-project">
          <SvgIcon class="tw-shrink-0 tw-mt-0.5" name="octicon-info" :size="13"/><span>{{ terminal.texts.task_project_line }}</span>
        </div>
        <div v-if="agentWorking && !words" class="agent-task-terminal-working" aria-hidden="true">
          <SvgIcon class="tw-shrink-0 tw-mt-0.5" name="octicon-alert" :size="13"/><span><strong>{{ terminal.texts.task_working }}</strong> {{ terminal.texts.task_working_more }}</span>
        </div>
      </template>
    </component>
    <div v-else class="agent-task-terminal-bar flex-text-block">
      <SvgIcon name="octicon-terminal"/><b class="agent-task-terminal-title">{{ terminal.texts.title }}</b>
      <SvgIcon name="octicon-dot-fill" :class="failed ? 'tw-text-red' : 'tw-text-yellow'"/>
      <span class="tw-flex-1" role="status" aria-live="polite" aria-atomic="true">{{ failed ? terminal.texts.load_failed : terminal.texts.connecting }}</span>
      <button v-if="!page" class="agent-task-terminal-icon" type="button" :aria-label="terminal.texts.hide" :data-tooltip-content="terminal.texts.hide" @click="emit('hide')"><SvgIcon name="octicon-x"/></button>
    </div>
    <div v-if="!AgentTerminal && !failed && project" class="agent-task-terminal-project">
      <SvgIcon class="tw-shrink-0 tw-mt-0.5" name="octicon-info" :size="13"/><span>{{ terminal.texts.task_project_line }}</span>
    </div>
    <div v-if="!AgentTerminal && agentWorking" class="agent-task-terminal-working" aria-hidden="true">
      <SvgIcon class="tw-shrink-0 tw-mt-0.5" name="octicon-alert" :size="13"/><span><strong>{{ terminal.texts.task_working }}</strong> {{ terminal.texts.task_working_more }}</span>
    </div>
    <div class="tw-sr-only" aria-live="polite">{{ announcing && agentWorking && !words ? `${terminal.texts.task_working} ${terminal.texts.task_working_more}` : '' }}</div>
  </section>
</template>

<style scoped>
/* the mockup's drawer, docs/anorak/design/agents/task-terminal.html */
.agent-task-terminal {
  background: var(--color-box-body);
}

.agent-task-terminal-bar {
  gap: 8px;
  min-height: 34px;
  padding: 5px 10px;
  border-bottom: 1px solid var(--color-secondary);
}

.agent-task-terminal-title {
  margin-right: 4px;
  font-weight: var(--font-weight-semibold);
}

.agent-task-terminal-icon {
  display: grid;
  place-items: center;
  flex: none;
  width: 24px;
  height: 24px;
  padding: 0;
  border: 0;
  border-radius: 4px;
  background: none;
  color: var(--color-text-light);
  cursor: pointer;
}

.agent-task-terminal-working { /* the mockup's .strip: the agent's turn is in this folder too */
  display: flex;
  align-items: flex-start;
  gap: 8px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--color-warning-border);
  background: var(--color-warning-bg);
  color: var(--agent-terminal-warning-text, var(--color-warning-text));
  font-size: 12px;
  line-height: 1.4;
}

.agent-task-terminal-project { /* the mockup's .strip.info: the shell is the repository's one project folder */
  display: flex;
  align-items: flex-start;
  gap: 8px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--color-info-border);
  background: var(--color-info-bg);
  font-size: 12px;
  line-height: 1.4;
}

.agent-task-terminal-icon:hover {
  background: var(--color-hover);
  color: var(--color-text);
}
</style>
