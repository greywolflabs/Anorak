<script lang="ts" setup>
import {computed} from 'vue';
import SvgIcon from './SvgIcon.vue';
import type {SvgName} from '../svg.ts';
import AgentTaskMemoryCard from './AgentTaskMemoryCard.vue';
import AgentTaskSubAgent from './AgentTaskSubAgent.vue';
import AgentTaskAskedBy from './AgentTaskAskedBy.vue';
import {memorySteps, type ChatItem, type WorkStep} from '../features/agents/chat-model.ts';
import {approvalOutcome, askedByLine, statusIcons, statusWord, stepApproval, stepLabel, stepStatus, stepTag, stepTitle} from '../features/agents/work-step.ts';

// The steps of the agent's work: a run's, or those a sub-agent took, of which the first five show and the rest fold. In
// the sub-agent's own view (view) they all show, without the ids, which the chat's have.
defineOptions({name: 'AgentTaskSteps'});
const props = defineProps<{
  steps: WorkStep[],
  under?: string, // the key of the sub-agent's call whose steps these are
  view?: boolean,
  openSub: (seq: number, from: HTMLElement) => void, // opens a sub-agent beside the chat
  texts: Record<string, string>,
  repo: string, // owner/name, for the memory cards
  foundKey: string, // the event a link opened the task at, outlined
  checks: Map<string, {label: string, state: string, icon: SvgName, color: string}>, // checkpoints' statuses, by commit
  memoryUrl: (item: Extract<ChatItem, {type: 'tool'}>) => string, // a memory save's page, empty for all but its owner
  opened: ReadonlySet<string>, // what the reader unfolded, by key, which outlives a run joining another
  setOpen: (key: string, open: boolean) => void,
}>();

const firstSteps = 5;
const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const shown = computed(() => (props.under ? props.steps.slice(0, firstSteps) : props.steps));
const rest = computed(() => (props.under ? props.steps.slice(firstSteps) : []));
const restKey = computed(() => `${props.under}:more`);
const shared = computed(() => ({texts: props.texts, repo: props.repo, foundKey: props.foundKey, checks: props.checks, memoryUrl: props.memoryUrl, opened: props.opened, setOpen: props.setOpen, openSub: props.openSub}));
const onToggle = (key: string, e: Event) => props.setOpen(key, (e.target as HTMLDetailsElement).open);
</script>

