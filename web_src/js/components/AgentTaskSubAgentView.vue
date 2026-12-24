<script lang="ts" setup>
import {computed, onBeforeUnmount, onMounted, reactive, shallowRef, useTemplateRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import type {SvgName} from '../svg.ts';
import AgentTaskSteps from './AgentTaskSteps.vue';
import {GET} from '../modules/fetch.ts';
import {copyToClipboardWithFeedback} from '../modules/clipboard.ts';
import {engineLetter, engineName, tileClass} from '../features/agents/agent-profiles.ts';
import {stepCount, type ChatItem, type WorkStep} from '../features/agents/chat-model.ts';
import type {EngineChoices} from '../features/agents/model-choices.ts';
import {facts, story, storyName, type SubAgentDetail} from '../features/agents/sub-agent-view.ts';
import {stepStatus} from '../features/agents/work-step.ts';

// One sub-agent beside the chat, or full screen without the room: what it was asked, did and answered, live and
// read-only.
const props = defineProps<{
  seq: number,
  step: WorkStep | undefined, // its call in the chat, none until the history is in
  history: 'loading' | 'in' | 'failed',
  taskUrl: string, head: number, // the newest seq the page holds, so the answer carries no events of its own
  choices: EngineChoices[], texts: Record<string, string>, repo: string,
  checks: Map<string, {label: string, state: string, icon: SvgName, color: string}>,
  memoryUrl: (item: Extract<ChatItem, {type: 'tool'}>) => string,
  nameOf: (seq: number) => string,
  openSub: (seq: number) => void,
  showInChat: (seq: number) => Promise<boolean>, // false when the chat can't show it
}>();
const emit = defineEmits<{close: [], missing: [seq: number]}>();

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));

const detail = shallowRef<SubAgentDetail | null>(null);
const failed = shallowRef(false);
const status = computed(() => (props.step ? stepStatus(props.step) : ''));
let reads = 0;
let readAt = ''; // the status when the server was last asked
async function read() {
  const run = ++reads, seq = props.seq; // a newer read wins over one still loading
  readAt = status.value;
  failed.value = false;
  try {
    const resp = await GET(`${props.taskUrl}/sub-agents/${seq}?after=${props.head}`);
    if (run !== reads) return;
    if (resp.status === 404) emit('missing', seq);
    else if (!resp.ok) failed.value = true;
    else {
      const answer: SubAgentDetail = await resp.json();
      if (run === reads) detail.value = answer;
    }
  } catch {
    if (run === reads) failed.value = true;
  }
}

const pageSteps = 200;
const limit = shallowRef(pageSteps);
const opened = reactive(new Set<string>()); // its own, so unfolding a step here leaves the chat as it is
const setOpen = (key: string, open: boolean) => { opened[open ? 'add' : 'delete'](key) };
const cantShow = shallowRef(false);
watch(() => props.seq, () => {
  detail.value = null;
  limit.value = pageSteps;
  opened.clear();
  cantShow.value = false;
  read();
}, {immediate: true});
watch([status, detail], () => { // it ended since the server was asked, or its result came late
  if (detail.value && status.value !== readAt && status.value !== detail.value.sub_agent.status) read();
});

const shown = computed(() => story(props.step, detail.value));
const running = computed(() => shown.value?.status === 'running');
const now = shallowRef(Date.now());
let clock: ReturnType<typeof setInterval> | null = null;
watch(running, (on) => {
  if (clock) clearInterval(clock);
  now.value = Date.now();
  clock = on ? setInterval(() => { now.value = Date.now() }, 1000) : null;
}, {immediate: true});
onBeforeUnmount(() => {
  reads++;
  if (clock) clearInterval(clock);
});

const starterName = computed(() => (detail.value?.sub_agent.parent_seq ? props.nameOf(detail.value.sub_agent.parent_seq) : ''));
const lines = computed(() => facts(props.step, detail.value, props.texts, props.choices, now.value, starterName.value));
const dot = computed(() => ({running: 'running', ok: 'ok', error: 'failed', denied: 'failed'}[shown.value?.status ?? ''] ?? 'none'));
const steps = computed(() => props.step?.steps ?? []);
const count = computed(() => (props.step ? stepCount(props.step) : 0));
const did = computed(() => [props.texts.agents_what_did, count.value ? format(props.texts[count.value === 1 ? 'agents_steps' : 'agents_steps_n'], count.value) : ''].filter(Boolean).join(' · '));

async function toChat() {
  cantShow.value = false;
  const seq = props.seq;
  if (!await props.showInChat(seq) && seq === props.seq) cantShow.value = true;
}

const title = useTemplateRef<HTMLElement>('title');
const focus = () => title.value!.focus({preventScroll: true});
defineExpose({focus});
onMounted(focus);
</script>

