<script setup lang="ts">
import {ref} from 'vue';

const props = defineProps<{items: string[]; add: string; label: string; remove: string; empty?: string; mono?: boolean; disabled?: boolean}>();
const emit = defineEmits<{change: [items: string[]]}>();
const text = ref('');

function commit() {
  const v = text.value.trim();
  text.value = '';
  if (v && !props.items.includes(v)) emit('change', [...props.items, v]);
}
function drop(item: string) {
  emit('change', props.items.filter((i) => i !== item));
}
</script>

<template>
  <div class="fl-in fl-list">
    <span v-for="item in items" :key="item" class="fl-chip" :class="{'fl-mono': mono}">
      {{ item }}<button v-if="!disabled" type="button" :aria-label="remove.replace('%s', () => item)" @click="drop(item)">×</button>
    </span>
    <span v-if="!items.length && empty" class="fl-faint">{{ empty }}</span>
    <input
      v-if="!disabled" v-model="text" class="fl-addin" :class="{'fl-addin-end': !items.length && empty}" :placeholder="add" :aria-label="label"
      @keydown.enter.prevent="commit" @blur="commit"
    >
  </div>
</template>
