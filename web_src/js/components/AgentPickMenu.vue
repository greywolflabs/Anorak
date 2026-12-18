<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, shallowRef, useId, useTemplateRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {matches, type PickGroup} from '../features/agents/model-choices.ts';
import {engineLetter, tileClass} from '../features/agents/agent-profiles.ts';

export type {PickGroup};

// a picker of listed values only, in groups, that typing filters, as RepoBranchTagSelector.vue's menu; a model server's
// group carries its badge, and its models stay greyed out with noAnswer while it doesn't answer
const props = defineProps<{
  groups: PickGroup[], value: string, label: string, filterPlaceholder: string, noneText: string, disabled?: boolean, buttonClass?: string, downward?: boolean,
  showHint?: boolean, noAnswer?: string, checkedText?: string,
}>();
const pillClass = 'agent-pick-pill tw-inline-flex tw-items-center tw-gap-1 tw-max-w-[14rem] tw-px-[10px] tw-text-13 tw-text-text tw-bg-transparent tw-border tw-border-solid tw-border-secondary tw-rounded-full tw-cursor-pointer disabled:tw-opacity-[var(--opacity-disabled)] disabled:tw-cursor-default';
const emit = defineEmits<{pick: [value: string]}>();

const id = useId();
const open = shallowRef(false);
const filter = shallowRef('');
const active = shallowRef(-1);
const root = useTemplateRef<HTMLElement>('root');
const button = useTemplateRef<HTMLButtonElement>('button');
const filterInput = useTemplateRef<HTMLInputElement>('filterInput');
const list = useTemplateRef<HTMLElement>('list');

const shown = computed(() => {
  let index = 0;
  return props.groups
    .map((g) => ({...g, options: g.options.filter((o) => matches(o, filter.value)).map((o) => ({...o, index: o.disabled ? -1 : index++}))}))
    .filter((g) => g.options.length);
});
const flat = computed(() => shown.value.flatMap((g) => g.options).filter((o) => o.index >= 0));
const iso = (unix: number) => new Date(unix * 1000).toISOString();
const servers = computed(() => props.groups.some((g) => g.badge)); // model servers' groups, which the mockup draws taller
const current = computed(() => props.groups.flatMap((g) => g.options).find((o) => o.value === props.value));
watch(filter, () => { active.value = flat.value.length ? 0 : -1 });
watch(() => props.disabled, (disabled) => { if (disabled) open.value = false });

async function toggle(show = !open.value) {
  if (show && props.disabled) return;
  if (!show) return close();
  open.value = true;
  filter.value = '';
  await nextTick();
  active.value = flat.value.findIndex((o) => o.value === props.value);
  filterInput.value!.focus();
  await nextTick();
  list.value?.querySelector('.item.active')?.scrollIntoView({block: 'nearest'});
}

function close() {
  open.value = false;
  button.value?.focus();
}

function pick(value: string) {
  close();
  if (value !== props.value) emit('pick', value);
}

async function keydown(e: KeyboardEvent) {
  if (e.isComposing) return;
  const n = flat.value.length;
  if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && n) {
    e.preventDefault();
    const down = e.key === 'ArrowDown';
    active.value = active.value < 0 ? (down ? 0 : n - 1) : (active.value + (down ? 1 : n - 1)) % n;
    await nextTick();
    list.value?.querySelector('.item.active')?.scrollIntoView({block: 'nearest'});
  } else if (e.key === 'Enter') {
    e.preventDefault();
    const o = flat.value[active.value];
    if (o) pick(o.value);
  } else if (e.key === 'Escape') {
    e.preventDefault();
    close();
  }
}

function focusout(e: FocusEvent) {
  if (open.value && !root.value!.contains(e.relatedTarget as Node | null)) open.value = false;
}

const onBodyClick = (e: MouseEvent) => {
  if (open.value && !root.value!.contains(e.target as Node)) open.value = false;
};
onMounted(() => document.body.addEventListener('click', onBodyClick));
onBeforeUnmount(() => document.body.removeEventListener('click', onBodyClick));
</script>