<template>
  <section class="agent-sub-view" :aria-label="storyName(shown, texts)">
    <div class="agent-sub-view-top">
      <span v-if="shown" class="agent-eng" :class="tileClass(shown.engine)" aria-hidden="true">{{ engineLetter(shown.engine) }}<i :class="dot"/></span>
      <h3 ref="title" class="agent-sub-view-name" tabindex="-1">{{ storyName(shown, texts) }}</h3>
      <span class="tw-flex-1"/>
      <button type="button" class="agent-sub-view-chat" @click="toChat">{{ texts.agents_show_in_chat }}</button>
      <button type="button" class="btn interact-bg tw-p-1" :aria-label="texts.agents_close_sub" :title="texts.agents_close_sub" @click="emit('close')">
        <SvgIcon name="octicon-x" :size="16"/>
      </button>
    </div>
    <div v-if="cantShow" class="agent-sub-view-note" role="status">{{ texts.agents_not_in_chat }}</div>
    <div v-if="failed" class="agent-sub-view-note" role="status">
      {{ texts.agents_view_failed }} · <button type="button" class="agent-sub-link" @click="read">{{ texts.agents_try_again }}</button>
    </div>
    <div v-if="lines.length" class="agent-sub-view-facts">
      <template v-for="f in lines" :key="f.key">
        <button v-if="f.opens" type="button" class="agent-sub-view-fact" @click="openSub(f.opens)">{{ f.text }}</button>
        <span v-else class="agent-sub-view-fact" :title="f.tip">
          <SvgIcon v-if="f.icon" :name="f.icon" :class="f.color" :size="12"/><span class="agent-sub-view-fact-text">{{ f.text }}</span>
        </span>
      </template>
    </div>

    <div v-if="!shown" class="agent-sub-view-note">{{ failed ? '' : texts.git_loading }}</div>
    <div v-else class="agent-sub-view-body">
      <div class="agent-sub-view-col">
        <div class="agent-sub-view-label">
          {{ texts.agents_what_asked }}
          <button
            v-if="shown.askedState === 'given' && shown.asked" type="button" class="btn interact-bg agent-sub-view-copy" :aria-label="texts.agents_copy_asked" :title="texts.agents_copy_asked"
            @click="copyToClipboardWithFeedback($event.currentTarget as HTMLElement, shown.asked)"
          >
            <SvgIcon name="octicon-copy" :size="12"/>
          </button>
        </div>
        <div v-if="shown.askedState === 'given'" class="agent-sub-text agent-sub-view-asked">{{ shown.asked }}</div>
        <div v-else class="agent-sub-view-faint">{{ shown.askedState === 'omitted' ? texts.agents_left_out : format(texts.agents_asked_unknown, engineName(shown.engine)) }}</div>

        <template v-if="shown.status !== 'denied'">
          <div class="agent-sub-view-label agent-sub-view-answered">{{ texts.agents_what_answered }}</div>
          <div v-if="running" class="agent-sub-view-faint">{{ texts.agents_still_working }}</div>
          <div v-else-if="shown.status === 'unanswered'" class="agent-sub-view-faint">{{ texts.agents_never_answered }}</div>
          <div v-else-if="shown.status === 'launched'" class="agent-sub-view-faint">{{ texts.agents_not_followed }}</div>
          <div v-else-if="shown.answerLeftOut" class="agent-sub-view-faint">{{ texts.agents_left_out }}</div>
          <div v-else-if="!shown.answer" class="agent-sub-view-faint">{{ texts.agents_empty_answer }}</div>
          <!-- eslint-disable-next-line vue/no-v-html -- rendered and sanitized by the server as an agent's message, see agents_used.go -->
          <div v-else-if="shown.html" class="markup agent-sub-view-answer" v-html="shown.html"/>
          <div v-else class="agent-sub-view-answer tw-whitespace-pre-wrap">{{ shown.answer }}</div>
          <div v-if="shown.cutBytes && !shown.answerLeftOut && shown.status !== 'launched'" class="agent-sub-view-faint tw-mt-1">{{ format(texts.tool_omitted, shown.cutBytes) }}</div>
        </template>
      </div>
      <div v-if="shown.status !== 'denied' && (shown.status !== 'launched' || steps.length)" class="agent-sub-view-col">
        <div class="agent-sub-view-label">{{ did }}</div>
        <div v-if="!step" class="agent-sub-view-faint">{{ history === 'loading' ? texts.git_loading : texts.agents_not_in_chat }}</div>
        <div v-else-if="!steps.length" class="agent-sub-view-faint">{{ running ? texts.agents_no_steps_yet : texts.agents_no_steps }}</div>
        <template v-else>
          <AgentTaskSteps
            view :steps="steps.slice(0, limit)" :texts="texts" :repo="repo" found-key="" :checks="checks" :memory-url="memoryUrl"
            :opened="opened" :set-open="setOpen" :open-sub="openSub"
          />
          <button v-if="steps.length > limit" type="button" class="agent-sub-link agent-sub-view-more" @click="limit += pageSteps">
            {{ format(texts.agents_show_more, steps.length - limit) }}
          </button>
        </template>
      </div>
    </div>
  </section>
