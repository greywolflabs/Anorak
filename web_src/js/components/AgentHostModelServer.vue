<script lang="ts" setup>
import {shallowRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentModelServerForm from './AgentModelServerForm.vue';
import AgentModelServerRow from './AgentModelServerRow.vue';
import {POST} from '../modules/fetch.ts';
import {confirmModal} from '../features/comp/ConfirmModal.ts';
import type {HostConnections, ModelServerRow} from './AgentConnections.vue';

// the host page's card of its model server for everyone: services/anorak/model_server.go AdminModelServerCard
const props = defineProps<{host: HostConnections, serversUrl: string, texts: Record<string, string>}>();

const host = shallowRef(props.host);
const editing = shallowRef<'add' | 'edit' | null>(null);
const failed = shallowRef(false);

const format = (text: string, ...args: string[]) => args.reduce((t, a, i) => t.replace(`%[${i + 1}]s`, () => a), text);

function onSaved(list: HostConnections[]) {
  editing.value = null;
  host.value = list[0];
}

async function remove(s: ModelServerRow) {
  const confirmed = await confirmModal({
    header: format(props.texts.remove_header, s.name),
    content: format(s.used_by === 1 ? props.texts.admin_remove_body_one : props.texts.admin_remove_body_other, s.name, host.value.name, String(s.used_by)),
    confirmButtonColor: 'red',
  });
  if (!confirmed) return;
  failed.value = false;
  try {
    const resp = await POST(`${props.serversUrl}/delete`);
    if (resp.ok) {
      onSaved((await resp.json()).hosts);
      return;
    }
  } catch {}
  failed.value = true;
}
</script>

<template>
  <div class="agent-host-model-server">
    <template v-for="s in host.model_servers" :key="s.id">
      <AgentModelServerForm v-if="editing === 'edit'" :host="host" :server="s" :servers-url="serversUrl" :texts="texts" @saved="onSaved" @close="editing = null"/>
      <AgentModelServerRow v-else :server="s" place="host" :host-name="host.name" :texts="texts">
        <button class="ui small basic button" type="button" :aria-label="format(texts.edit_label, s.name)" @click="editing = 'edit'">{{ texts.edit }}</button>
        <button class="ui small basic red button" type="button" :aria-label="format(texts.remove_label, s.name)" @click="remove(s)">{{ texts.remove }}</button>
      </AgentModelServerRow>
    </template>
    <template v-if="!host.model_servers.length">
      <AgentModelServerForm v-if="editing === 'add'" :host="host" :server="null" :servers-url="serversUrl" :texts="texts" @saved="onSaved" @close="editing = null"/>
      <button v-else class="ui small basic button" type="button" :disabled="!host.online" @click="editing = 'add'"><SvgIcon name="octicon-plus"/> {{ texts.add }}</button>
    </template>
    <div v-if="failed" class="ui negative message">{{ texts.error_failed }}</div>
    <div class="agent-host-model-server-warning">{{ texts.admin_warning }}</div>
  </div>
</template>

<style scoped>
.agent-host-model-server-warning {
  margin: 10px 0 0;
  padding: 10px 12px;
  border: 1px solid var(--color-info-border);
  border-radius: 4px;
  background: var(--color-info-bg);
}
</style>
