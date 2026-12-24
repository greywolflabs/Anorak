<script lang="ts" setup>
import {computed, onBeforeUnmount, shallowRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentTaskClamp from './AgentTaskClamp.vue';
import AgentTaskAskedBy from './AgentTaskAskedBy.vue';
import {engineLetter, tileClass} from '../features/agents/agent-profiles.ts';
import {isOmitted, type ChatItem, type WorkStep} from '../features/agents/chat-model.ts';
import {approvalOutcome, askedByLine, statusIcons, statusWord, stepLabel, stepStatus, stepTag, subAgentLine} from '../features/agents/work-step.ts';

// A sub-agent's row in the agent's work, folded to its name and state: open, what it was asked, its steps (the slot) and
// its answer. opened and setOpen hold what the reader unfolded, by key. openSub opens it beside the chat, which in the
// view of the one that started it (view) is all its row does.
const props = defineProps<{
  step: WorkStep, texts: Record<string, string>, opened: ReadonlySet<string>, setOpen: (key: string, open: boolean) => void,
  openSub: (seq: number, from: HTMLElement) => void, view?: boolean,
}>();

const item = computed(() => props.step.item as Extract<ChatItem, {type: 'tool'}>);
const sub = computed(() => item.value.sub!);
const status = computed(() => stepStatus(props.step));
const omitted = computed(() => isOmitted(item.value.output));
const answered = computed(() => Boolean(item.value.output) && ['ok', 'error'].includes(status.value));
const openView = (from: HTMLElement) => props.openSub(Number(props.step.key.slice(1)), from); // its key is e<seq>

const now = shallowRef(Date.now());
let clock: ReturnType<typeof setInterval> | null = null;
function stopClock() {
  if (clock) clearInterval(clock);
  clock = null;
}
watch(() => status.value === 'running', (running) => {
  stopClock();
  now.value = Date.now();
  if (running) clock = setInterval(() => { now.value = Date.now() }, 1000);
}, {immediate: true});
onBeforeUnmount(stopClock);
</script>

<template>
  <button v-if="view" type="button" class="agent-sub" data-step="sub-agent" @click="openView($event.currentTarget as HTMLElement)">
    <span class="agent-sub-top">
      <span class="agent-eng" :class="tileClass(sub.engine)" aria-hidden="true">{{ engineLetter(sub.engine) }}</span>
      <b class="gt-ellipsis" :title="stepLabel(step, texts)">{{ stepLabel(step, texts) }}</b>
      <span class="tw-flex-1"/>
      <SvgIcon :name="statusIcons[status].icon" :class="statusIcons[status].color" :size="14"/>
      <span class="tw-sr-only">{{ statusWord(status, texts) }}</span>
    </span>
    <span class="agent-sub-meta">{{ subAgentLine(step, texts, now) }}</span>
  </button>
  <details v-else :id="`agent-${step.key}`" class="agent-sub" data-step="sub-agent" :open="opened.has(step.key)" @toggle="setOpen(step.key, ($event.target as HTMLDetailsElement).open)">
    <summary>
      <span class="agent-sub-top">
        <SvgIcon name="octicon-triangle-down" :size="12" class="agent-sub-arrow"/>
        <span class="agent-eng" :class="tileClass(sub.engine)" aria-hidden="true">{{ engineLetter(sub.engine) }}</span>
        <b class="gt-ellipsis" :title="stepLabel(step, texts)">{{ stepLabel(step, texts) }}</b>
        <span class="tw-flex-1"/>
        <span v-if="step.approval && status !== 'denied'" class="agent-step-tag" :title="askedByLine(step, texts) || undefined">{{ stepTag(step, texts) }}</span>
        <span v-if="step.approval && status !== 'denied' && askedByLine(step, texts)" class="tw-sr-only">{{ askedByLine(step, texts) }}</span>
        <SvgIcon :name="statusIcons[status].icon" :class="statusIcons[status].color" :size="14"/>
        <span class="tw-sr-only">{{ statusWord(status, texts) }}</span>
      </span>
      <span class="agent-sub-meta">{{ subAgentLine(step, texts, now) }}</span>
    </summary>
    <div v-if="step.approval" class="tw-mt-1">
      <code class="tw-break-anywhere">{{ step.approval.summary }}</code> · {{ approvalOutcome(step.approval, texts) }}<template v-if="step.askedBy"> · <AgentTaskAskedBy :step="step.askedBy" :texts="texts" :open-sub="openSub"/></template>
    </div>
    <template v-if="sub.askedState !== 'not_given'">
      <div class="agent-sub-label">{{ texts.agents_asked }}</div>
      <div class="agent-sub-text">
        <template v-if="sub.askedState === 'omitted'">{{ texts.agents_left_out }}</template>
        <AgentTaskClamp v-else :text="sub.asked" :label="texts.agents_asked" :open="opened.has(`${step.key}:asked`)" :more="texts.agents_text_more" :less="texts.agents_text_less" @open="setOpen(`${step.key}:asked`, $event)"/>
      </div>
    </template>
    <template v-if="step.steps!.length">
      <div class="agent-sub-label">{{ texts.agents_did }}</div>
      <slot/>
    </template>
    <template v-if="answered">
      <div class="agent-sub-label">{{ texts.agents_answered }}</div>
      <div class="agent-sub-text">
        <template v-if="omitted">{{ texts.agents_left_out }}</template>
        <AgentTaskClamp v-else :text="item.output" :label="stepLabel(step, texts)" :open="opened.has(`${step.key}:answered`)" :more="texts.agents_text_open" @open="setOpen(`${step.key}:answered`, $event)" @elsewhere="openView"/>
        <div v-if="item.omitted" class="agent-sub-meta">{{ texts.tool_omitted.replace('%[1]d', String(item.omitted)) }}</div>
      </div>
    </template>
    <button v-if="!answered || omitted" type="button" class="agent-sub-open agent-sub-link" :aria-label="`${texts.agents_text_open}: ${stepLabel(step, texts)}`" @click="openView($event.currentTarget as HTMLElement)">{{ texts.agents_text_open }}</button>
  </details>
</template>

<style scoped>
/* sizes from docs/anorak/design/agents/agents-used.html, scene 2; its purple in web_src/css/user/agent-profiles.css */
.agent-sub {
  padding: 7px 9px;
  border: 1px solid var(--color-secondary-dark-1);
  border-radius: 8px;
  background: var(--color-box-body);
  font-size: 12.5px;
  line-height: 1.45;
}

button.agent-sub {
  display: block;
  width: 100%;
  color: inherit;
  text-align: start;
  cursor: pointer;
}

button.agent-sub:hover {
  background: var(--color-hover);
}

button.agent-sub .agent-sub-meta {
  margin-left: 0;
}

.agent-sub-open {
  margin-top: 6px;
  padding: 0;
  border: 0;
  background: none;
  font: inherit;
  font-size: 12px;
  cursor: pointer;
}

.agent-sub > summary {
  list-style: none;
  cursor: pointer;
}

.agent-sub > summary::-webkit-details-marker {
  display: none;
}

button.agent-sub:focus-visible,
.agent-sub-open:focus-visible,
.agent-sub > summary:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 1px;
}

