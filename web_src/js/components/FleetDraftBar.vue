<script setup lang="ts">
import {computed, nextTick, ref} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {fleetBarState, type FleetBar} from './FleetEditor.utils.ts';

// the Edit tab's bar: unsaved changes, the saved draft, or production, with the draft's buttons and dialogs
const props = defineProps<{
  bar: FleetBar; texts: Record<string, string>;
  unsaved: string[]; saveBlocked: string; saveOff: boolean; frozen: boolean; saving: boolean; canTry: boolean; error: string;
  discardDraft: () => Promise<boolean>; // true once it is gone
  update: (choices?: Record<string, string>) => Promise<string[] | null>; // the files to pick a version of, none once updated, null when it failed
}>();
const emit = defineEmits<{discard: []; save: []; try: []; promote: []}>();
const t = props.texts;

const fmt = (s: string, ...args: (string | number)[]) => args.reduce<string>((r, a) => r.replace(/%[sd]/, () => String(a)), s);
const state = computed(() => fleetBarState(props.unsaved.length, props.bar));
const iso = (unix?: number) => new Date((unix ?? 0) * 1000).toISOString();
const savedChanges = computed(() => fmt(props.bar.changes.length === 1 ? t.draft_changes_one : t.draft_changes, props.bar.changes.length));
const reviewText = computed(() => {
  const r = props.bar.review;
  if (!r) return '';
  if (r.state === 'changes') return fmt(t.review_changes, r.names.join(', '));
  if (r.state === 'blocked') return fmt(t.review_blocked, r.why ?? '');
  if (r.state === 'approved') return t.review_approved;
  if (r.names.length === 1) return fmt(t.review_waiting_one, r.names[0]);
  if (r.names.length === 2) return fmt(t.review_waiting_two, r.names[0], r.names[1]);
  if (r.names.length > 2) return fmt(t.review_waiting_many, r.names[0], r.names.length - 1);
  return t.review_waiting_none;
});
const promotedBy = computed(() => {
  if (props.bar.promoted_by_you) return ` ${t.promoted_by_you}`;
  return props.bar.promoted_by ? ` ${fmt(t.promoted_by, props.bar.promoted_by)}` : '';
});

const discardBox = ref<HTMLDialogElement | null>(null);
const discarding = ref(false);
async function confirmDiscard() {
  discarding.value = true;
  try {
    if (await props.discardDraft()) discardBox.value?.close();
  } finally {
    discarding.value = false;
  }
}

const conflictBox = ref<HTMLDialogElement | null>(null);
const conflicts = ref<string[]>([]);
const picks = ref<Record<string, string>>({});
const updating = ref(false);
async function runUpdate(choices?: Record<string, string>) {
  updating.value = true;
  try {
    const files = await props.update(choices);
    if (files === null) return; // the error shows, the choices stay for a retry
    if (!files.length) {
      conflictBox.value?.close();
      return;
    }
    conflicts.value = files;
    if (!choices) picks.value = {};
    await nextTick();
    if (!conflictBox.value!.open) conflictBox.value!.showModal();
  } finally {
    updating.value = false;
  }
}
</script>

