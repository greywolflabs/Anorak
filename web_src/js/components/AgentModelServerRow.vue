<script lang="ts" setup>
import SvgIcon from './SvgIcon.vue';
import {engineName} from '../features/agents/agent-profiles.ts';
import type {ModelServerRow} from './AgentConnections.vue';

// where the row shows: the person's own server, the admin's on the person's page, or the admin's on its host page
const props = defineProps<{server: ModelServerRow, place: 'own' | 'admin' | 'host', hostName: string, texts: Record<string, string>}>();

const format = (text: string, ...args: string[]) => args.reduce((t, a, i) => t.replace(`%[${i + 1}]s`, () => a), text);
const iso = (unix: number) => new Date(unix * 1000).toISOString();
const models = (s: ModelServerRow) => format(s.model_count === 1 ? props.texts.models_one : props.texts.models_other, String(s.model_count));
const usedFor = (s: ModelServerRow) => s.usable.length ? format(props.texts.for, s.usable.map(engineName).join(', ')) : props.texts.for_none;
const status = (s: ModelServerRow) => props.texts[`status_${s.status || 'unchecked'}`];
const statusClass = (s: ModelServerRow) => s.status === 'answers' ? 'tw-text-green' : s.status ? 'tw-text-yellow' : 'tw-text-text-light';
const usedBy = (s: ModelServerRow) => format(s.people === 1 ? props.texts.used_by_one : props.texts.used_by_other, String(s.used_by), String(s.people));
</script>

<template>
  <div class="model-server-row flex-text-block tw-flex-wrap" :data-server="server.id">
    <span class="model-server-row-icon" aria-hidden="true">≋</span>
    <div class="model-server-row-info">
      <div>
        <strong>{{ server.name }}</strong>
        <template v-if="place === 'own'">{{ ' ' }}<span class="model-server-badge yours">{{ texts.yours }}</span></template>
        <template v-else-if="place === 'admin'">{{ ' ' }}<span class="model-server-badge">{{ texts.from_admin }}</span></template>
        {{ ' ' }}<span class="tw-font-mono tw-text-12 tw-text-text-light-2">{{ server.url }}</span>
      </div>
      <div class="tw-text-text-light tw-text-12">
        {{ models(server) }} · {{ usedFor(server) }} ·
        <template v-if="server.answered">{{ texts.answered }} <relative-time :datetime="iso(server.answered)" prefix=""/></template>
        <template v-else-if="server.checked">{{ texts.checked }} <relative-time :datetime="iso(server.checked)" prefix=""/></template>
        <template v-else>{{ texts.not_checked }}</template>
        <template v-if="place === 'admin'"> · {{ format(texts.set_up_by_admin, hostName) }}</template>
        <template v-else> · {{ server.key_set ? texts.key_set : texts.key_none }}</template>
        <template v-if="place === 'host'"> · {{ usedBy(server) }}</template>
      </div>
    </div>
    <div class="flex-text-block tw-flex-wrap">
      <span class="model-server-row-state" :class="statusClass(server)"><SvgIcon name="octicon-dot-fill"/> {{ status(server) }}</span>
      <slot/>
    </div>
  </div>
</template>

<style scoped>
.model-server-row {
  padding: 8px 0;
  border-top: 1px solid var(--color-secondary);
}

.model-server-row-icon {
  display: inline-grid;
  place-items: center;
  width: 24px;
  height: 24px;
  flex-shrink: 0;
  border-radius: var(--border-radius);
  font-size: 12px;
  font-weight: var(--font-weight-semibold);
  background: var(--color-model-server-bg);
  color: var(--color-model-server-text);
}

.model-server-row-info {
  flex: 1 1 12em; /* the basis makes the state and buttons wrap instead of squeezing the name */
  min-width: 0;
  overflow-wrap: anywhere;
}

.model-server-row-state {
  white-space: nowrap;
}

.model-server-badge {
  display: inline-block;
  padding: 0 6px;
  border: 1px solid var(--color-secondary);
  border-radius: 4px;
  color: var(--color-text-light);
  font-size: 12px;
  font-weight: var(--font-weight-medium);
  line-height: 18px;
}

.model-server-badge.yours {
  padding: 1px 6px;
  border: 0;
  background: var(--color-primary-alpha-20);
  color: var(--color-model-server-text);
}
</style>