<template>
  <div class="agent-steps" :class="{'agent-steps-sub': under || view}">
    <template v-for="step in shown" :key="step.key">
      <div v-if="step.item.type === 'checkpoint'" class="agent-step-line tw-font-mono">
        {{ format(texts[step.item.adopted ? 'checkpoint_adopted' : 'checkpoint'], step.item.sha.slice(0, 10)) }}
        <span v-if="checks.has(step.item.sha)" class="flex-text-inline" :title="checks.get(step.item.sha)!.state">
          · {{ checks.get(step.item.sha)!.label }}
          <SvgIcon :name="checks.get(step.item.sha)!.icon" :class="checks.get(step.item.sha)!.color" :size="12"/>
          <span class="tw-sr-only">{{ checks.get(step.item.sha)!.state }}</span>
        </span>
      </div>
      <template v-else-if="step.steps">
        <AgentTaskSubAgent :step="step" :texts="texts" :opened="opened" :set-open="setOpen" :open-sub="openSub" :view="view" :class="{'agent-found': step.key === foundKey}">
          <AgentTaskSteps v-bind="shared" :steps="step.steps" :under="step.key"/>
        </AgentTaskSubAgent>
        <!-- a memory save shows also while its row is folded -->
        <template v-if="!opened.has(step.key)">
          <AgentTaskMemoryCard v-for="card in memorySteps(step.steps)" :key="card.key" :card="card.memory" :repo="repo" :texts="texts"/>
        </template>
      </template>
      <details v-else :id="view ? undefined : `agent-${step.key}`" class="agent-step" :class="{'agent-found': step.key === foundKey}" :data-step="step.item.type" :open="opened.has(step.key)" @toggle="onToggle(step.key, $event)">
        <summary class="flex-text-block">
          <SvgIcon v-if="stepStatus(step)" :name="statusIcons[stepStatus(step)].icon" :class="statusIcons[stepStatus(step)].color" :size="14"/>
          <span v-if="stepStatus(step)" class="tw-sr-only">{{ statusWord(stepStatus(step), texts) }}</span>
          <span class="agent-step-label" :title="stepTitle(step)">{{ stepLabel(step, texts) }}</span>
          <span v-if="stepTag(step, texts)" class="agent-step-tag" :title="askedByLine(step, texts) || undefined">{{ stepTag(step, texts) }}</span>
          <span v-if="askedByLine(step, texts)" class="tw-sr-only">{{ askedByLine(step, texts) }}</span>
        </summary>
        <template v-if="step.item.type === 'thinking' || step.item.type === 'streaming'">
          <div class="tw-whitespace-pre-wrap">{{ step.item.text }}</div>
        </template>
        <template v-else>
          <div v-if="stepApproval(step)" class="tw-mt-1">
            <code class="tw-break-anywhere">{{ stepApproval(step)!.summary }}</code> · {{ approvalOutcome(stepApproval(step)!, texts) }}
            <template v-if="step.askedBy"> · <AgentTaskAskedBy :step="step.askedBy" :texts="texts" :open-sub="openSub"/></template>
          </div>
          <template v-if="step.item.type === 'tool'">
            <pre v-if="step.item.input" class="agent-pre">{{ step.item.input }}</pre>
            <pre v-if="step.item.output" class="agent-pre">{{ step.item.output }}</pre>
            <a v-if="memoryUrl(step.item)" :href="memoryUrl(step.item)">{{ texts.memory_see_change }}</a>
            <div v-if="step.item.omitted">{{ format(texts.tool_omitted, step.item.omitted) }}</div>
          </template>
        </template>
      </details>
      <AgentTaskMemoryCard v-if="step.item.type === 'tool' && step.item.memory" :card="step.item.memory" :repo="repo" :texts="texts"/>
    </template>
    <template v-if="rest.length">
      <details class="agent-steps-more" :open="opened.has(restKey)" @toggle="onToggle(restKey, $event)">
        <summary>… {{ format(texts[rest.length === 1 ? 'agents_more_steps' : 'agents_more_steps_n'], rest.length) }}</summary>
        <AgentTaskSteps v-bind="shared" :steps="rest"/>
      </details>
      <template v-if="!opened.has(restKey)">
        <AgentTaskMemoryCard v-for="card in memorySteps(rest)" :key="card.key" :card="card.memory" :repo="repo" :texts="texts"/>
      </template>
    </template>
  </div>
</template>

<style scoped>
.agent-steps {
  display: flex;
  flex-direction: column;
  gap: 2px;
  margin: 4px 0 4px 4px;
  padding-left: 12px;
  border-left: 2px solid var(--color-secondary);
}

.agent-steps-sub { /* a sub-agent's, as docs/anorak/design/agents/agents-used.html draws them */
  gap: 4px;
  margin: 0 0 0 2px;
  padding-left: 10px;
  border-left-width: 1px;
  font-size: 12px;
}

.agent-steps-more > .agent-steps {
  gap: 4px;
  margin: 4px 0 0;
  padding-left: 0;
  border-left: 0;
}

.agent-steps-more > summary {
  padding-left: 14px;
  list-style: none;
  color: var(--color-text-light-3);
}

.agent-step > summary,
.agent-steps-more > summary {
  cursor: pointer;
}

.agent-step > summary {
  list-style: none;
}

.agent-step > summary::-webkit-details-marker,
.agent-steps-more > summary::-webkit-details-marker {
  display: none;
}

.agent-step-label {
  min-width: 0;
  overflow-wrap: anywhere;
}

.agent-step-tag {
  padding: 0 6px;
  border: 1px solid var(--color-secondary);
  border-radius: 999px;
  font-size: 11px;
  white-space: nowrap;
}

.agent-step-line {
  font-size: 12px;
}

.agent-pre {
  max-height: 320px;
  margin: 8px 0 0;
  padding: 8px;
  overflow: auto;
  border-radius: var(--border-radius);
  background: var(--color-console-bg);
  color: var(--color-console-fg);
  white-space: pre-wrap;
}

@media (pointer: coarse) { /* at least 32px to tap */
  .agent-step > summary,
  .agent-steps-more > summary {
    padding-block: 6px;
  }
}
</style>
