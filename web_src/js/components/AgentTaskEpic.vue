<script lang="ts" setup>
import {computed} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {issueIcon} from '../features/agents/task-issues.ts';
import type {TaskEpic} from '../features/agents/task-epic.ts';

const props = defineProps<{epic: TaskEpic, busy: boolean, texts: Record<string, string>}>();
const emit = defineEmits<{pilot: [on: boolean], single: []}>();

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const total = computed(() => props.epic.steps.length + (props.epic.missing?.length ?? 0));
const progress = computed(() => {
  const done = format(props.texts.epic_card_done, props.epic.done);
  return props.epic.step ? `${format(props.texts.epic_card_step, props.epic.step, total.value)} · ${done}` : `${done} · ${format(props.texts.epic_card_steps, total.value)}`;
});
// one segment per step in the steps' order, a missing step's among them
const segments = computed(() => [
  ...props.epic.steps.map((s) => ({number: s.number!, url: s.url, state: s.state, label: `${s.number}. ${s.title} (${s.ref}): ${props.texts[`epic_step_${s.state}`]}`})),
  ...(props.epic.missing ?? []).map((n) => ({number: n, url: '', state: 'missing', label: format(props.texts.epic_card_missing, `#${n}`)})),
].sort((a, b) => a.number - b.number));
const reason = computed(() => (props.epic.stopped ? props.texts[`epic_pilot_reason_${props.epic.stopped.reason}`] ?? props.epic.stopped.reason : ''));
</script>

<template>
  <section class="agent-epic" :aria-label="texts.epic_title">
    <h3 class="agent-epic-head"><SvgIcon name="octicon-project-roadmap" :size="14"/> {{ texts.epic_title }}</h3>
    <div class="flex-text-block tw-items-start">
      <span role="img" :aria-label="texts[`issues_state_${epic.issue.state}`]" :data-tooltip-content="texts[`issues_state_${epic.issue.state}`]">
        <SvgIcon :name="issueIcon(epic.issue.state).icon" :class="issueIcon(epic.issue.state).color" :size="14"/>
      </span>
      <a class="agent-epic-name" :href="epic.issue.url"><span class="agent-epic-ref">{{ epic.issue.ref }}</span> {{ epic.issue.title }}</a>
    </div>
    <div class="agent-epic-meta tw-mt-1">{{ progress }}</div>
    <ol class="agent-epic-steps" :aria-label="format(texts.epic_card_steps, total)">
      <li v-for="s in segments" :key="s.number">
        <a
          v-if="s.url" :href="s.url" class="agent-epic-step" :class="[`agent-epic-step-${s.state}`, {current: s.number === epic.step}]"
          :aria-label="s.label" :data-tooltip-content="s.label" :aria-current="s.number === epic.step ? 'step' : undefined"
        />
        <span v-else class="agent-epic-step agent-epic-step-missing" role="img" :aria-label="s.label" :data-tooltip-content="s.label"/>
      </li>
    </ol>
    <div v-if="epic.missing?.length" class="agent-epic-meta agent-epic-warn">
      <SvgIcon name="octicon-alert" :size="12"/> {{ format(texts.epic_card_missing, epic.missing.map((n) => `#${n}`).join(', ')) }}
    </div>
    <div v-if="epic.project" class="agent-epic-line">
      <SvgIcon name="octicon-project" :size="14"/> <a class="agent-epic-name" :href="epic.project.url">{{ epic.project.title }}</a>
    </div>
    <div v-else-if="texts[`epic_board_${epic.project_note}`]" class="agent-epic-meta">{{ texts[`epic_board_${epic.project_note}`] }}</div>
    <div class="agent-epic-line">
      <SvgIcon name="octicon-rocket" :size="14"/> <span>{{ texts.epic_pilot }}:</span>
      <template v-if="epic.pilot">
        <span>{{ texts.epic_pilot_on }}</span>
        <a class="muted flex-text-inline" :href="epic.pilot.url"><img class="ui avatar" :src="epic.pilot.avatar" alt="" width="16" height="16"> {{ epic.pilot.name }}</a>
      </template>
      <span v-else class="agent-epic-meta">{{ texts.epic_pilot_off_label }}</span>
    </div>
    <div v-if="epic.stopped" class="agent-epic-meta agent-epic-indent">
      {{ epic.stopped.step ? format(texts.epic_card_stopped, epic.stopped.step, reason) : format(texts.epic_card_stopped_nostep, reason) }}
      · <relative-time :datetime="epic.stopped.at" prefix=""/>
    </div>
    <div v-if="epic.may.pilot_on || epic.may.pilot_off || epic.may.single" class="flex-text-block tw-flex-wrap tw-mt-2">
      <button
        v-if="epic.may.pilot_on" type="button" class="ui mini basic button" :class="{loading: busy}" :disabled="busy"
        :data-tooltip-content="texts.epic_pilot_hint" @click="emit('pilot', true)"
      >
        {{ epic.pilot ? texts.epic_pilot_take_over : texts.epic_pilot_turn_on }}
      </button>
      <button v-if="epic.may.pilot_off && epic.pilot" type="button" class="ui mini basic button" :disabled="busy" @click="emit('pilot', false)">
        {{ texts.epic_pilot_turn_off }}
      </button>
      <button v-if="epic.may.single" type="button" class="ui mini basic button" :disabled="busy" :data-tooltip-content="texts.epic_single_hint" @click="emit('single')">
        {{ texts.epic_single }}
      </button>
    </div>
  </section>
</template>

<style scoped>
.agent-epic {
  padding: 10px 12px;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  background: var(--color-box-body);
  font-size: 13px;
  margin-bottom: 12px;
}

.agent-epic-head {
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

.agent-epic-name {
  flex: 1;
  min-width: 0;
  overflow-wrap: anywhere;
  color: var(--color-text);
}

.agent-epic-ref,
.agent-epic-meta {
  color: var(--color-text-light);
}

.agent-epic-meta {
  font-size: 12px;
}

.agent-epic-line {
  display: flex;
  align-items: center;
  gap: 4px;
  margin-top: 6px;
}

.agent-epic-indent {
  margin-left: 18px; /* under the line's text, past its icon */
}

.agent-epic-warn {
  display: flex;
  align-items: center;
  gap: 4px;
  color: var(--color-warning-text);
}

.agent-epic-steps { /* one segment per step, in the steps' order */
  display: flex;
  gap: 3px;
  margin: 6px 0 2px;
  padding: 0;
  list-style: none;
}

.agent-epic-steps li {
  flex: 1;
  min-width: 0;
}

.agent-epic-step {
  display: block;
  height: 8px;
  border-radius: 2px;
  background: var(--color-secondary);
}

.agent-epic-step-done {
  background: var(--color-purple);
}

.agent-epic-step-doing {
  background: var(--color-yellow);
}

.agent-epic-step-missing {
  background: repeating-linear-gradient(-45deg, var(--color-secondary), var(--color-secondary) 2px, transparent 2px, transparent 4px);
}

.agent-epic-step.current { /* the task's own step */
  outline: 2px solid var(--color-primary);
  outline-offset: 1px;
}
</style>
