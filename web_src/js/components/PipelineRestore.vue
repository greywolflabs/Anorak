<script setup lang="ts">
import {nextTick, onMounted, ref} from 'vue';
import {POST} from '../modules/fetch.ts';
import {addDelegatedEventListener} from '../utils/dom.ts';
import {format, lineDiff} from './PipelineNodeEditor.utils.ts';
import PipelinePromoteDialog from './PipelinePromoteDialog.vue';
import type {Proposal, ProposalFile, ProposalFinding} from './pipelineDraft.ts';

// History's Restore: what putting a version back changes, in Promote's dialog, then the restore as a promote
const props = defineProps<{data: {link: string; can_promote: boolean; take_back: string; texts: Record<string, string>}}>();
const t = props.data.texts;
const proposal = ref<Proposal | null>(null);
const suggested = ref('');
const findings = ref<ProposalFinding[]>([]);
const error = ref('');
const all = ref<{version: string; number: number} | null>(null); // a one-pipeline restore the checks refuse: everything may pass
const asked = ref<{version: string; number: number; file: string} | null>(null);
const checking = ref(false);
const dialog = ref<InstanceType<typeof PipelinePromoteDialog> | null>(null);
const promoteState = {proposal, suggested}; // refs, which the dialog reads and fills

async function check(version: string, number: number, file: string) {
  if (checking.value) return;
  checking.value = true;
  findings.value = [];
  error.value = '';
  all.value = null;
  try {
    const resp = await POST(props.data.link, {data: {check: true, version, file}});
    const json = await resp.json();
    if (!resp.ok) {
      findings.value = json.errors ?? [];
      if (json.restore_all) all.value = {version, number};
      if (!json.errors) error.value = json.errorMessage ?? resp.statusText;
      return;
    }
    const files = (json.files as (Omit<ProposalFile, 'rows'> & {original?: string; content?: string})[]).map(({original, content, ...f}) => ({
      ...f, rows: lineDiff(original ?? '', f.op === 'delete' ? '' : content ?? ''),
    }));
    asked.value = {version, number, file};
    suggested.value = json.title;
    proposal.value = {
      snap: {}, branch: json.branch, base: json.base ?? '', title: json.title, files, oks: json.others_oks, pull: null, fork: null, save: null, pullsOff: false,
      draftBranch: '', draftLink: '', mode: 'new', fromDraft: false, promote: true, head: json.head ?? '',
      review: json.review ?? null, asked: [], ask: Boolean(json.ask), error: '', fields: {}, sending: false,
    };
    await nextTick();
    dialog.value!.open();
  } catch (err) {
    error.value = String(err);
  } finally {
    checking.value = false;
  }
}

function end() {
  dialog.value?.close();
  proposal.value = null;
}

async function send() {
  const p = proposal.value!;
  const a = asked.value!;
  p.sending = true;
  p.error = '';
  p.fields = {};
  try {
    const ask = {reviewers: p.asked.filter((c) => !c.team).map((c) => c.id), teams: p.asked.filter((c) => c.team).map((c) => c.id)};
    const resp = await POST(props.data.link, {data: {version: a.version, file: a.file, production: p.head, note: p.title, ...ask}});
    const json = await resp.json();
    if (resp.ok || resp.status === 409 && json.stale) {
      window.location.reload(); // History shows the new version, or the restore waiting for review; stale: production as it is now
      return;
    } else if (json.errors) {
      findings.value = json.errors;
      if (json.restore_all) all.value = {version: a.version, number: a.number};
      end();
      return;
    } else if (json.field) {
      p.fields = {[json.field === 'ask' ? 'ask' : 'title']: json.errorMessage};
    } else {
      p.error = json.errorMessage ?? resp.statusText;
    }
  } catch (err) {
    p.error = String(err);
  }
  p.sending = false;
}

async function takeBack() {
  error.value = '';
  try {
    const resp = await POST(props.data.take_back, {data: {}});
    if (resp.ok || resp.status === 404) window.location.reload();
    else error.value = (await resp.json()).errorMessage ?? resp.statusText;
  } catch (err) {
    error.value = String(err);
  }
}

onMounted(() => {
  addDelegatedEventListener(document.body, 'click', '[data-restore-take-back]', () => takeBack());
  addDelegatedEventListener(document.body, 'click', '[data-restore-version]', (el: HTMLElement) => {
    check(el.getAttribute('data-restore-version')!, Number(el.getAttribute('data-restore-number')), el.getAttribute('data-restore-file') ?? '');
  });
});
</script>

<template>
  <div>
    <div v-if="findings.length || error" class="pb-warn pb-propose-errs" data-testid="restore-errors">
      <div v-if="error">{{ error }}</div>
      <template v-if="findings.length">
        <div>{{ all ? t.restore_cant_alone : t.propose_fix_first }}</div>
        <div v-for="f in findings" :key="f.file + f.field + f.message">
          <span class="tw-font-mono">{{ f.file }}{{ f.field ? ` › ${f.field}` : '' }}</span>: {{ f.message }}
        </div>
      </template>
      <div v-if="all"><button type="button" class="pb-btn" data-testid="restore-all" @click="check(all.version, all.number, '')">{{ format(t.restore_all, all.number) }}</button></div>
    </div>
    <PipelinePromoteDialog
      v-if="proposal" ref="dialog" :state="promoteState" :texts="t" :heading="format(t.restore_title, asked!.number)"
      :labels="{go: t.restore_go, going: t.restoring, ask: t.ask_to_restore}" @send="send" @close="end"
    />
  </div>
</template>
