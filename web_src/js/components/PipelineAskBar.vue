<script setup lang="ts">
import PipelineProposeBar from './PipelineProposeBar.vue';
import {usePipelineDraft, type DraftSource} from './pipelineDraft.ts';

// the bar a promoter gets on a read-only draft whose owner asks to promote it, without the canvas around it
const props = defineProps<{data: {source: DraftSource; texts: Record<string, string>}}>();
const d = usePipelineDraft(props.data.source, false);
</script>

<template>
  <PipelineProposeBar :d="d" :file="props.data.source.file" :texts="props.data.texts" blocked=""/>
</template>
