<script lang="ts" setup>
import {computed} from 'vue';
import SvgIcon from './SvgIcon.vue';
import type {AppItem} from '../features/agents/chat-model.ts';
import {appCardLook, type TaskApp} from '../features/agents/task-preview.ts';

// app is the task's current run, as its data says; driverName names who may open it
const props = defineProps<{item: AppItem, app?: TaskApp, drives: boolean, driverName: string, texts: Record<string, string>}>();
const emit = defineEmits<{open: []}>();

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const look = computed(() => appCardLook(props.item.run, props.item.ended, props.app, props.drives));
const live = computed(() => look.value === 'running' || look.value === 'locked');
// a running card shows the ports it listens on now, an ended one those it started with
const ports = computed(() => (live.value ? props.app!.ports ?? [] : props.item.ports));
const meta = computed(() => [
  ports.value.length ? format(props.texts[ports.value.length === 1 ? 'preview_port' : 'preview_ports'], ports.value.join(', ')) : '',
  props.texts[props.item.source === 'terminal' ? 'app_card_by_terminal' : 'app_card_by_agent'],
].filter(Boolean).join(' · '));
</script>

<template>
  <div class="agent-app-card" :class="{live}">
    <span class="agent-app-card-icon"><SvgIcon name="octicon-globe"/></span>
    <div class="tw-min-w-0">
      <div class="agent-app-card-title">
        {{ texts[live ? 'app_card_running' : look === 'crashed' ? 'app_card_crashed' : 'app_card_stopped'] }}
        <span class="agent-live" :class="{off: !live}" aria-hidden="true"/>
      </div>
      <div class="agent-app-card-meta">{{ meta }} · <relative-time :datetime="item.time" prefix=""/></div>
    </div>
    <button v-if="look === 'running'" class="ui tiny compact primary button" type="button" @click="emit('open')">{{ texts.app_card_open }}</button>
    <span v-else-if="look === 'locked'" class="agent-app-card-meta flex-text-inline"><SvgIcon name="octicon-lock"/>{{ format(texts.app_card_only, driverName) }}</span>
  </div>
</template>

<style scoped>
.agent-app-card { /* the mockup's .ccard, past the avatar as the artifact card is */
  display: grid;
  grid-template-columns: 32px minmax(0, 1fr) auto;
  gap: 10px;
  align-items: center;
  margin-left: 38px;
  padding: 8px 10px;
  border: 1px solid var(--color-secondary);
  border-radius: 8px;
  background: var(--color-box-body);
}

.agent-app-card-icon {
  display: grid;
  place-items: center;
  width: 32px;
  height: 32px;
  border-radius: 7px;
  background: var(--color-box-header);
  color: var(--color-text-light-2);
}

.agent-app-card-title {
  display: flex;
  align-items: center;
  gap: 7px;
  font-weight: var(--font-weight-semibold);
}

.agent-app-card-meta {
  font-size: 12px;
  color: var(--color-text-light-2);
}
</style>
