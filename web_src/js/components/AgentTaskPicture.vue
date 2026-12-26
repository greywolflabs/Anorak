<script lang="ts" setup>
import {onBeforeUnmount, shallowRef, useTemplateRef, watch} from 'vue';
import {EscTwice, frameScale, heldButton, keyAction, pasteText, pictureButton, pictureMods, wheelPixels} from '../features/agents/preview-stream.ts';

// the live picture of a task's app (docs/anorak/agents.md, "The panel (step 4)"): the frames drawn on a canvas the size
// of the view, and the driver's pointer, touch and keys sent to the preview browser while the picture has the keyboard.
// The keyboard goes through a hidden field, so composition works as in any field, and a paste is the field's paste
// event's text. gesture: a click or a key in the picture, when the browser lets the page write the clipboard
export type DrawnFrame = {bitmap: ImageBitmap, width: number, height: number};

const props = defineProps<{
  frame: DrawnFrame | null,
  width: number, // the view, in CSS pixels
  height: number,
  label: string,
  describedBy: string,
  cursor: string,
  send: (m: Record<string, unknown>) => void,
}>();
const emit = defineEmits<{keyboard: [has: boolean], touched: [], gesture: []}>();

const canvas = useTemplateRef<HTMLCanvasElement>('canvas');
const field = useTemplateRef<HTMLTextAreaElement>('field');

function draw() {
  const c = canvas.value;
  if (!c) return;
  const ratio = window.devicePixelRatio || 1;
  const [w, h] = [Math.round(props.width * ratio), Math.round(props.height * ratio)];
  if (c.width !== w || c.height !== h) [c.width, c.height] = [w, h];
  const ctx = c.getContext('2d')!;
  ctx.clearRect(0, 0, w, h);
  const f = props.frame;
  if (!f) return;
  const scale = ratio / frameScale(ratio); // a frame has the host's device pixels, the canvas the screen's
  ctx.drawImage(f.bitmap, 0, 0, f.width * scale, f.height * scale);
}
watch([() => props.frame, () => props.width, () => props.height, canvas], draw, {flush: 'post'});

// where an event is on the page, in its CSS pixels
function at(e: {clientX: number, clientY: number}): [number, number] {
  const r = canvas.value!.getBoundingClientRect();
  return [Math.min(Math.max(e.clientX - r.left, 0), props.width), Math.min(Math.max(e.clientY - r.top, 0), props.height)];
}

// the keyboard: held while the field has the focus and the driver hasn't left with Esc twice
const holds = shallowRef(false);
const esc = new EscTwice();
const sentDown = new Map<string, string>(); // the keys, by code, whose down went, so their up goes too
function take() {
  if (holds.value) return;
  holds.value = true;
  esc.reset();
  emit('keyboard', true);
}
function release() {
  if (!holds.value) return;
  holds.value = false;
  for (const [code, key] of sentDown) props.send({t: 'key', a: 'up', key, code});
  sentDown.clear();
  emit('keyboard', false);
}
// toggleKeyboard is a phone's Keyboard button: in its tap, the field's focus opens the phone's keyboard; again, it goes
function toggleKeyboard() {
  if (holds.value) {
    field.value!.blur();
    return;
  }
  field.value!.focus({preventScroll: true});
  take();
}
defineExpose({release, toggleKeyboard});