<template>
  <div class="fl-stack">
    <div v-if="bar.head && bar.on !== 'production' && bar.production_moved" class="fl-save fl-save-moved tw-mt-0" data-testid="fleet-production-moved">
      <span class="fl-dot fl-d-wait"/><span class="tw-flex-1">{{ t.production_moved }}</span>
      <button
        v-if="bar.can_save" type="button" class="fl-btn fl-sm" :disabled="frozen || updating || unsaved.length > 0"
        :title="unsaved.length ? t.update_save_first : undefined" @click="runUpdate()"
      >
        {{ t.update_draft }}
      </button>
    </div>

    <div v-if="state === 'unsaved'" class="fl-save tw-mt-0" data-testid="fleet-bar-unsaved">
      <span class="fl-dot fl-d-pend"/><span class="tw-whitespace-nowrap">{{ unsaved.length === 1 ? t.changes_one : fmt(t.changes, unsaved.length) }}</span>
      <span class="fl-faint fl-save-files">· {{ unsaved.join(', ') }}</span>
      <span v-if="saveBlocked" class="fl-err">{{ saveBlocked }}</span>
      <span class="tw-flex-1"/>
      <button type="button" class="fl-btn" :disabled="frozen" @click="emit('discard')">{{ t.discard }}</button>
      <button type="button" class="fl-btn fl-bp" :disabled="frozen || saveOff || !!saveBlocked || !bar.can_save" :title="saveBlocked || undefined" :aria-busy="saving" @click="emit('save')">
        {{ saving ? t.saving : t.save_draft }}
      </button>
    </div>
    <div v-else-if="state === 'waiting'" class="fl-save tw-mt-0" data-testid="fleet-bar-waiting">
      <span class="fl-dot" :class="bar.review!.state === 'changes' || bar.review!.state === 'blocked' ? 'fl-d-fail' : 'fl-d-wait'"/>
      <span><b>{{ reviewText }}</b> · {{ savedChanges }}</span>
      <span class="tw-flex-1"/>
      <a class="fl-btn" :href="bar.pull!.url">{{ t.open_review }}</a>
    </div>
    <div v-else-if="state === 'saved'" class="fl-save tw-mt-0" data-testid="fleet-bar-saved">
      <span class="fl-dot fl-d-wait"/>
      <span>
        <b v-if="bar.task"><a :href="bar.task.link || undefined">{{ fmt(t.task_draft_label, bar.task.agent, bar.task.title) }}</a></b><b v-else>{{ t.draft_label }}</b>
        · {{ t.draft_saved }} <relative-time :datetime="iso(bar.saved_unix)" prefix=""/> · {{ savedChanges }}
      </span>
      <span class="tw-flex-1"/>
      <button v-if="canTry" type="button" class="fl-btn" :disabled="frozen" data-testid="fleet-try" @click="emit('try')">▶ {{ t.try_draft }}</button>
      <button v-if="bar.can_save" type="button" class="fl-btn" :disabled="frozen" @click="discardBox!.showModal()">{{ t.discard_draft }}</button>
      <a v-if="bar.pull" :href="bar.pull.url">#{{ bar.pull.number }}</a>
      <button type="button" class="fl-btn fl-bg" :disabled="frozen || !bar.changes.length || bar.production_moved" data-testid="fleet-promote-open" @click="emit('promote')">{{ t.promote }}</button>
    </div>
    <div v-else class="fl-save tw-mt-0" data-testid="fleet-bar-production">
      <span class="fl-dot fl-d-ok"/>
      <span v-if="bar.version"><b>{{ t.in_production }}</b> · {{ fmt(t.version_n, bar.version) }} · {{ t.promoted }} <relative-time :datetime="iso(bar.promoted_unix)" prefix=""/>{{ promotedBy }}</span>
      <span v-else><b>{{ t.in_production }}</b></span>
      <span class="tw-flex-1"/>
      <a v-if="bar.history_link" class="fl-btn" :href="bar.history_link" data-testid="fleet-bar-history"><SvgIcon name="octicon-history" :size="12"/> {{ t.history }}</a>
    </div>

    <dialog ref="discardBox" class="fl-mbox" aria-labelledby="fl-discard-h" @cancel.prevent="!discarding && discardBox?.close()">
      <div id="fl-discard-h" class="fl-mh">{{ t.discard_draft_title }}</div>
      <div class="fl-mb">
        <div>{{ fmt(t.discard_draft_lost, bar.changes.join(', ')) }}</div>
        <div v-if="bar.task" class="fl-pnote">{{ fmt(t.discard_task_draft, bar.task.agent) }}</div>
        <div v-if="error" class="fl-err">{{ error }}</div>
      </div>
      <div class="fl-mf">
        <button type="button" class="fl-btn" :disabled="discarding" @click="discardBox?.close()">{{ t.cancel }}</button>
        <button type="button" class="fl-btn fl-dng" :disabled="discarding" @click="confirmDiscard">{{ discarding ? t.discarding : t.discard_draft }}</button>
      </div>
    </dialog>

    <dialog ref="conflictBox" class="fl-mbox" aria-labelledby="fl-conflict-h" @cancel.prevent="!updating && conflictBox?.close()">
      <div id="fl-conflict-h" class="fl-mh">{{ t.update_title }}</div>
      <div class="fl-mb">
        <div>{{ t.update_pick }}</div>
        <fieldset v-for="f in conflicts" :key="f" class="fl-radios" :disabled="updating">
          <legend class="fl-mono">{{ f }}</legend>
          <label class="fl-cb"><input v-model="picks[f]" type="radio" :name="`fl-pick-${f}`" value="mine"> <span>{{ t.keep_mine }}</span></label>
          <label class="fl-cb"><input v-model="picks[f]" type="radio" :name="`fl-pick-${f}`" value="production"> <span>{{ t.use_production }}</span></label>
        </fieldset>
        <div v-if="error" class="fl-err">{{ error }}</div>
      </div>
      <div class="fl-mf">
        <button type="button" class="fl-btn" :disabled="updating" @click="conflictBox?.close()">{{ t.cancel }}</button>
        <button type="button" class="fl-btn fl-bp" :disabled="updating || conflicts.some((f) => !picks[f])" @click="runUpdate(picks)">{{ t.update_draft }}</button>
      </div>
    </dialog>
  </div>
</template>
