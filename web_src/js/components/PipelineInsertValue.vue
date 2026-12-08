<script setup lang="ts">
import {onBeforeUnmount, onMounted, ref} from 'vue';

export type InsertableValue = {expr: string; node?: string; output?: string; direct?: boolean};

defineProps<{direct: InsertableValue[]; further: InsertableValue[]; label: string; adds: string}>();
const emit = defineEmits<{pick: [value: InsertableValue]}>();

const open = ref(false);
const close = () => open.value = false;
onMounted(() => document.addEventListener('click', close));
onBeforeUnmount(() => document.removeEventListener('click', close));

function pick(v: InsertableValue) {
  open.value = false;
  emit('pick', v);
}
</script>

<template>
  <span class="pb-menu-wrap">
    <button type="button" class="pb-addl" @click.stop="open = !open">{{ label }}</button>
    <div v-if="open" class="pb-dd pb-dd-values" @click.stop>
      <button v-for="v in direct" :key="v.expr" type="button" class="tw-font-mono" @click="pick(v)">{{ v.expr }}</button>
      <div v-if="further.length" class="pb-dd-h">{{ adds }}</div>
      <button v-for="v in further" :key="v.expr" type="button" class="tw-font-mono" @click="pick(v)">{{ v.expr }}</button>
    </div>
  </span>
</template>