</template>

<style scoped>
/* sizes from docs/anorak/design/agents/agents-used.html, scene 3; its purple in web_src/css/user/agent-profiles.css */
.agent-sub-view {
  border: 1px solid var(--color-secondary);
  border-radius: 8px;
  background: var(--color-box-body);
  font-size: 12.5px;
  line-height: 1.45;
}

.agent-sub-view.full { /* it is the screen, so no card's edge */
  flex: 1 0 auto;
  border: 0;
  border-radius: 0;
}

.agent-sub-view-top { /* its close button stays in reach in a long one */
  position: sticky;
  top: 0;
  z-index: 1;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 10px 12px 4px;
  border-radius: 8px 8px 0 0;
  background: var(--color-box-body);
}

.agent-sub-view-top > .agent-eng > i {
  position: absolute;
  right: -3px;
  bottom: -3px;
  width: 9px;
  height: 9px;
  border: 2px solid var(--color-box-body);
  border-radius: 50%;
}

.agent-eng > i.running {
  background: var(--color-blue);
}

.agent-eng > i.none {
  background: var(--color-text-light-3);
}

.agent-sub-view-name {
  margin: 0;
  min-width: 0;
  font-size: 13.5px;
  font-weight: var(--font-weight-semibold);
  line-height: 1.45;
  overflow-wrap: anywhere;
}

.agent-sub-view-name:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 2px;
}

.agent-sub-view-chat {
  flex: none;
  padding: 4px 10px;
  border: 1px solid var(--color-secondary-dark-1);
  border-radius: 6px;
  background: var(--color-button);
  color: var(--color-text);
  font: inherit;
  font-size: 12px;
  font-weight: var(--font-weight-medium);
  white-space: nowrap;
  cursor: pointer;
}

.agent-sub-view-chat:hover {
  background: var(--color-hover);
}

.agent-sub-view-note {
  padding: 4px 12px;
  font-size: 11.5px;
  color: var(--color-text-light-2);
}

.agent-sub-view-facts {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
  padding: 4px 12px 10px;
}

.agent-sub-view-fact {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  max-width: 100%;
  padding: 2px 7px;
  border: 1px solid var(--color-secondary-dark-1);
  border-radius: 6px;
  background: var(--color-hover);
  color: var(--color-text-light);
  font: inherit;
  font-size: 11px;
  text-align: start;
  overflow-wrap: anywhere;
}

.agent-sub-view-fact-text {
  display: inline-block;
  min-width: 0;
}

.agent-sub-view-fact-text::first-letter {
  text-transform: uppercase;
}

button.agent-sub-view-fact {
  cursor: pointer;
}

button.agent-sub-view-fact:hover {
  background: var(--color-active);
}

.agent-sub-view-body {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(270px, 100%), 1fr));
  overflow: hidden; /* with the columns under each other, the line between them */
  border-top: 1px solid var(--color-secondary);
}

.agent-sub-view-col {
  min-width: 0;
  padding: 4px 12px 12px;
}

.agent-sub-view-col + .agent-sub-view-col {
  margin-left: -1px;
  border-left: 1px solid var(--color-secondary);
}

.agent-sub-view-label {
  display: flex;
  align-items: center;
  gap: 4px;
  min-height: 10px;
  margin: 9px 0 4px;
  font: var(--font-weight-semibold) 10px/1 var(--fonts-regular);
  letter-spacing: 0.06em;
  text-transform: uppercase;
  color: var(--color-text-light-3);
}

.agent-sub-view-answered {
  margin-top: 14px;
}

.agent-sub-view-copy {
  margin: -5px 0;
  padding: 3px;
}

.agent-sub-view-asked {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.agent-sub-view-answer {
  font-size: 12px;
  color: var(--color-text-light);
  overflow-wrap: anywhere;
}

.agent-sub-view-faint {
  font-size: 12px;
  color: var(--color-text-light-3);
}

.agent-sub-view .agent-sub-link {
  padding: 0;
  border: 0;
  background: none;
  font: inherit;
  cursor: pointer;
}

.agent-sub-view .agent-sub-view-more {
  margin: 6px 0 0 14px;
  font-size: 12px;
}

.agent-sub-view button:focus-visible { /* base.css rings links and buttons only, not these unstyled ones */
  outline: 2px solid var(--color-primary);
  outline-offset: 1px;
}

@media (pointer: coarse) { /* 32px to tap */
  button.agent-sub-view-fact,
  .agent-sub-view .agent-sub-view-more,
  .agent-sub-view-chat {
    min-height: 32px;
  }
}
</style>
