<script setup lang="ts">
import {computed, onMounted, ref} from 'vue';
import {GET, POST} from '../modules/fetch.ts';
import {addDelegatedEventListener} from '../utils/dom.ts';
import FleetPromoteDialog from './FleetPromoteDialog.vue';
import {goTo} from './fleetPage.ts';
import type {FleetCheck} from './FleetEditor.utils.ts';

// History's Restore: what putting a version's runners/ back changes, in the Promote dialog, then the restore as a promote
const props = defineProps<{data: {restore_link: string; texts: Record<string, string>}}>();
const t = props.data.texts;
const check = ref<FleetCheck | null>(null);
const version = ref<{commit: string; number: number} | null>(null);
const error = ref(''); // why the dialog couldn't open
const sendError = ref('');
const sending = ref(false);
const busy = ref(false);
const title = computed(() => version.value ? t.restore_title.replace('%d', String(version.value.number)) : '');

// readCheck answers the dialog's check, or null with the reason shown; a restore that started meanwhile reloads to show it
async function readCheck(commit: string): Promise<FleetCheck | null> {
  const resp = await GET(`${props.data.restore_link}?${new URLSearchParams({commit})}`);
  const json = await resp.json();
  if (resp.ok) return json;
  if (resp.status === 409 && json.waiting) {
    goTo(window.location.href);
    return null;
  }
  error.value = json.errorMessage ?? resp.statusText;
  return null;
}

async function open(commit: string, number: number) {
  if (busy.value || check.value) return;
  busy.value = true;
  error.value = '';
  sendError.value = '';
  try {
    version.value = {commit, number};
    check.value = await readCheck(commit);
  } catch (err) {
    error.value = String(err);
  } finally {
    busy.value = false;
  }
}

async function send(p: {note: string; confirm: string[]; reviewers: number[]; teams: number[]}) {
  const c = check.value!;
  sending.value = true;
  sendError.value = '';
  try {
    const resp = await POST(props.data.restore_link, {data: {commit: version.value!.commit, base: c.base, ...p}});
    const json = await resp.json();
    if (resp.ok) {
      goTo(json.redirect);
      return;
    }
    if (resp.status === 409 && json.waiting) {
      goTo(window.location.href);
      return;
    }
    if (resp.status === 409 && json.stale || resp.status === 422 && json.needs) { // production or the machine changed: show it as it is now
      const again = await readCheck(version.value!.commit);
      if (!again) {
        check.value = null;
        return;
      }
      check.value = again;
    }
    sendError.value = resp.status === 409 && json.stale ? t.restore_moved : json.errorMessage ?? resp.statusText;
  } catch (err) {
    sendError.value = String(err);
  } finally {
    sending.value = false;
  }
}

onMounted(() => {
  addDelegatedEventListener(document.body, 'click', '[data-fleet-restore]', (el: HTMLElement) => {
    open(el.getAttribute('data-fleet-restore')!, Number(el.getAttribute('data-fleet-restore-number')));
  });
});
</script>

<template>
  <div>
    <div v-if="error" class="fl-err fl-restore-err" data-testid="fleet-restore-error">{{ error }}</div>
    <FleetPromoteDialog :check="check" :texts="t" :sending="sending" :error="sendError" :title="title" @send="send" @close="check = null"/>
  </div>
</template>
