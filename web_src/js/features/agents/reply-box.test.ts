import {createApp, defineComponent, h, nextTick, ref, shallowRef, vModelText, withDirectives} from 'vue';
import {userEvent} from 'vitest/browser';
import {useReplyBox} from './reply-box.ts';

const texts = {plain_text: 'Plain text', hint_new_line: 'new line', hint_leaves: 'leaves the box', remove: 'Make it plain text', language: 'Language: %s'};

// a reply box as AgentTask.vue draws it: a label, the textarea on the draft, the </> button; shown while `open`
function mountReply(start: string) {
  const draft = ref(start);
  const open = ref(true);
  const sent = vi.fn();
  let surface!: ReturnType<typeof useReplyBox>;
  const Box = defineComponent(() => {
    const host = shallowRef<HTMLElement | null>(null);
    const field = shallowRef<HTMLTextAreaElement | null>(null);
    const button = shallowRef<HTMLButtonElement | null>(null);
    surface = useReplyBox({draft, field, button, host, onSend: sent, languages: () => Promise.resolve(null)});
    return () => h('div', {ref: host, class: 'agent-composer'}, open.value ? [
      h('label', {for: 'r'}, 'Reply'),
      withDirectives(h('textarea', {id: 'r', ref: field, 'onUpdate:modelValue': (v: string) => draft.value = v}), [[vModelText, draft.value]]),
      h('button', {ref: button, type: 'button', class: 'agent-code tw-hidden', 'data-texts': JSON.stringify(texts)}),
    ] : []);
  });
  const root = document.createElement('div');
  document.body.append(root);
  const app = createApp(Box);
  app.mount(root);
  return {draft, open, sent, surface: () => surface.value, app};
}

const swapped = async () => {
  await expect.poll(() => document.querySelector('.cm-content'), {timeout: 5000}).not.toBeNull(); // the first test loads the editor's modules, slower with coverage on
};

afterEach(() => document.body.replaceChildren());

test('the draft goes into the editor and back; a line note written in keeps the cursor, a write without the focus ends there', async () => {
  const {draft, surface, sent, app} = mountReply('Fix:\n');
  await swapped();
  expect(surface()!.value()).toBe('Fix:\n'); // the kept draft survives the swap
  surface()!.focus();
  surface()!.select(5);
  await userEvent.keyboard('```go{Enter}x');
  expect(draft.value).toBe('Fix:\n```go\nx\n```\n'); // typed: the textarea's input event, read by v-model
  await userEvent.keyboard('{Control>}{Enter}{/Control}');
  expect(sent.mock.calls[0][0].ctrlKey).toBe(true);
  draft.value = 'Hello';
  await nextTick();
  surface()!.select(2);
  draft.value = 'Hello\n\n1. `a.go`, line 3\nnote'; // a line note, under what is there
  await nextTick();
  expect([surface()!.value(), surface()!.selection()]).toEqual(['Hello\n\n1. `a.go`, line 3\nnote', {from: 2, to: 2}]);
  surface()!.select(25, 29); // "note" selected; a heading renamed above it, then words taken out before it
  draft.value = 'Hello\n\n1. `b.go`, line 3\nnote';
  expect(surface()!.selection()).toEqual({from: 25, to: 29});
  draft.value = 'Hi\n\n1. `b.go`, line 3\nnote';
  expect(surface()!.selection()).toEqual({from: 22, to: 26});
  draft.value = 'Hi\n\n1. `b.go`, line 3\nnote\n\n2. `c.go`, line 1\nmore'; // and one added after it
  expect(surface()!.selection()).toEqual({from: 22, to: 26});
  (document.activeElement as HTMLElement).blur();
  draft.value = 'Edit me';
  await nextTick();
  expect(surface()!.selection()).toEqual({from: 7, to: 7});
  app.unmount();
});

test('the box drawn anew gets the editor again; gone, its editor goes too', async () => {
  const {open, surface, app} = mountReply('kept');
  await swapped();
  open.value = false;
  await nextTick();
  expect([surface(), document.querySelector('.cm-editor')]).toEqual([null, null]);
  open.value = true;
  await nextTick();
  await swapped();
  expect(surface()!.value()).toBe('kept');
  app.unmount();
  expect(document.querySelector('.cm-editor')).toBeNull();
});
