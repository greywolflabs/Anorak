<script lang="ts" setup>
import {shallowRef} from 'vue';
import AgentTaskTerminal from './AgentTaskTerminal.vue';
import {GET} from '../modules/fetch.ts';
import {terminalPlace, type TaskTerminal, type TerminalFacts} from '../features/agents/task-terminal.ts';

const props = defineProps<{task: number, terminal: TaskTerminal, facts: TerminalFacts, factsUrl: string, savedUrl: string, project: boolean}>();
const where = terminalPlace(props.terminal.texts, {index: props.task, workspace_mode: props.project ? 'project' : 'worktree'}).where;

// the task as the page loaded, read again each time the agent host answers: the least it needs, not the task's live feed.
// One read at a time, so an older answer never lands last; one asked meanwhile runs once after it
const facts = shallowRef(props.facts);
let reading = false;
let again = false;
async function read() {
  reading = true;
  do {
    again = false;
    try {
      const resp = await GET(props.factsUrl);
      if (resp.ok) facts.value = await resp.json();
    } catch {
      // it keeps what it read last
    }
  } while (again);
  reading = false;
}
function onState(state: string) {
  if (state !== 'connected' && state !== 'no_workspace') return;
  if (reading) again = true;
  else read();
}
</script>

<template>
  <AgentTaskTerminal
    page :terminal="terminal" :task="task" :where="where" :status="facts.status" :builds="facts.builds" :agent-working="facts.working"
    :theirs="!facts.drives" :driver="facts.driver" :project="project" :saved-url="savedUrl" @state="onState"
  />
</template>
