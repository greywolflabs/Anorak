<script lang="ts" setup>
import {computed} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {gapLines, splitRows, type DiffGap, type DiffRow} from '../features/agents/diff-view.ts';

// One changed file's rows in the task's Changes card, one column or side by side; the HTML is the server's, escaped
// and coloured as Gitea's own diff page renders it.
const props = defineProps<{rows: DiffRow[], split: boolean, wrap: boolean, texts: Record<string, string>}>();
const emit = defineEmits<{'expand': [index: number, direction: 'up' | 'down' | 'single']}>();

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const hidden = (g: DiffGap) => {
  const n = gapLines(g);
  return n === 1 ? props.texts.git_hidden_line : format(props.texts.git_hidden_lines, n);
};
type Side = {row: DiffRow, num?: number} | null;
type Line = {hunk: DiffRow, index: number} | {row: DiffRow} | {sides: [Side, Side]};
const lines = computed((): Line[] => (props.split ?
  splitRows(props.rows).map((p) => (p.hunk ? {hunk: p.hunk, index: props.rows.indexOf(p.hunk)} : {
    sides: [p.left ? {row: p.left, num: p.left.old} : null, p.right ? {row: p.right, num: p.right.new} : null],
  })) :
  props.rows.map((row, index) => (row.kind === 'hunk' ? {hunk: row, index} : {row}))));
const sign = (kind: string) => (kind === 'add' ? '+' : kind === 'del' ? '−' : '');
</script>

<template>
  <div class="agent-patch tw-font-mono" :class="{wrap, split}">
    <template v-for="(line, i) in lines" :key="i">
      <div v-if="'hunk' in line" class="agent-patch-hunk">
        <template v-if="line.hunk.gap">
          <button v-if="line.hunk.gap.expand === 'up' || line.hunk.gap.expand === 'updown'" type="button" class="agent-patch-more" :aria-label="texts.git_show_above" :title="texts.git_show_above" @click="emit('expand', line.index, 'up')">
            <SvgIcon name="octicon-fold-up" :size="14"/>
          </button>
          <button v-if="line.hunk.gap.expand === 'down' || line.hunk.gap.expand === 'updown'" type="button" class="agent-patch-more" :aria-label="texts.git_show_below" :title="texts.git_show_below" @click="emit('expand', line.index, 'down')">
            <SvgIcon name="octicon-fold-down" :size="14"/>
          </button>
          <button v-if="line.hunk.gap.expand === 'single'" type="button" class="agent-patch-more" :aria-label="texts.git_show_hidden" :title="texts.git_show_hidden" @click="emit('expand', line.index, 'single')">
            <SvgIcon name="octicon-unfold" :size="14"/>
          </button>
          <span class="agent-patch-hidden">{{ hidden(line.hunk.gap) }}</span>
        </template>
        <span class="tw-truncate">{{ line.hunk.html }}</span>
      </div>
      <template v-else-if="'row' in line">
        <span class="agent-patch-num" :class="`agent-patch-${line.row.kind}`">{{ line.row.old }}</span>
        <span class="agent-patch-num" :class="`agent-patch-${line.row.kind}`">{{ line.row.new }}</span>
        <span class="agent-patch-sign" :class="`agent-patch-${line.row.kind}`">{{ sign(line.row.kind) }}</span>
        <!-- eslint-disable-next-line vue/no-v-html -- escaped and coloured by the server's diff renderer -->
        <span class="agent-patch-code" :class="`agent-patch-${line.row.kind}`" v-html="line.row.html"/>
      </template>
      <template v-else>
        <template v-for="(side, s) in line.sides" :key="s">
          <template v-if="side">
            <span class="agent-patch-num" :class="`agent-patch-${side.row.kind}`">{{ side.num }}</span>
            <span class="agent-patch-sign" :class="`agent-patch-${side.row.kind}`">{{ sign(side.row.kind) }}</span>
            <!-- eslint-disable-next-line vue/no-v-html -- escaped and coloured by the server's diff renderer -->
            <span class="agent-patch-code" :class="[`agent-patch-${side.row.kind}`, {'agent-patch-left': !s}]" v-html="side.row.html"/>
          </template>
          <span v-else class="agent-patch-empty" :class="{'agent-patch-left': !s}"/>
        </template>
      </template>
    </template>
  </div>
</template>

<style scoped>
.agent-patch { /* one grid for the whole file, so every row's columns line up */
  display: grid;
  grid-template-columns: max-content max-content max-content minmax(max-content, 1fr);
  width: max-content;
  min-width: 100%;
  font-size: 12px;
  line-height: 1.55;
}

.agent-patch.wrap,
.agent-patch.split {
  width: 100%;
}

.agent-patch.wrap {
  grid-template-columns: max-content max-content max-content minmax(0, 1fr);
}

.agent-patch.split { /* side by side always wraps, so both halves stay in view */
  grid-template-columns: max-content max-content minmax(0, 1fr) max-content max-content minmax(0, 1fr);
}

.agent-patch > span {
  padding: 0 4px;
  white-space: pre;
}

.agent-patch.wrap > .agent-patch-code,
.agent-patch.split > .agent-patch-code {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.agent-patch-num,
.agent-patch-sign {
  color: var(--color-text-light-2);
  text-align: right;
  user-select: none;
}

.agent-patch-num {
  min-width: 4ch;
}

.agent-patch-left,
.agent-patch.split > .agent-patch-empty.agent-patch-left {
  border-right: 1px solid var(--color-secondary);
}

.agent-patch.split > .agent-patch-empty {
  grid-column: span 3;
  background: var(--color-secondary-alpha-20);
}

.agent-patch-hunk {
  grid-column: 1 / -1;
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  padding: 0 4px;
  background: var(--color-secondary-alpha-30);
  color: var(--color-text-light);
}

.agent-patch-hidden {
  flex: none;
  color: var(--color-primary);
}

.agent-patch-more {
  display: inline-flex;
  padding: 0 2px;
  border: 0;
  border-radius: var(--border-radius);
  background: none;
  color: var(--color-primary);
  cursor: pointer;
}

.agent-patch-more:hover {
  background: var(--color-hover);
}

.agent-patch-add {
  background: var(--color-diff-added-row-bg);
}

.agent-patch-del {
  background: var(--color-diff-removed-row-bg);
}

.agent-patch-sign.agent-patch-add {
  color: var(--color-green);
}

.agent-patch-sign.agent-patch-del {
  color: var(--color-red);
}
</style>
