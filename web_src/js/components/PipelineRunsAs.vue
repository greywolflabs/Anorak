<script setup lang="ts">
type Message = {text: string; warning?: boolean};
defineProps<{
  texts: Record<string, string>; editable: boolean; login?: string;
  runsAs: string; runsAsRaw: boolean; whenNoStarter: string; whenNoStarterRaw: boolean;
  messages: Record<'runs-as' | 'when-no-starter', Message[]>;
}>();
const emit = defineEmits<{set: [name: string, value: string]}>();
</script>

<template>
  <div class="pb-g2">
    <div>
      <label class="pb-lbl" for="pb-f-runs-as">{{ texts.runs_as }}</label>
      <code v-if="runsAsRaw" class="pb-val">{{ texts.in_yaml }}</code>
      <select v-else id="pb-f-runs-as" class="pb-in" :disabled="!editable" :value="runsAs" @change="emit('set', 'runs-as', ($event.target as HTMLSelectElement).value)">
        <option v-if="runsAs !== 'starter'" :value="runsAs">{{ runsAs }}</option>
        <option value="starter">{{ texts.runs_as_starter }}</option>
      </select>
      <div v-for="m in messages['runs-as']" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
    </div>
    <div>
      <label class="pb-lbl" for="pb-f-no-starter">{{ texts.when_no_starter }} <span class="pb-faint">· {{ texts.when_no_starter_hint }}</span></label>
      <code v-if="whenNoStarterRaw" class="pb-val">{{ texts.in_yaml }}</code>
      <select v-else id="pb-f-no-starter" class="pb-in" :disabled="!editable" :value="whenNoStarter" @change="emit('set', 'when-no-starter', ($event.target as HTMLSelectElement).value)">
        <option v-if="login" :value="login">{{ texts.run_as_me.replace('%s', login) }}</option>
        <option v-if="whenNoStarter && whenNoStarter !== login" :value="whenNoStarter">{{ texts.run_as_named.replace('%s', whenNoStarter) }}</option>
        <option value="">{{ texts.fail_the_node }}</option>
      </select>
      <div v-for="m in messages['when-no-starter']" :key="m.text" :class="m.warning ? 'pb-note' : 'pb-err'">{{ m.text }}</div>
    </div>
  </div>
  <div class="pb-note">{{ texts.run_as_note }}</div>
</template>
