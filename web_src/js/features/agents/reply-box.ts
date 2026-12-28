import {onScopeDispose, shallowRef, watch, type Ref, type ShallowRef} from 'vue';
import {promptSurface, upgradePrompt, type PromptSurface} from './prompt-surface.ts';
import type {LanguageSource} from '../../modules/prompt-editor/language-menu.ts';

// useReplyBox is a task's reply box as one surface (prompt-surface.ts): the textarea, swapped for the code-box editor
// once the page has loaded, and again whenever the textarea or the </> button is drawn anew. The page writes the draft;
// a draft the editor doesn't hold yet goes into it with the cursor kept while it has the focus, else at the end, as a
// textarea's value does. What is typed comes back by the textarea's input event, which its v-model reads.
export function useReplyBox({draft, field, button, host, onSend, languages, load}: {
  draft: Ref<string>, field: Readonly<ShallowRef<HTMLTextAreaElement | null>>, button: Readonly<ShallowRef<HTMLButtonElement | null>>,
  host: Readonly<ShallowRef<HTMLElement | null>>, onSend: (e: KeyboardEvent) => void, languages: LanguageSource,
  load?: Parameters<typeof upgradePrompt>[1]['load'],
}): ShallowRef<PromptSurface | null> {
  const surface = shallowRef<PromptSurface | null>(null);
  let swap: AbortController | null = null;
  watch([field, button], ([text, code]) => {
    swap?.abort();
    swap = null;
    surface.value = text && promptSurface(text);
    if (!text || !code) return;
    swap = new AbortController();
    upgradePrompt(surface.value!, {host: host.value!, button: code, onSend, languages, signal: swap.signal, ...(load && {load})});
  }, {flush: 'post', immediate: true});
  watch(draft, (text) => { // at once, so nothing typed can land between a write and the editor taking it
    const box = surface.value;
    if (box?.editor() && box.value() !== text) box.setValue(text, box.hasFocus() ? 'keep' : 'end');
  }, {flush: 'sync'});
  onScopeDispose(() => swap?.abort());
  return surface;
}
