<script lang="ts" setup>
import {onBeforeUnmount, onMounted, shallowRef, useTemplateRef} from 'vue';

// A text cut to its first three lines, with a button that shows the rest in place when there is more, or, without less,
// one that is always there and opens the text elsewhere.
defineProps<{text: string, open: boolean, label: string, more: string, less?: string}>(); // label: what the button is about
const emit = defineEmits<{open: [open: boolean], elsewhere: [from: HTMLElement]}>();

const cut = shallowRef(false);
const body = useTemplateRef('body');
const measured = new ResizeObserver(() => { cut.value = body.value!.scrollHeight > body.value!.clientHeight + 1 }); // also once a folded row opens
onMounted(() => measured.observe(body.value!));
onBeforeUnmount(() => measured.disconnect());
</script>

<template>
  <div class="agent-clamp">
    <!-- only the browser scrolls the cut text, to a match of its find, which then shows -->
    <div ref="body" class="agent-clamp-text" :class="{cut: !open}" @scroll="emit('open', true)">{{ text }}</div>
    <button v-if="!less" type="button" class="agent-clamp-more" :class="{over: cut && !open}" :aria-label="`${more}: ${label}`" @click="emit('elsewhere', $event.currentTarget as HTMLElement)">
      <template v-if="cut && !open"><span aria-hidden="true">… </span></template><span class="agent-sub-link">{{ more }}</span>
    </button>
    <button v-else-if="open || cut" type="button" class="agent-clamp-more" :class="{over: !open}" :aria-expanded="open" :aria-label="`${open ? less : more}: ${label}`" @click="emit('open', !open)">
      <template v-if="!open"><span aria-hidden="true">… </span></template><span class="agent-sub-link">{{ open ? less : more }}</span>
    </button>
  </div>
</template>

<style scoped>
.agent-clamp {
  position: relative;
}

.agent-clamp-text {
  line-height: 1.45;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.agent-clamp-text.cut {
  max-height: calc(3 * 1.45em);
  overflow: hidden;
}

.agent-clamp-more {
  padding: 0;
  border: 0;
  background: none;
  color: inherit;
  font: inherit;
  line-height: 1.45;
  cursor: pointer;
}

.agent-clamp-more.over { /* at the end of the third line, over the text it cuts */
  position: absolute;
  right: 0;
  bottom: 0;
  background: var(--color-box-body);
  box-shadow: -8px 0 8px var(--color-box-body);
}

.agent-clamp-more:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 1px;
}
</style>
