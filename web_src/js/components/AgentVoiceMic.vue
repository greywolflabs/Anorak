<script lang="ts" setup>
import {computed} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {isMac} from '../utils.ts';
import {voiceBarScale, voiceBars, type VoiceState} from '../features/agents/voice-prompt.ts';

// the mic of a task's reply box, as Home's (templates/shared/anorak/task_prompt.tmpl): the level meter and timer while
// it listens, then the button, a red stop while listening and a spinner while the last words come back
const props = defineProps<{state: VoiceState, levels: number[], time: string, disabled: boolean, texts: Record<string, string>}>();
defineEmits<{toggle: [], key: [e: KeyboardEvent]}>();
const tip = computed(() => (props.state ? props.texts.stop : `${props.texts.mic} (${isMac ? '⌘⇧Space' : 'Ctrl+Shift+Space'})`));
</script>

<template>
  <span v-if="state === 'listening'" class="agent-voice-meter" aria-hidden="true">
    <span class="agent-voice-bars"><i v-for="(_, i) in voiceBars" :key="i" :style="{transform: `scaleY(${voiceBarScale(levels, i)})`}"/></span>
    <span class="agent-voice-time">{{ time }}</span>
  </span>
  <button
    class="agent-composer-icon agent-voice" type="button" :aria-pressed="state !== null" :aria-label="state ? texts.stop : texts.mic"
    :data-tooltip-content="tip" :aria-keyshortcuts="isMac ? 'Meta+Shift+Space' : 'Control+Shift+Space'" :disabled="disabled"
    @click="$emit('toggle')" @keydown="$emit('key', $event)"
  >
    <SvgIcon name="anorak-mic" class="agent-voice-mic"/><SvgIcon name="octicon-square-fill" :size="12" class="agent-voice-stop"/><span class="agent-voice-spin"/>
  </button>
</template>
