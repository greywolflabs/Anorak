<script lang="ts" setup>
import {computed} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {engineName} from '../features/agents/agent-profiles.ts';
import {ownHostPieces, ownHostSteps, type OwnHost, type OwnHostError} from '../features/agents/own-host.ts';

const props = defineProps<{
  ownHost: OwnHost,
  error: OwnHostError | null,
  pending: string, // the engine whose sign-in opens once the host is ready, '' for none
  busy: boolean,
  adminUrl: string, // '' for anyone but a site admin
  texts: Record<string, string>,
}>();
const emit = defineEmits<{(e: 'sign-in', engine: string): void, (e: 'start'): void}>();

const steps = computed(() => ownHostSteps(props.ownHost.state));
const preparing = computed(() => steps.value.length > 0);
// code: the text's first argument is the command that shows why, its second the admin page's link; else the link
const message = computed<{kind: 'warn' | 'err' | 'note', text: string, code?: boolean} | null>(() => {
  if (props.error) return {kind: props.error.error === 'no_slot' ? 'warn' : 'err', text: props.error.message};
  switch (props.ownHost.state) {
    case 'failed': return {kind: 'err', text: props.texts.failed, code: true};
    case 'unknown': return {kind: 'note', text: props.texts.unknown, code: true};
    case 'stopped': return {kind: 'note', text: props.texts.stopped};
    case 'removing': return {kind: 'note', text: props.texts.removing};
    case 'upgrading': return {kind: 'note', text: props.texts.upgrading};
  }
  return null;
});
const pieces = computed(() => message.value ? ownHostPieces(message.value.text) : []);
const canSignIn = computed(() => props.ownHost.state === 'none' && !props.busy);
</script>

<template>
  <div class="own-host" :data-state="ownHost.state">
    <div class="own-host-head flex-text-block">
      <SvgIcon name="octicon-server"/>
      <strong>{{ texts.title }}</strong>
      <span v-if="preparing" class="ui small basic label">{{ texts.getting_ready }}</span>
      <span v-else-if="ownHost.state === 'failed'" class="ui small basic label tw-text-red">{{ texts.didnt_start }}</span>
    </div>
    <template v-if="preparing">
      <ul class="own-host-steps">
        <li v-for="step in steps" :key="step.key" :data-step="step.key" :data-status="step.status">
          <span class="own-host-dot" :class="`own-host-${step.status}`"><SvgIcon v-if="step.status === 'done'" name="octicon-check" :size="12"/></span>
          <div :class="{'tw-text-text-light-2': step.status === 'todo'}">
            {{ texts[`step_${step.key}`] }}
            <div v-if="step.key !== 'connecting' && step.status === 'now'" class="tw-text-12 tw-text-text-light-2">{{ texts[`step_${step.key}_time`] }}</div>
          </div>
        </li>
      </ul>
      <div v-if="pending" class="tw-text-12 tw-text-text-light-2">{{ texts.opens_here.replace('%[1]s', engineName(pending)) }}</div>
    </template>
    <template v-else>
      <div v-if="ownHost.state === 'none' && !error">{{ texts.desc }}</div>
      <div v-if="message" class="own-host-msg" :class="`own-host-${message.kind}`" role="status">
        <SvgIcon v-if="message.kind === 'warn'" class="tw-shrink-0 tw-mt-0.5 tw-text-yellow" name="octicon-alert"/>
        <SvgIcon v-else-if="message.kind === 'err'" class="tw-shrink-0 tw-mt-0.5 tw-text-red" name="octicon-x"/>
        <div>
          <template v-for="(p, i) in pieces" :key="i">
            <code v-if="p.arg === 1 && message!.code">{{ texts.journalctl }}</code>
            <a v-else-if="p.arg && adminUrl" :href="adminUrl">{{ texts.admin_link }}</a>
            <template v-else>{{ p.text }}</template>
          </template>
        </div>
      </div>
      <div v-if="ownHost.state === 'none'" class="own-host-btns">
        <button class="ui small primary button" type="button" :disabled="!canSignIn" @click="emit('sign-in', 'claude')">{{ texts.sign_in_claude }}</button>
        <button class="ui small primary button" type="button" :disabled="!canSignIn" @click="emit('sign-in', 'codex')">{{ texts.sign_in_codex }}</button>
      </div>
      <div v-else-if="ownHost.state === 'failed' || ownHost.state === 'stopped'" class="own-host-btns">
        <button class="ui small basic button" type="button" :disabled="busy" @click="emit('start')">{{ ownHost.state === 'failed' ? texts.try_again : texts.start_now }}</button>
      </div>
      <div v-if="ownHost.state === 'none' && !error" class="tw-text-12 tw-text-text-light-2">{{ texts.first_time }}</div>
    </template>
  </div>
</template>

<style scoped>
.own-host {
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  padding: 10px 12px;
  margin-bottom: 12px;
}

.own-host-head {
  margin-bottom: 6px;
}

.own-host-btns {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin: 8px 0 4px;
}

.own-host-btns .button {
  margin: 0;
}

.own-host-steps {
  list-style: none;
  margin: 8px 0;
  padding: 0;
}

.own-host-steps li {
  display: flex;
  gap: 10px;
  align-items: flex-start;
  padding: 5px 0;
}

.own-host-dot {
  width: 16px;
  height: 16px;
  flex: none;
  margin-top: 2px;
  border-radius: 50%;
  display: grid;
  place-items: center;
}

.own-host-done {
  background: var(--color-green);
  color: var(--color-body);
}

.own-host-now {
  border: 2px solid var(--color-primary);
  border-top-color: transparent;
  animation: own-host-spin 1s linear infinite;
}

.own-host-todo {
  border: 2px solid var(--color-secondary);
}

@keyframes own-host-spin {
  to {
    transform: rotate(360deg);
  }
}

@media (prefers-reduced-motion: reduce) {
  .own-host-now {
    animation: none;
  }
}

.own-host-msg {
  display: flex;
  gap: 10px;
  margin: 8px 0;
  padding: 10px 12px;
  border-radius: var(--border-radius);
}

.own-host-warn {
  background: color-mix(in srgb, var(--color-yellow) 13%, transparent);
  border: 1px solid color-mix(in srgb, var(--color-yellow) 40%, transparent);
}

.own-host-err {
  background: color-mix(in srgb, var(--color-red) 13%, transparent);
  border: 1px solid color-mix(in srgb, var(--color-red) 40%, transparent);
}

.own-host-note {
  padding: 0;
  color: var(--color-text-light);
}
</style>