<template>
  <div ref="root" class="ui dropdown custom" :class="{upward: !downward, active: open}" @focusout="focusout">
    <span :id="`${id}-label`" class="tw-sr-only">{{ label }}</span>
    <button
      ref="button" type="button" :aria-labelledby="`${id}-label ${id}-value`" :title="label" aria-haspopup="listbox" :aria-expanded="open" :disabled="disabled"
      :class="buttonClass ?? pillClass"
      @mousedown.prevent @click="toggle()" @keydown.down.prevent="toggle(true)"
    >
      <span v-if="showHint" class="tw-flex tw-items-center tw-gap-2 tw-min-w-0">
        <span v-if="current?.tile" class="agent-eng" :class="tileClass(current.tile, current.onServer)" aria-hidden="true">{{ engineLetter(current.tile) }}</span>
        <span :id="`${id}-value`" class="gt-ellipsis">{{ current?.label ?? value }}</span>
        <small v-if="current?.hint" class="tw-text-[12.5px] tw-text-text-light-3 tw-whitespace-nowrap">{{ current.hint }}</small>
      </span>
      <template v-else>
        <span v-if="current?.tile" class="agent-eng small" :class="tileClass(current.tile, current.onServer)" aria-hidden="true">{{ engineLetter(current.tile) }}</span>
        <span :id="`${id}-value`" class="gt-ellipsis">{{ current?.label ?? value }}</span>
        <small v-if="current?.server" class="tw-ml-2 tw-mr-auto tw-text-12 tw-text-text-light-3 tw-whitespace-nowrap">{{ current.server }}</small>
      </template>
      <SvgIcon name="octicon-triangle-down" :size="14"/>
    </button>
    <div v-if="open" class="menu transition visible tw-min-w-[16rem]">
      <div class="ui icon search input">
        <i class="icon"><SvgIcon name="octicon-filter" :size="16"/></i>
        <input
          ref="filterInput" v-model="filter" role="combobox" autocomplete="off" aria-autocomplete="list" aria-expanded="true" :aria-controls="`${id}-list`"
          :aria-activedescendant="active >= 0 ? `${id}-option-${active}` : undefined" :placeholder="filterPlaceholder" :aria-label="filterPlaceholder" @keydown="keydown"
        >
      </div>
      <div :id="`${id}-list`" ref="list" class="scrolling menu" :class="servers ? 'agent-pick-servers tw-max-h-[36rem]' : 'tw-max-h-[18rem]'" role="listbox" :aria-label="label" @mousedown.prevent>
        <div v-for="(g, i) in shown" :key="g.source ? `${g.source}:${g.label}` : g.label" class="scrolling menu tw-max-h-none tw-overflow-visible tw-border-0" role="group" :aria-labelledby="`${id}-group-${i}`">
          <div v-if="i > 0 && g.badge" class="divider tw-my-1"/>
          <div :id="`${id}-group-${i}`" class="header" :class="{'tw-flex tw-items-center tw-gap-[6px]': g.badge}">
            {{ g.label }}<span v-if="g.badge" class="agent-pick-badge" :class="g.source">{{ g.badge }}</span>
          </div>
          <div
            v-for="o in g.options" :id="o.index >= 0 ? `${id}-option-${o.index}` : undefined" :key="o.value" class="item" role="option" :aria-selected="o.value === value"
            :aria-disabled="o.disabled || undefined"
            :class="{selected: o.value === value, active: o.index >= 0 && o.index === active, disabled: o.disabled, 'tw-text-text-light': o.unlisted, 'tw-flex tw-items-center tw-gap-2': o.tile || o.hint || g.badge}"
            @click="o.disabled || pick(o.value)"
          >
            <span v-if="o.tile" class="agent-eng" :class="tileClass(o.tile, o.onServer)" aria-hidden="true">{{ engineLetter(o.tile) }}</span>
            <span class="gt-ellipsis">{{ o.label }}</span>
            <small v-if="o.hint" class="tw-ml-auto tw-pl-2 tw-text-12 tw-text-text-light-3 tw-whitespace-nowrap">{{ o.hint }}</small>
            <span v-else-if="g.badge && o.value === value" class="tw-ml-auto tw-text-12 tw-text-text-light-3" aria-hidden="true">✓</span>
          </div>
          <div v-if="g.checked !== undefined && noAnswer" class="agent-pick-note">
            {{ noAnswer }}<template v-if="g.checked"> · {{ checkedText }} <relative-time :datetime="iso(g.checked)" prefix=""/></template>
          </div>
        </div>
        <div v-if="!shown.length" class="message">{{ noneText }}</div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.agent-pick-pill {
  height: 28px;
}

.ui.dropdown .menu .header .agent-pick-badge {
  display: inline-block;
  border-radius: 4px;
  padding: 1px 6px;
  font-size: 12px;
  font-weight: var(--font-weight-medium);
  line-height: 18px;
  text-transform: none;
  letter-spacing: 0;
  color: var(--color-model-server-text);
  background: var(--color-primary-alpha-20);
}

.ui.dropdown .menu .header .agent-pick-badge.admin {
  color: var(--color-text-light);
  background: none;
  border: 1px solid var(--color-secondary);
}

.ui.dropdown .menu .item.disabled {
  color: var(--color-text-light-3);
  opacity: 1;
  cursor: default;
}

.ui.dropdown .menu .agent-pick-servers .header {
  margin: 0;
  padding: 7px 12px 3px;
  font-size: 11.5px;
  font-weight: var(--font-weight-semibold);
  letter-spacing: 0.03em;
  text-transform: uppercase;
  color: var(--color-text-light-2);
}

.ui.dropdown .menu .agent-pick-servers .item {
  padding: 6px 12px 6px 22px !important; /* over Fomantic's own !important */
}

.agent-pick-note {
  padding: 0 12px 6px 22px;
  font-size: 12px;
  color: var(--color-text-light-3);
}

@media (pointer: coarse) {
  .agent-pick-pill {
    height: 32px; /* to tap */
  }
}
</style>