.agent-sub-top {
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
  color: var(--color-text);
}

.agent-sub-arrow {
  flex: none;
  margin: 0 -2px;
  transform: rotate(-90deg);
}

.agent-sub[open] > summary .agent-sub-arrow {
  transform: none;
}

.agent-sub-top > .agent-eng {
  width: 14px;
  height: 14px;
  border-radius: 3px;
  font-size: 8.5px;
}

.agent-sub-meta {
  display: block;
  margin: 2px 0 0 21px;
  font-size: 11px;
  color: var(--color-text-light-3);
  overflow-wrap: anywhere;
}

.agent-sub-text > .agent-sub-meta {
  margin-left: 0;
}

.agent-sub-label {
  margin: 9px 0 4px;
  font: var(--font-weight-semibold) 10px/1 var(--fonts-regular);
  letter-spacing: 0.06em;
  text-transform: uppercase;
  color: var(--color-text-light-3);
}

.agent-step-tag {
  padding: 0 6px;
  border: 1px solid var(--color-secondary);
  border-radius: 999px;
  font-size: 11px;
  white-space: nowrap;
}

@media (pointer: coarse) { /* at least 32px to tap */
  .agent-sub > summary {
    padding-block: 3px;
  }

  .agent-sub-open {
    min-height: 32px;
  }
}
</style>