// isPaste is a key that pastes, which the field's paste event carries instead
const isPaste = (e: KeyboardEvent) => (e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'v' || e.shiftKey && e.key === 'Insert';

function onKeyDown(e: KeyboardEvent) {
  emit('gesture');
  if (!holds.value) {
    if (e.key === 'Enter') {
      e.preventDefault();
      take();
    }
    return; // Tab moves on as on any page
  }
  e.stopPropagation(); // Anorak's own shortcuts don't fire
  if (e.key === 'Escape' && esc.press(e.timeStamp)) {
    e.preventDefault();
    release();
    return;
  }
  if (isPaste(e)) return;
  const action = keyAction({key: e.key, keyCode: e.keyCode, isComposing: e.isComposing, ctrlKey: e.ctrlKey, metaKey: e.metaKey, altGraph: e.getModifierState('AltGraph')});
  if (action === 'field') return;
  e.preventDefault();
  sentDown.set(e.code, e.key);
  props.send({t: 'key', a: 'down', key: e.key, code: e.code, mods: pictureMods(e), repeat: e.repeat, ...(action === 'text' && {text: e.key})});
}
function onKeyUp(e: KeyboardEvent) {
  if (!holds.value) return;
  e.stopPropagation();
  if (!sentDown.delete(e.code)) return;
  props.send({t: 'key', a: 'up', key: e.key, code: e.code, mods: pictureMods(e)});
}
function sendText(text: string) {
  for (let i = 0; i < text.length; i += 1000) props.send({t: 'text', text: text.slice(i, i + 1000)}); // within the 4 KiB a message takes
}
function onPaste(e: ClipboardEvent) {
  e.preventDefault();
  const text = e.clipboardData?.getData('text/plain');
  if (holds.value && text) props.send({t: 'paste', text: pasteText(text)});
}
function onCompositionEnd(e: CompositionEvent) {
  if (holds.value && e.data) sendText(e.data);
  field.value!.value = '';
}
function onInput(e: Event) { // a phone's keyboard, which names no key
  const ev = e as InputEvent;
  if (ev.isComposing) return;
  const typed = field.value!.value;
  field.value!.value = '';
  if (holds.value && typed) sendText(typed);
}
function onBeforeInput(e: InputEvent) {
  if (!holds.value || e.inputType !== 'deleteContentBackward' || field.value!.value) return;
  e.preventDefault();
  props.send({t: 'key', a: 'down', key: 'Backspace', code: 'Backspace'});
  props.send({t: 'key', a: 'up', key: 'Backspace', code: 'Backspace'});
}

// the pointer: a mouse or pen as the pointer, fingers as touch points, moves at most once a frame
const touches = new Map<number, [number, number]>();
const pressed = new Set<string>(); // mouse buttons the page holds down
let moveFrame = 0;
let pendingMove: PointerEvent | null = null;
function touchPoints() {
  return Array.from(touches, ([id, [x, y]]) => ({x, y, id: id % 1000})).slice(0, 5);
}
function onPointerDown(e: PointerEvent) {
  emit('gesture');
  if (e.pointerType === 'touch') emit('touched'); // a tap doesn't open the phone's keyboard: its Keyboard button does
  else {
    field.value!.focus({preventScroll: true}); // a click gives the picture the keyboard
    take();
  }
  canvas.value!.setPointerCapture(e.pointerId);
  e.preventDefault(); // keeps the focus on the field
  const [x, y] = at(e);
  if (e.pointerType === 'touch') {
    touches.set(e.pointerId, [x, y]);
    props.send({t: 'touch', a: 'start', points: touchPoints()});
    return;
  }
  if (pictureButton(e.button) !== 'none') pressed.add(pictureButton(e.button));
  props.send({t: 'pointer', a: 'down', x, y, button: pictureButton(e.button), buttons: e.buttons, clicks: Math.min(Math.max(e.detail, 1), 3), mods: pictureMods(e)});
}
function flushMove() {
  moveFrame = 0;
  const e = pendingMove;
  pendingMove = null;
  if (!e) return;
  const [x, y] = at(e);
  if (e.pointerType === 'touch') {
    if (!touches.has(e.pointerId)) return;
    touches.set(e.pointerId, [x, y]);
    props.send({t: 'touch', a: 'move', points: touchPoints()});
    return;
  }
  const held = heldButton(e.buttons);
  props.send({t: 'pointer', a: 'move', x, y, buttons: e.buttons, mods: pictureMods(e), ...(held && {button: held})});
}
function onPointerMove(e: PointerEvent) {
  pendingMove = e;
  moveFrame ||= requestAnimationFrame(flushMove);
}
function onPointerUp(e: PointerEvent, cancelled = false) {
  if (pendingMove) flushMove();
  const [x, y] = at(e);
  if (e.pointerType === 'touch') {
    if (!touches.delete(e.pointerId)) return;
    props.send({t: 'touch', a: cancelled ? 'cancel' : 'end', points: touchPoints()});
    return;
  }
  if (cancelled) { // let go of every button, or the page keeps them held
    for (const button of pressed) props.send({t: 'pointer', a: 'up', x, y, button, buttons: 0, clicks: 1, mods: pictureMods(e)});
    pressed.clear();
    return;
  }
  pressed.delete(pictureButton(e.button));
  props.send({t: 'pointer', a: 'up', x, y, button: pictureButton(e.button), buttons: e.buttons, clicks: Math.min(Math.max(e.detail, 1), 3), mods: pictureMods(e)});
}
function onWheel(e: WheelEvent) {
  e.preventDefault();
  const [x, y] = at(e);
  const [dx, dy] = wheelPixels(e, props.height);
  props.send({t: 'pointer', a: 'wheel', x, y, dx, dy, mods: pictureMods(e)});
}

onBeforeUnmount(() => {
  cancelAnimationFrame(moveFrame);
  release();
});
</script>

<template>
  <div class="agent-picture" :class="{holds}" :style="{width: `${width}px`, height: `${height}px`}">
    <canvas
      ref="canvas" class="agent-picture-canvas" role="img" :aria-label="label" :style="{cursor}"
      @pointerdown="onPointerDown" @pointermove="onPointerMove" @pointerup="onPointerUp($event)" @pointercancel="onPointerUp($event, true)"
      @wheel="onWheel" @contextmenu.prevent
    />
    <textarea
      ref="field" class="agent-picture-field" :aria-label="label" :aria-describedby="describedBy" autocapitalize="off" autocomplete="off" spellcheck="false"
      @focus="take" @blur="release" @keydown="onKeyDown" @keyup="onKeyUp" @compositionend="onCompositionEnd" @input="onInput" @beforeinput="onBeforeInput" @paste="onPaste"
    />
  </div>
</template>

<style scoped>
.agent-picture {
  position: relative;
  flex: none;
  overflow: hidden;
  background: var(--color-white); /* the app's own page, until its first frame */
}

.agent-picture.holds {
  outline: 2px solid var(--color-primary);
  outline-offset: -2px;
}

.agent-picture-canvas {
  display: block;
  width: 100%;
  height: 100%;
  touch-action: none;
}

.agent-picture-field { /* holds the keyboard, seen by nobody */
  position: absolute;
  top: 0;
  left: 0;
  width: 1px;
  height: 1px;
  padding: 0;
  border: 0;
  opacity: 0;
  resize: none;
  pointer-events: none;
}
</style>
