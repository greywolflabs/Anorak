<script lang="ts" setup>
import {computed} from 'vue';
import {engineLetter, tileClass} from '../features/agents/agent-profiles.ts';
import type {ChatItem, WorkStep} from '../features/agents/chat-model.ts';
import {stepLabel} from '../features/agents/work-step.ts';

// "Asked by sub-agent name" on an approval a sub-agent asked for; the name opens the sub-agent (docs/anorak/design/agents/agents-used.html, scene 4)
const props = defineProps<{
  step: WorkStep, // the sub-agent's, from its call
  texts: Record<string, string>,
  openSub: (seq: number, from: HTMLElement) => void,
  tile?: boolean, // the engine's tile in front, as on the card
}>();

const engine = computed(() => (props.step.item as Extract<ChatItem, {type: 'tool'}>).sub!.engine);
const parts = computed(() => props.texts.approval_asked_by.split('%[1]s'));
</script>

<template>
  <span class="agent-asked-by">
    <span v-if="tile" class="agent-eng tiny" :class="tileClass(engine)" aria-hidden="true">{{ engineLetter(engine) }}</span>
    <span>{{ parts[0] }}<button type="button" class="agent-asked-by-name" @click="openSub(Number(step.key.slice(1)), $event.currentTarget as HTMLElement)">{{ stepLabel(step, texts) }}</button>{{ parts[1] }}</span>
  </span>
</template>
