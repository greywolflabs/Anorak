<script setup lang="ts">
import {format, isMCPServerPath, isNodeFilePath} from './PipelineNodeEditor.utils.ts';
import type {ProposalFile, ProposalTrigger, StartsOnChange} from './pipelineDraft.ts';

// what the Propose and Promote dialogs say under one file's diff: what uses it, what starts it, and the triggers that run it
const props = defineProps<{pf: ProposalFile; texts: Record<string, string>; sentences: Record<string, string>}>();
const t = props.texts;

function triggerText(tr: ProposalTrigger): string {
  const name = tr.via ? format(t.propose_via, tr.repo, tr.trigger, tr.via) : `${tr.repo} › ${tr.trigger}`;
  return format(props.sentences[tr.kind] ?? '', name, tr.ref);
}
// startsOnText says what a promote changes in what starts the pipeline: the whole rule for a new or unchanged one, else what's added, removed and changed
function startsOnText(s: StartsOnChange, created: boolean): string {
  const parts = [[t.promote_starts_on_adds, s.added], [t.promote_starts_on_removes, s.removed], [t.promote_starts_on_changes, s.changed]]
    .filter(([, names]) => names.length).map(([text, names]) => format(text as string, (names as string[]).join(', ')));
  return format(t.promote_starts_on, created || !parts.length ? s.summary : parts.join(' · '));
}
</script>

<template>
  <div class="pb-note pb-propose-note">
    <template v-if="isNodeFilePath(pf.path) || isMCPServerPath(pf.path)">
      <template v-if="pf.op !== 'delete'">
        <div v-for="u in pf.used_by ?? []" :key="u.file + u.node">{{ u.node ? format(t.propose_used_by, u.file, u.node) : format(t.propose_used_by_file, u.file) }}</div>
        <div v-for="(tr, i) in pf.triggers" :key="i">{{ triggerText(tr) }}</div>
        <div v-if="pf.triggers_more">{{ format(t.propose_more_triggers, pf.triggers_more) }}</div>
        <div v-if="!pf.used_by?.length">{{ isMCPServerPath(pf.path) ? t.propose_mcp_unused : t.propose_unused }}</div>
      </template>
    </template>
    <template v-else-if="pf.starts_on">
      <div v-if="pf.starts_on.runs_here">{{ pf.starts_on.runs_here === 'on' ? t.promote_runs_here_on : t.promote_runs_here_off }}</div>
      <div v-if="pf.starts_on.runs_here !== 'off'">{{ startsOnText(pf.starts_on, pf.op === 'create') }}</div>
      <div v-for="(tr, i) in pf.triggers" :key="i">{{ triggerText(tr) }}</div>
      <div v-if="pf.triggers_more">{{ format(t.propose_more_triggers, pf.triggers_more) }}</div>
      <div v-if="pf.starts_on.next_push">{{ format(t.promote_next_push, pf.starts_on.next_push) }}</div>
    </template>
    <template v-else-if="pf.op === 'create'">
      <div>{{ t.propose_new_no_triggers }}</div>
    </template>
    <template v-else-if="pf.op !== 'update'">
      <div v-for="(tr, i) in pf.triggers.filter((x) => !x.via)" :key="i">{{ format(t.propose_by_name, `${tr.repo} › ${tr.trigger}`) }}</div>
    </template>
    <template v-else>
      <div v-for="(tr, i) in pf.triggers" :key="i">{{ triggerText(tr) }}</div>
      <div v-if="pf.triggers_more">{{ format(t.propose_more_triggers, pf.triggers_more) }}</div>
      <div v-if="!pf.triggers.length">{{ t.propose_no_triggers }}</div>
    </template>
  </div>
</template>
