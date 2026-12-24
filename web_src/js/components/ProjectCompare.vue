<script lang="ts" setup>
import {computed, onBeforeUnmount, onMounted, shallowRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentTaskChanges from './AgentTaskChanges.vue';
import {TaskGitFeed, type TaskGit} from '../features/agents/task-git.ts';

// A chat's Compare in a project: its changes beside the project's lines (docs/anorak/agents.md, "The project's page").
const props = defineProps<{data: {taskUrl: string, title: string, filesUrl: string, texts: Record<string, string>}}>();
const t = props.data.texts;

const git = shallowRef<TaskGit | null>(null);
const failed = shallowRef(false);
const feed = new TaskGitFeed({url: `${props.data.taskUrl}/git`, active: () => false, onGit: (g) => { git.value = g }, onFailed: (f) => { failed.value = f }});

const [titleBefore, titleAfter = ''] = t.compare_title.split('%[1]s');
const project = computed(() => git.value?.project);
const filesLine = computed(() => {
  const p = project.value;
  if (!p || p.state === 'nothing' || p.state === 'added') return t.compare_nothing;
  return p.files === 1 ? t.compare_files_one : t.compare_files.replace('%[1]d', String(p.files));
});
const [lastBefore, lastAfter = ''] = t.compare_last.split('%[1]s');

onMounted(() => feed.start());
onBeforeUnmount(() => feed.stop());
</script>

<template>
  <div class="project-compare">
    <div class="project-compare-head">
      <div class="project-compare-line">
        <SvgIcon name="octicon-git-branch" :size="14"/>
        <span>{{ titleBefore }}<b>"{{ data.title }}"</b>{{ titleAfter }}</span>
        <a class="project-compare-end" :href="data.taskUrl">{{ t.back_to_chat }}</a>
      </div>
      <div v-if="project" class="project-compare-sub" role="status">
        {{ filesLine }}<template v-if="project.changed_at"> · {{ lastBefore }}<relative-time :datetime="project.changed_at" prefix=""/>{{ lastAfter }}</template>
      </div>
    </div>
    <div v-if="!git" class="project-compare-note">{{ failed ? t.files_read_failed : t.files_loading }}</div>
    <AgentTaskChanges
      v-else-if="git.branch?.head_sha" :git="git" :task-url="data.taskUrl" :texts="t" :ask="false" :working="false" :notes="null" compare-page
    />
  </div>
</template>

<style scoped>
.project-compare-head { margin-bottom: 12px; }
.project-compare-line, .project-compare-sub { display: flex; align-items: center; gap: 8px; padding: 2px 0; }
.project-compare-line { font-size: 15px; color: var(--color-text); }
.project-compare-sub { font-size: 12px; color: var(--color-text-light-2); }
.project-compare-end { margin-left: auto; font-size: 12px; color: var(--color-primary); }
.project-compare-note { padding: 6px 0; color: var(--color-text-light); }
</style>
