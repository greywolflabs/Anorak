<script lang="ts" setup>
import SvgIcon from './SvgIcon.vue';
import {isMac} from '../utils.ts';
import type {QueuedMessage} from '../features/agents/queued.ts';

// the driver's message waiting for the turn to end, or held for them to decide
defineProps<{message: QueuedMessage, inLoop: boolean, busy: string, texts: Record<string, string>}>();
defineEmits<{now: [], edit: [], remove: []}>();
</script>

<template>
  <div class="agent-queued" :class="{'agent-queued-held': message.held}" role="group" :aria-label="message.held ? texts.queued_not_sent : texts.queued_title">
    <div class="agent-queued-head" role="status">
      <SvgIcon name="octicon-clock" :size="14"/>
      <span v-if="message.held"><strong>{{ texts.queued_not_sent }}</strong> · {{ texts[`queued_held_${message.held}`] }}</span>
      <span v-else><strong>{{ texts.queued_title }}</strong> · {{ inLoop ? texts.queued_after_loop : texts.queued_after_turn }}</span>
      <template v-if="!message.held">
        <span class="tw-flex-1"/>
        <button class="agent-composer-icon" type="button" :aria-label="texts.queued_edit" :title="texts.queued_edit" :disabled="Boolean(busy)" @click="$emit('edit')"><SvgIcon name="octicon-pencil" :size="14"/></button>
        <button class="agent-composer-icon" type="button" :aria-label="texts.queued_remove" :title="texts.queued_remove" :disabled="Boolean(busy)" @click="$emit('remove')"><SvgIcon name="octicon-x" :size="14"/></button>
      </template>
    </div>
    <div v-if="message.text" class="agent-queued-text">{{ message.text }}</div>
    <div class="agent-queued-foot">
      <span class="agent-queued-mode">{{ message.mode === 'plan' ? texts.mode_plan : texts.mode_build }}</span>
      <span v-for="f in message.attachments ?? []" :key="f.id" class="agent-upload"><SvgIcon name="octicon-paperclip" :size="14"/><span class="gt-ellipsis">{{ f.name }}</span></span>
      <button v-if="!message.held" class="agent-stop-send" type="button" :title="isMac ? texts.stop_send_title_mac : texts.stop_send_title" :disabled="Boolean(busy)" @click="$emit('now')"><SvgIcon name="octicon-square-fill" :size="12"/> {{ texts.stop_send }}</button>
    </div>
    <div v-if="message.held" class="agent-queued-foot">
      <button class="ui small primary button" type="button" :class="{loading: busy === 'send_queued'}" :disabled="Boolean(busy)" @click="$emit('now')">{{ texts.queued_send }}</button>
      <button class="ui small basic button" type="button" :disabled="Boolean(busy)" @click="$emit('edit')">{{ texts.queued_edit }}</button>
      <button class="ui small basic button" type="button" :disabled="Boolean(busy)" @click="$emit('remove')">{{ texts.queued_drop }}</button>
    </div>
    <div v-if="message.held === 'plan'" class="agent-queued-hint">{{ texts.queued_plan_hint.split('%s')[0] }}<strong>{{ texts.approve }}</strong>{{ texts.queued_plan_hint.split('%s')[1] }}</div>
  </div>
</template>

<style scoped>
.agent-queued {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin-bottom: 8px;
  padding: 8px 8px 10px 14px;
  border: 1px solid var(--color-secondary);
  border-radius: 12px;
  background: var(--color-box-body);
}

.agent-queued-head {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--color-text-light-2);
}

.agent-queued-head strong {
  font-weight: var(--font-weight-semibold);
  color: var(--color-text);
}

.agent-queued-text {
  max-height: 9em; /* a long one scrolls, so the chat stays in view */
  padding-right: 6px;
  overflow: auto;
  overflow-wrap: anywhere;
  white-space: pre-wrap;
}

.agent-queued-foot {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  padding-right: 6px;
}

.agent-queued-foot .ui.button {
  margin: 0;
}

.agent-queued-foot .agent-stop-send {
  margin-left: auto;
}

.agent-queued-mode {
  padding: 0 6px;
  border: 1px solid var(--color-secondary-dark-1);
  border-radius: 4px;
  color: var(--color-text-light);
  font-size: 11px;
  line-height: 18px;
}

.agent-queued-hint {
  font-size: 12px;
  color: var(--color-text-light-2);
}

.agent-queued-held {
  border-color: var(--color-yellow);
  background: color-mix(in srgb, var(--color-yellow) 10%, var(--color-body));
}

.agent-queued-held .agent-queued-head {
  padding-top: 2px;
  color: var(--color-text-light);
}

.agent-queued-held .agent-queued-head strong {
  color: var(--color-yellow);
}
</style>
