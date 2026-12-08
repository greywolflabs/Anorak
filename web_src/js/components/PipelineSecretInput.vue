<script setup lang="ts">
import {computed, ref, useId} from 'vue';
import type {SecretName} from './PipelineNodeEditor.utils.ts';

// a secret name field that suggests the given names; its attributes and listeners go to the input, and a pick reaches
// them as typing it would
defineOptions({inheritAttrs: false});
const props = defineProps<{names: SecretName[]}>();
const id = useId();
const input = ref<HTMLInputElement | null>(null);
const open = ref(false);
const query = ref('');
const active = ref(-1);
const shown = computed(() => {
  const q = query.value.trim().toUpperCase();
  return props.names.filter((n) => n.name.toUpperCase().includes(q)).slice(0, 8);
});
const listed = computed(() => open.value && shown.value.length > 0);

function show() {
  query.value = input.value!.value;
  active.value = -1;
  open.value = true;
}
function pick(n: SecretName) {
  const el = input.value!;
  el.value = n.name;
  el.dispatchEvent(new Event('input', {bubbles: true}));
  el.dispatchEvent(new Event('change', {bubbles: true}));
  open.value = false;
}
function onKeydown(e: KeyboardEvent) {
  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault();
    if (!listed.value) {
      show();
      return;
    }
    const n = shown.value.length;
    if (e.key === 'ArrowDown') active.value = (active.value + 1) % n;
    else active.value = active.value <= 0 ? n - 1 : active.value - 1;
  } else if (e.key === 'Enter' && listed.value && active.value >= 0) {
    e.preventDefault();
    pick(shown.value[active.value]);
  } else if (e.key === 'Escape' && listed.value) {
    e.preventDefault(); // closes the list, not the dialog around it
    e.stopPropagation();
    open.value = false;
  }
}
</script>

<template>
  <div class="pb-combo">
    <input
      ref="input" v-bind="$attrs" role="combobox" autocomplete="off" aria-autocomplete="list" :aria-expanded="listed" :aria-controls="`${id}-list`"
      :aria-activedescendant="listed && active >= 0 ? `${id}-${active}` : undefined" @focus="show" @input="show" @keydown="onKeydown" @blur="open = false"
    >
    <div v-if="listed" :id="`${id}-list`" class="pb-combo-opts" role="listbox">
      <div
        v-for="(n, i) in shown" :id="`${id}-${i}`" :key="n.name" role="option" :aria-selected="i === active" :class="{on: i === active}"
        @mousedown.prevent="pick(n)" @mousemove="active = i"
      >
        <span class="tw-truncate">{{ n.name }}</span><small>{{ n.from }}</small>
      </div>
    </div>
  </div>
</template>
