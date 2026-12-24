<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, shallowRef, useId, useTemplateRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {GET, POST} from '../modules/fetch.ts';
import {showErrorToast} from '../modules/toast.ts';
import {copyToClipboardWithFeedback} from '../modules/clipboard.ts';
import {terminalRetryDelay} from '../features/agents/terminal-connection.ts';
import {PassGate, appAddress, barPorts, crashLines, crashText, fenced, firstPath, idleTime, keptPort, lookEvery, phoneWidth, previewView, stillServes, stoppedText, validPath, type TaskApp, type TaskPreview} from '../features/agents/task-preview.ts';
import {codePath, fromPage, namedPath, pictureThumb, type PageQuestion, type ToPage} from '../features/agents/preview-messages.ts';
import {newIdempotencyKey} from '../features/agents/idempotency.ts';

// the Preview tab's panel (docs/anorak/agents.md, "The page"): the driver's view of the task's running app through a
// one-time pass, or why there is none. active: the tab is the one open, or it is open full screen (full), where a page
// without the room for the side panel shows it (drawing G): no width switch there, the phone is the phone width
const props = defineProps<{
  preview: TaskPreview,
  app?: TaskApp,
  drives: boolean,
  driverName: string,
  taskUrl: string,
  active: boolean,
  canAsk: boolean, // the reply box takes a message now
  canType: boolean, // or it takes one that waits for the running turn
  terminal: boolean, // the task's terminal drawer can open here
  full?: boolean,
  texts: Record<string, string>,
}>();
const phone = defineModel<boolean>('phone', {default: false});
const emit = defineEmits<{ask: [text: string], draft: [text: string], page: [question: PageQuestion], terminal: [], details: [], refresh: [], chat: []}>();

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const view = computed(() => previewView(props.preview, props.app, props.drives));
const ports = computed(() => barPorts(props.app));
const terminalApp = computed(() => props.app?.source === 'terminal');
const yours = computed(() => Boolean(props.drives && props.app?.mine));

const port = shallowRef(0);
const path = shallowRef('/'); // what the bar's field holds
const shownPath = shallowRef('/'); // where the app is: the path the frame was last sent to, or the page says it went to
const pageTitle = shallowRef('');
const src = shallowRef('');
const error = shallowRef(''); // a pass refused: its code
const stopping = shallowRef(false);
const visible = shallowRef(document.visibilityState === 'visible');
const frameGate = new PassGate();
const outputOpen = shallowRef(false); // all the app printed, in the page's place
const lookAgain = 3000;
let lookSoon: ReturnType<typeof setTimeout> | undefined;
let missed = 0; // looks in a row that found no agent host
const looking = computed(() => props.active && visible.value);
const asPhone = computed(() => phone.value || Boolean(props.full));
const showing = computed(() => view.value === 'app' && looking.value);
const unreachable = computed(() => view.value === 'app' && error.value === 'host_unreachable');
const problem = computed(() => ['crashed', 'stopped'].includes(view.value) || unreachable.value);
const barred = computed(() => ['crashed', 'stopped'].includes(view.value) || (view.value === 'app' && Boolean(port.value))); // the states with the bar

async function askPass(tab: boolean): Promise<{url?: string, code?: string}> {
  const resp = await POST(`${props.taskUrl}/preview`, {data: new URLSearchParams({port: String(port.value), path: shownPath.value, ...(tab && {tab: 'true'})})});
  const body = await resp.json().catch(() => ({}));
  return resp.ok ? {url: body.url} : {code: body.error ?? 'error'};
}

// load asks a fresh pass for the frame: an answer that comes after something newer was asked is dropped
async function load() {
  const n = frameGate.next();
  forgetPage();
  clearTimeout(retryTimer);
  if (!port.value) return; // nothing listens to ask a pass for
  let answer: {url?: string, code?: string};
  try {
    answer = await askPass(false);
  } catch {
    answer = {code: unreachable.value ? 'host_unreachable' : 'error'}; // Anorak itself may be away for a moment too
  }
  if (!frameGate.current(n) || !showing.value) return;
  if (answer.code) return fail(answer.code);
  error.value = '';
  missed = retries = 0;
  src.value = answer.url!;
}

// what the app's page says of itself through its helper, taken only from the frame's last load
const frameEl = useTemplateRef<HTMLIFrameElement>('frameEl');
const nonces = {follow: '', picture: ''};
const askGate = new PassGate();
const asking = shallowRef(false); // Ask about this page waits for its picture
let loaded = false; // src is the last load's
let answers = false; // its page has said something, or is there in full without
let leaving = ''; // where a link its page follows goes, for a next page that can't say
let typing = false; // the field holds a path not gone to yet
let drawing: ((path: string, picture: Blob | null) => void) | undefined; // what a question waits for
let drawingTimer: ReturnType<typeof setTimeout> | undefined;
function forgetPage() {
  loaded = answers = typing = false;
  leaving = '';
  nonces.follow = '';
  pageTitle.value = '';
  askGate.next(); // the driver went elsewhere: the question is dropped
  drawing = undefined;
  asking.value = false;
}
watch(src, (now) => { loaded = Boolean(now) }, {flush: 'post'});
function tell(kind: ToPage['anorakPreview']) {
  nonces[kind] = newIdempotencyKey();
  const message: ToPage = {anorakPreview: kind, nonce: nonces[kind]};
  frameEl.value!.contentWindow!.postMessage(message, new URL(src.value).origin);
}
function pageAt(at: string, title: string) {
  shownPath.value = at;
  pageTitle.value = title;
  if (!typing) path.value = at;
}
function onMessage(e: MessageEvent) {
  if (!loaded || !frameEl.value) return;
  const said = fromPage(e, frameEl.value.contentWindow, new URL(src.value).origin, nonces);
  if (said?.anorakPreview === 'ready') {
    answers = true;
    leaving = '';
    tell('follow');
    if (drawing) askPicture(); // the page asked before is gone
  } else if (said?.anorakPreview === 'at') {
    pageAt(said.path, said.title);
  } else if (said?.anorakPreview === 'leaving') {
    leaving = said.path;
  } else if (said?.anorakPreview === 'drawing') {
    waitForPicture(askLimit);
  } else if (said?.anorakPreview === 'picture') {
    drawing?.(said.path, said.picture);
  }
}
function frameLoaded() {
  answers = true;
  if (leaving) pageAt(leaving, '');
  leaving = '';
}
function typePath() {
  typing = true;
  pathBad.value = false;
}
watch(asPhone, () => { // the picture was asked for at the other width
  if (asking.value) askPage();
}, {flush: 'post'});
function leavePath() { // without Enter: the bar says where the app is
  if (!typing) return;
  typing = pathBad.value = false;
  path.value = shownPath.value;
}

// Ask about this page: a picture of it and where it is go to the reply box, or only where it is when the page can't be
// drawn: it has no helper, or its own rules forbid it
const askLimit = 20_000;
let askEnds = 0; // whatever its page says meanwhile
function waitForPicture(ms: number) {
  clearTimeout(drawingTimer);
  drawingTimer = setTimeout(() => drawing?.(shownPath.value, null), Math.min(ms, askEnds - Date.now()));
}
function askPicture() {
  if (loaded) tell('picture');
  waitForPicture(answers ? 1000 : 3000); // a helper answers at once that it draws, once its page is there
}
async function askPage() {
  const n = askGate.next();
  asking.value = true;
  askEnds = Date.now() + askLimit;
  const width = asPhone.value ? 0 : Math.round(viewWidth.value), asked = port.value;
  const drawn = new Promise<{at: string, png: Blob | null}>((resolve) => { drawing = (at, png) => resolve({at, png}) });
  askPicture();
  const {at, png} = await drawn;
  clearTimeout(drawingTimer);
  drawing = undefined;
  nonces.picture = '';
  const thumb = await pictureThumb(png, 88, 60);
  if (!askGate.current(n)) return;
  asking.value = false;
  const text = format(props.texts[width ? 'preview_ask_page_text_computer' : 'preview_ask_page_text_phone'], codePath(at), asked, width);
  const name = format(props.texts[width ? 'preview_ask_page_file_computer' : 'preview_ask_page_file_phone'], namedPath(at));
  emit('page', {text, ...(thumb && {picture: {file: new File([png!], name, {type: 'image/png'}), thumb}})});
}

// fail shows why there is no page, and keeps trying an agent host that can't be reached
let retryTimer: ReturnType<typeof setTimeout> | undefined;
let retries = 0;
function fail(code: string) {
  forgetPage();
  src.value = '';
  error.value = code;
  if (code === 'host_unreachable') retryTimer = setTimeout(load, terminalRetryDelay(retries++));
}
function reconnect() {
  retries = 0;
  load();
}

function unload() {
  frameGate.next();
  forgetPage();
  clearTimeout(retryTimer);
  missed = retries = 0;
  error.value = '';
  src.value = ''; // a hidden preview keeps no connection open
}

watch([showing, () => props.app?.run], ([shown, run], old) => {
  if (run !== old?.[1]) {
    port.value = ports.value[0] ?? 0;
    path.value = shownPath.value = firstPath(props.app);
    stopping.value = false;
    outputOpen.value = false;
  }
  if (shown) {
    port.value = keptPort(port.value, ports.value); // its ports may have moved while it was hidden
    load();
    look();
  } else {
    unload();
  }
}, {immediate: true});
watch([() => props.full, showing], ([full, shown], [wasFull, wasShown]) => { // the frame moved between the side panel and full screen, where it would load its used pass again
  if (full === wasFull || !shown || !wasShown) return;
  unload();
  load();
});
watch(ports, (now) => { // the port shown stopped listening
  const next = keptPort(port.value, now);
  if (next === port.value) return;
  port.value = next;
  if (!next) unload(); // none listens now: one coming back, even the same, loads afresh
  else if (showing.value) load();
});

function pickPort(e: Event) {
  port.value = Number((e.target as HTMLSelectElement).value);
  path.value = shownPath.value = '/';
  load();
}
const pathBad = shallowRef(false);
function goPath() {
  const p = path.value.trim() || '/';
  pathBad.value = !validPath(p);
  if (pathBad.value) return;
  path.value = shownPath.value = p;
  load();
}
function reload() { // a fresh pass, never the frame's first address again
  if (outputOpen.value) readOutput();
  if (view.value === 'app') {
    load();
    return;
  }
  emit('refresh');
  readTail();
}

async function openTab() {
  const w = window.open('', '_blank'); // now, in the click, or the browser blocks it
  if (w) w.opener = null;
  const run = props.app!.run, asked = port.value;
  try {
    const {url, code} = await askPass(true);
    if (url && w && stillServes(props.app, run, asked) && props.drives) w.location.href = url;
    else {
      w?.close();
      if (code) showErrorToast(props.texts[`preview_error_${code}`] ?? props.texts.preview_error);
    }
  } catch {
    w?.close();
    showErrorToast(props.texts.preview_error);
  }
}

// the ⋯ menu
const menuOpen = shallowRef(false);
const menuId = useId();
const menuRoot = useTemplateRef<HTMLElement>('menuRoot');
const menuButton = useTemplateRef<HTMLButtonElement>('menuButton');
function closeMenu() {
  menuOpen.value = false;
  menuButton.value?.focus();
}
function escapeMenu(e: KeyboardEvent) { // closes the list, not the full screen around it
  e.preventDefault();
  closeMenu();
}
const chatButton = useTemplateRef<HTMLButtonElement>('chatButton');
defineExpose({focusChat: () => chatButton.value?.focus(), drop: unload});
function onDocClick(e: MouseEvent) {
  if (menuOpen.value && !menuRoot.value?.contains(e.target as Node)) menuOpen.value = false;
}
async function stopApp() {
  closeMenu();
  const resp = await POST(`${props.taskUrl}/preview/stop`, {data: new URLSearchParams({run: props.app!.run})}).catch(() => null);
  if (resp?.ok) {
    stopping.value = true; // until the journal says it ended
    return;
  }
  const body = await resp?.json().catch(() => ({}));
  showErrorToast(props.texts[`preview_error_${body?.error}`] ?? props.texts.preview_error);
}
function copyAddress() {
  copyToClipboardWithFeedback(menuButton.value!, appAddress(port.value, shownPath.value)); // the list closes under the pointer
  closeMenu();
}

// the idle rule's heartbeat while the tab is open and visible (decision J). A page already loaded goes only once a second
// look a moment later says too that its agent host can't be reached: one that connects again loses nothing typed in it
let lookTimer: ReturnType<typeof setInterval> | undefined;
async function look() {
  if (!showing.value) return;
  const frame = src.value; // each load's own address
  const resp = await POST(`${props.taskUrl}/preview/look`).catch(() => null); // a missed one only brings the idle stop nearer
  const code = resp && !resp.ok ? (await resp.json().catch(() => ({}))).error : '';
  if (src.value !== frame) return; // it says nothing of the page loaded since
  if (!showing.value || !frame || code !== 'host_unreachable') {
    missed = 0;
    if (code && code !== 'host_unreachable') emit('refresh'); // the app ended, or someone else drives now
    return;
  }
  clearTimeout(lookSoon);
  if (++missed < 2) {
    lookSoon = setTimeout(look, lookAgain);
    return;
  }
  missed = 0;
  frameGate.next();
  fail(code);
}

// what the app printed, read from its agent host for the driver alone: the crash message's last lines, and all of it
async function readPrinted(lines: number): Promise<string | null> {
  const resp = await GET(`${props.taskUrl}/preview/output?run=${encodeURIComponent(props.app!.run)}&lines=${lines}`).catch(() => null);
  return resp?.ok ? (await resp.json()).output.replace(/^\n+/, '') : null;
}
const tail = shallowRef<string | null | undefined>(); // undefined until read, null when it couldn't be
const tailEl = useTemplateRef<HTMLElement>('tailEl');
const tailGate = new PassGate();
const tailWanted = computed(() => view.value === 'crashed' && yours.value && !terminalApp.value && looking.value);
async function readTail() {
  if (!tailWanted.value) return;
  const n = tailGate.next();
  const text = await readPrinted(crashLines);
  if (!tailGate.current(n)) return;
  tail.value = text;
  await nextTick();
  if (tailEl.value) tailEl.value.scrollTop = tailEl.value.scrollHeight; // the last lines say why
}
watch([tailWanted, () => props.app?.run], ([wanted, run], old) => {
  tailGate.next();
  if (run !== old?.[1]) tail.value = undefined;
  if (wanted && !tail.value) readTail();
}, {immediate: true});

const output = shallowRef<string | null | undefined>();
const outputEl = useTemplateRef<HTMLElement>('outputEl');
const outputBack = useTemplateRef<HTMLButtonElement>('outputBack');
const outputGate = new PassGate();
async function readOutput() {
  const n = outputGate.next();
  const text = await readPrinted(0);
  if (!outputGate.current(n) || !outputOpen.value) return;
  output.value = text;
  await nextTick();
  if (outputEl.value) outputEl.value.scrollTop = outputEl.value.scrollHeight;
}
async function openOutput() {
  menuOpen.value = false;
  output.value = undefined;
  outputOpen.value = true;
  readOutput();
  await nextTick();
  outputBack.value?.focus();
}

const crash = computed(() => { // the sentence around its time
  const [before, after] = props.texts[crashText(props.app?.status)].replace('%[2]s', () => props.app?.status ?? '').split('%[1]s');
  return {before, after};
});
const askFix = () => emit('draft', tail.value ? `${props.texts.preview_fix_text_output}\n\n${fenced(tail.value)}` : props.texts.preview_fix_text);
const idle = computed(() => {
  const [text, n] = idleTime(props.preview.idle);
  return format(props.texts[text], n);
});
const stopped = computed(() => format(props.texts[stoppedText(props.app!, yours.value)] ?? '', props.driverName, idle.value));

// the app in the driver's Terminal runs on after a stop rule closed its preview: they open it again
const reopening = shallowRef(false);
async function reopen() {
  reopening.value = true;
  const resp = await POST(`${props.taskUrl}/preview/reopen`).catch(() => null);
  if (!resp?.ok) {
    const body = await resp?.json().catch(() => ({}));
    showErrorToast(props.texts[`preview_error_${body?.error}`] ?? props.texts.preview_error);
  }
  emit('refresh');
  reopening.value = false;
}
const onVisibility = () => { visible.value = document.visibilityState === 'visible' };

// the phone width's size badge, and the computer width a question names
const viewEl = useTemplateRef<HTMLElement>('viewEl');
const viewHeight = shallowRef(0);
const viewWidth = shallowRef(0);
const viewObserver = new ResizeObserver(([entry]) => {
  viewHeight.value = Math.round(entry.contentRect.height);
  viewWidth.value = Math.round(entry.contentRect.width);
});
watch(viewEl, (el, old) => {
  if (old) viewObserver.unobserve(old);
  if (el) viewObserver.observe(el);
});

onMounted(() => {
  document.addEventListener('visibilitychange', onVisibility);
  document.addEventListener('click', onDocClick);
  window.addEventListener('message', onMessage);
  lookTimer = setInterval(look, lookEvery);
});
onBeforeUnmount(() => {
  document.removeEventListener('visibilitychange', onVisibility);
  document.removeEventListener('click', onDocClick);
  window.removeEventListener('message', onMessage);
  clearInterval(lookTimer);
  clearTimeout(lookSoon);
  clearTimeout(retryTimer);
  clearTimeout(drawingTimer);
  viewObserver.disconnect();
  for (const gate of [frameGate, askGate, tailGate, outputGate]) gate.next();
});
</script>

<template>
  <div class="agent-preview" :class="{'agent-preview-problem': problem, full}">
    <div v-if="full && !barred" class="agent-preview-bar">
      <button ref="chatButton" class="agent-preview-chat" type="button" :title="texts.preview_chat_title" @click="emit('chat')"><SvgIcon name="octicon-chevron-left"/>{{ texts.preview_chat }}</button>
    </div>
    <div v-if="view === 'off'" class="agent-preview-empty">
      <span class="agent-preview-big"><SvgIcon name="octicon-globe" :size="20"/></span>
      <strong>{{ texts.preview_off_title }}</strong>
      <p>{{ texts[`preview_off_${preview.off}`] }}</p>
    </div>
    <div v-else-if="view === 'lock'" class="agent-preview-empty">
      <span class="agent-preview-big"><SvgIcon name="octicon-lock" :size="20"/></span>
      <strong>{{ format(texts.preview_only_title, driverName) }}</strong>
      <p>{{ format(texts.preview_only_text, driverName) }}</p>
      <p class="agent-preview-small">{{ format(texts.preview_only_hint, driverName) }}</p>
    </div>
    <div v-else-if="view === 'none'" class="agent-preview-empty">
      <span class="agent-preview-big"><SvgIcon name="octicon-globe" :size="20"/></span>
      <strong>{{ texts.preview_none_title }}</strong>
      <p>{{ preview.reopen ? texts.preview_reopen_text : texts.preview_none_text }}</p>
      <div v-if="drives && (canAsk || terminal || preview.reopen)" class="agent-preview-acts">
        <button v-if="canAsk" class="ui small primary button" type="button" @click="emit('ask', texts.preview_ask_start_text)">{{ texts.preview_ask_start }}</button>
        <button v-if="preview.reopen" class="ui small basic button" type="button" :disabled="reopening" @click="reopen">{{ texts.preview_reopen }}</button>
        <button v-else-if="terminal" class="ui small basic button" type="button" @click="emit('terminal')"><SvgIcon name="octicon-terminal"/> {{ texts.preview_terminal_start }}</button>
      </div>
      <p class="agent-preview-small">
        {{ texts.preview_artifacts_hint }} <button class="agent-preview-link" type="button" @click="emit('details')">{{ texts.preview_artifacts_link }}</button>{{ texts.preview_artifacts_where }}
      </p>
    </div>
    <div v-else-if="view === 'app' && !port" class="agent-preview-empty">
      <span class="agent-preview-big"><SvgIcon name="octicon-globe" :size="20"/></span>
      <strong>{{ texts.preview_no_port_title }}</strong>
      <p>{{ texts.preview_no_port_text }}</p>
      <button v-if="!terminalApp" class="ui small basic button" type="button" :disabled="stopping" @click="stopApp">
        <SvgIcon name="octicon-square-fill"/> {{ texts[stopping ? 'preview_stopping' : 'preview_stop'] }}
      </button>
      <p v-else class="agent-preview-small">{{ texts.preview_stop_terminal }}</p>
    </div>
    <template v-else>
      <div v-if="problem" class="agent-preview-bar">
        <button v-if="full" ref="chatButton" class="agent-preview-chat" type="button" :title="texts.preview_chat_title" @click="emit('chat')"><SvgIcon name="octicon-chevron-left"/>{{ texts.preview_chat }}</button>
        <span v-if="port" class="agent-preview-port"><span class="agent-live" :class="view === 'crashed' ? 'bad' : 'off'" aria-hidden="true"/>{{ format(texts.preview_port_option, port) }}</span>
        <span class="agent-preview-path was">{{ shownPath }}</span>
        <button class="agent-preview-ib" type="button" :aria-label="texts.preview_reload" :data-tooltip-content="texts.preview_reload" @click="reload"><SvgIcon name="octicon-sync"/></button>
      </div>
      <div v-else class="agent-preview-bar">
        <button v-if="full" ref="chatButton" class="agent-preview-chat" type="button" :title="texts.preview_chat_title" @click="emit('chat')"><SvgIcon name="octicon-chevron-left"/>{{ texts.preview_chat }}</button>
        <label v-if="ports.length > 1" class="agent-preview-port">
          <span class="agent-live" aria-hidden="true"/>
          <select :value="port" :aria-label="texts.preview_port_label" @change="pickPort">
            <option v-for="p in ports" :key="p" :value="p">{{ full ? p : format(texts.preview_port_option, p) }}</option>
          </select>
          <span class="agent-preview-caret" aria-hidden="true">▼</span>
        </label>
        <span v-else class="agent-preview-port"><span class="agent-live" aria-hidden="true"/><template v-if="full"><span class="tw-sr-only">{{ texts.preview_port_label }}</span> {{ port }}</template><template v-else>{{ format(texts.preview_port_option, port) }}</template></span>
        <input
          v-model="path" class="agent-preview-path" :class="{error: pathBad}" type="text" spellcheck="false" autocomplete="off"
          :aria-label="texts.preview_path_label" :aria-invalid="pathBad" :title="pageTitle || undefined" @keydown.enter.prevent="goPath" @input="typePath" @blur="leavePath"
        >
        <button class="agent-preview-ib" type="button" :aria-label="texts.preview_reload" :data-tooltip-content="texts.preview_reload" @click="reload"><SvgIcon name="octicon-sync"/></button>
        <span v-if="!full" class="agent-preview-widths" role="group" :aria-label="texts.preview_width">
          <button class="agent-preview-ib" type="button" :aria-pressed="phone" :aria-label="texts.preview_phone" :data-tooltip-content="texts.preview_phone" @click="phone = true"><SvgIcon name="octicon-device-mobile"/></button>
          <button class="agent-preview-ib" type="button" :aria-pressed="!phone" :aria-label="texts.preview_computer" :data-tooltip-content="texts.preview_computer" @click="phone = false"><SvgIcon name="octicon-device-desktop"/></button>
        </span>
        <button v-if="!full" class="agent-preview-ib" type="button" :aria-label="texts.preview_new_tab" :data-tooltip-content="texts.preview_new_tab" @click="openTab"><SvgIcon name="octicon-link-external"/></button>
        <span ref="menuRoot" class="agent-preview-more" @keydown.esc="menuOpen && escapeMenu($event)">
          <button ref="menuButton" class="agent-preview-ib" type="button" :aria-label="texts.preview_more" :aria-expanded="menuOpen" :aria-controls="menuId" @click="menuOpen = !menuOpen"><SvgIcon name="octicon-kebab-horizontal"/></button>
          <ul v-if="menuOpen" :id="menuId" class="agent-preview-menu">
            <li v-if="terminalApp"><span class="agent-preview-menu-note">{{ texts.preview_stop_terminal }}</span></li>
            <li v-else><button type="button" :disabled="stopping" @click="stopApp"><SvgIcon name="octicon-square-fill"/> {{ texts[stopping ? 'preview_stopping' : 'preview_stop'] }}</button></li>
            <li v-if="!terminalApp"><button type="button" @click="openOutput"><SvgIcon name="octicon-log"/> {{ texts.preview_show_output }}</button></li>
            <li><button type="button" @click="copyAddress"><SvgIcon name="octicon-copy"/> {{ texts.preview_copy_address }}</button></li>
          </ul>
        </span>
      </div>
      <template v-if="outputOpen">
        <div class="agent-preview-output-head">
          <button ref="outputBack" class="ui small basic button" type="button" @click="outputOpen = false"><SvgIcon name="octicon-arrow-left"/> {{ texts.preview_output_back }}</button>
          <strong>{{ texts.preview_output_title }}</strong>
          <button class="ui small basic button" type="button" :disabled="!output" @click="copyToClipboardWithFeedback($event.currentTarget as HTMLElement, output!)"><SvgIcon name="octicon-copy"/> {{ texts.preview_output_copy }}</button>
        </div>
        <pre v-if="output" ref="outputEl" class="agent-preview-output" role="region" tabindex="0" :aria-label="texts.preview_output_title">{{ output }}</pre>
        <div v-else class="agent-preview-empty" :class="{'is-loading': output === undefined}">
          <p v-if="output !== undefined">{{ texts[output === null ? 'preview_output_failed' : 'preview_output_none'] }}</p>
          <button v-if="output === null" class="ui small basic button" type="button" @click="readOutput">{{ texts.preview_try_again }}</button>
        </div>
      </template>
      <div v-if="view === 'crashed'" v-show="!outputOpen" class="agent-preview-empty">
        <span class="agent-preview-big"><SvgIcon name="octicon-alert" :size="20"/></span>
        <strong>{{ texts.preview_crashed_title }}</strong>
        <p>{{ crash.before }}<relative-time :datetime="app!.ended" prefix=""/>{{ crash.after }}</p>
        <template v-if="yours">
          <pre v-if="tail" ref="tailEl" class="agent-preview-log" role="region" tabindex="0" :aria-label="texts.preview_output_title">{{ tail }}</pre>
          <p v-else-if="tail !== undefined" class="agent-preview-small">{{ texts[tail === null ? 'preview_output_failed' : 'preview_output_none'] }}</p>
          <div class="agent-preview-acts">
            <button v-if="canAsk" class="ui small primary button" type="button" @click="askFix">{{ texts.preview_fix }}</button>
            <button class="ui small basic button" type="button" @click="openOutput">{{ texts.preview_all_output }}</button>
          </div>
        </template>
      </div>
      <div v-else-if="view === 'stopped'" v-show="!outputOpen" class="agent-preview-empty">
        <span class="agent-preview-big"><SvgIcon name="octicon-square" :size="20"/></span>
        <strong>{{ texts[app!.state === 'exited' ? 'preview_ended_title' : 'preview_stopped_title'] }}</strong>
        <p>{{ stopped }}</p>
        <div v-if="preview.reopen || canAsk" class="agent-preview-acts">
          <button v-if="preview.reopen" class="ui small primary button" type="button" :disabled="reopening" @click="reopen">{{ texts.preview_reopen }}</button>
          <button v-else class="ui small primary button" type="button" @click="emit('ask', texts.preview_ask_start_text)">{{ texts.preview_ask_again }}</button>
        </div>
      </div>
      <div v-else-if="unreachable" v-show="!outputOpen" class="agent-preview-empty" role="status">
        <span class="agent-preview-big"><SvgIcon name="anorak-no-connection" :size="20"/></span>
        <strong>{{ texts.preview_unreachable_title }}</strong>
        <p>{{ texts.preview_unreachable_text }}</p>
        <div class="agent-preview-acts"><button class="ui small basic button" type="button" @click="reconnect">{{ texts.preview_reconnect }}</button></div>
      </div>
      <div v-else v-show="!outputOpen" ref="viewEl" class="agent-preview-view" :class="{phone: phone && !full}">
        <div v-if="error" class="agent-preview-empty">
          <p>{{ texts[`preview_error_${error}`] ?? texts.preview_error }}</p>
          <button class="ui small basic button" type="button" @click="load">{{ texts.preview_try_again }}</button>
        </div>
        <iframe
          v-else-if="src" ref="frameEl" class="agent-preview-frame" :src="src" @load="frameLoaded" :title="pageTitle || format(texts.preview_frame_title, port)" referrerpolicy="no-referrer"
          sandbox="allow-scripts allow-same-origin allow-forms allow-popups allow-modals allow-downloads"
        />
        <span v-if="phone && !full && !error" class="agent-preview-size">{{ phoneWidth }} × {{ viewHeight - 14 }}</span>
      </div>
      <div v-if="!problem && full && canType" class="agent-preview-foot full">
        <button class="agent-preview-ask" type="button" :disabled="!src || asking || outputOpen" :aria-busy="asking" @click="askPage"><SvgIcon name="octicon-comment" :size="14"/> {{ texts.preview_ask_page }}</button>
      </div>
      <div v-else-if="!problem" class="agent-preview-foot">
        <span class="agent-live" aria-hidden="true"/>
        <span class="agent-preview-foot-text">
          {{ texts[stopping ? 'preview_stopping' : 'preview_live_from'] }} · <span class="tw-font-mono">localhost:{{ port }}</span><template v-if="terminalApp"> · {{ texts.preview_from_terminal }}</template>
        </span>
        <button v-if="canType" class="agent-preview-ask" type="button" :disabled="!src || asking || outputOpen" :aria-busy="asking" @click="askPage"><SvgIcon name="octicon-comment" :size="14"/> {{ texts.preview_ask_page }}</button>
      </div>
    </template>
  </div>
</template>

<style scoped>
.agent-preview { /* the mockup's .pv */
  display: flex;
  flex-direction: column;
  flex: 1;
  min-height: 0;
  overflow: hidden;
  border: 1px solid var(--color-secondary);
  border-radius: 8px;
  background: var(--color-box-body);
}

.agent-preview-problem {
  background: var(--color-body);
}

.agent-preview-empty {
  display: flex;
  flex: 1;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 26px 22px;
  text-align: center;
  color: var(--color-text-light-2);
}

.agent-preview-problem .agent-preview-empty { /* the mockup's .states: a long line of output scrolls in its box */
  min-height: 0;
  overflow-y: auto;
  justify-content: safe center;
  padding: 18px 16px;
}

.agent-preview-empty strong {
  color: var(--color-text);
  font-size: 14px;
}

.agent-preview-empty p {
  max-width: 400px;
  margin: 0;
}

.agent-preview-big {
  display: grid;
  flex: none;
  place-items: center;
  width: 40px;
  height: 40px;
  border-radius: 10px;
  background: var(--color-box-header);
  color: var(--color-text-light-2);
}

.agent-preview-log { /* the mockup's .log */
  flex: 0 1 auto;
  align-self: stretch;
  min-height: 64px;
  margin: 2px 0;
  padding: 6px 8px;
  overflow: auto;
  border: 1px solid var(--color-secondary);
  border-radius: 6px;
  font: 11px/1.5 var(--fonts-monospace);
  text-align: left;
  white-space: pre;
}

.agent-preview-output-head {
  display: flex;
  flex: none;
  align-items: center;
  gap: 10px;
  padding: 7px 8px;
  border-bottom: 1px solid var(--color-secondary);
}

.agent-preview-output-head strong {
  flex: 1;
  min-width: 0;
}

.agent-preview-output-head .ui.button {
  margin: 0;
}

.agent-preview-output {
  flex: 1;
  min-height: 0;
  margin: 0;
  padding: 8px 10px;
  overflow: auto;
  font: 11px/1.5 var(--fonts-monospace);
  white-space: pre;
}

.agent-preview-acts {
  display: flex;
  flex-wrap: wrap;
  justify-content: center;
  gap: 8px;
  margin-top: 6px;
}

.agent-preview-acts .ui.button {
  margin: 0;
}

.agent-preview-small {
  margin-top: 6px !important; /* after the buttons, as the mockup's */
  font-size: 12px;
}

.agent-preview-link {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-primary);
  font: inherit;
  cursor: pointer;
}

.agent-preview-link:hover {
  text-decoration: underline;
}

.agent-preview-bar {
  display: flex;
  flex: none;
  align-items: center;
  gap: 6px;
  padding: 6px 8px;
  border-bottom: 1px solid var(--color-secondary);
}

.agent-preview-port {
  position: relative;
  display: inline-flex;
  flex: none;
  align-items: center;
  gap: 6px;
  padding: 4px 8px;
  border: 1px solid var(--color-secondary-dark-1);
  border-radius: 6px;
  background: var(--color-box-header);
  font-size: 12px;
  white-space: nowrap;
}

.agent-preview-port select { /* the pill is the list: the native one, without its own look */
  appearance: none;
  padding: 0 12px 0 0;
  border: 0;
  background: none;
  color: inherit;
  font: inherit;
  cursor: pointer;
}

.agent-preview-caret {
  position: absolute;
  right: 8px;
  font-size: 8px;
  color: var(--color-text-light-3);
  pointer-events: none;
}

.agent-preview-path {
  flex: 1;
  min-width: 0;
  padding: 4px 8px;
  border: 1px solid var(--color-secondary-dark-1);
  border-radius: 6px;
  background: var(--color-body);
  color: var(--color-text);
  font: 12px var(--fonts-monospace);
}

.agent-preview-path.was { /* the page that was open */
  overflow: hidden;
  color: var(--color-text-light-3);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.agent-preview-path.error {
  border-color: var(--color-red);
}

.agent-preview-ib {
  display: grid;
  flex: none;
  place-items: center;
  width: 26px;
  height: 26px;
  padding: 0;
  border: 0;
  border-radius: 6px;
  background: none;
  color: var(--color-text-light-2);
  cursor: pointer;
}

.agent-preview-ib:hover {
  background: var(--color-hover);
  color: var(--color-text);
}

.agent-preview-widths {
  display: inline-flex;
  flex: none;
  overflow: hidden;
  border: 1px solid var(--color-secondary-dark-1);
  border-radius: 6px;
}

.agent-preview-widths .agent-preview-ib {
  width: 28px;
  height: 24px;
  border-radius: 0;
}

.agent-preview-widths .agent-preview-ib[aria-pressed="true"] {
  background: var(--color-box-header);
  color: var(--color-text);
}

.agent-preview-more {
  position: relative;
  flex: none;
}

.agent-preview-menu {
  position: absolute;
  z-index: 10;
  top: calc(100% + 4px);
  right: 0;
  min-width: 220px;
  margin: 0;
  padding: 4px 0;
  border: 1px solid var(--color-secondary);
  border-radius: 6px;
  background: var(--color-menu);
  box-shadow: 0 6px 18px var(--color-shadow);
  list-style: none;
}

.agent-preview-menu button,
.agent-preview-menu-note {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 7px 12px;
  border: 0;
  background: none;
  color: var(--color-text);
  font-size: 13px;
  text-align: left;
  white-space: nowrap;
}

.agent-preview-menu button:hover:not(:disabled) {
  background: var(--color-hover);
}

.agent-preview-menu button:disabled,
.agent-preview-menu-note {
  color: var(--color-text-light-3);
}

.agent-preview-view {
  position: relative;
  flex: 1;
  min-height: 0;
  overflow: hidden;
}

.agent-preview-view.phone {
  display: flex;
  justify-content: center;
  padding-top: 14px;
}

.agent-preview-frame {
  display: block;
  width: 100%;
  height: 100%;
  border: 0;
  background: var(--color-white); /* the app's own page, until it paints */
}

.agent-preview-view.phone .agent-preview-frame {
  flex: none;
  width: 375px;
  border: 1px solid var(--color-secondary-dark-1);
  border-bottom: 0;
  border-radius: 14px 14px 0 0;
}

.agent-preview-size {
  position: absolute;
  right: 8px;
  bottom: 8px;
  padding: 1px 6px;
  border-radius: 4px;
  background: rgba(0, 0, 0, .7);
  color: var(--color-white);
  font-size: 11px;
}

.agent-preview-foot {
  display: flex;
  flex: none;
  align-items: center;
  gap: 8px;
  padding: 6px 8px;
  border-top: 1px solid var(--color-secondary);
  color: var(--color-text-light-2);
  font-size: 12px;
}

.agent-preview-foot-text {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.agent-preview.full { /* the mockup's .phone .pv: the whole screen */
  border: 0;
  border-radius: 0;
}

.agent-preview.full .agent-preview-bar {
  padding: 9px 8px;
}

.agent-preview-chat { /* the mockup's .btn.sm */
  display: inline-flex;
  flex: none;
  align-items: center;
  gap: 6px;
  padding: 3px 8px;
  border: 1px solid var(--color-secondary-dark-1);
  border-radius: 6px;
  background: var(--color-box-body);
  color: var(--color-text);
  font-size: 12px;
  white-space: nowrap;
}

.agent-preview-chat:hover {
  background: var(--color-hover);
}

.agent-preview-foot.full { /* the mockup's .phone .pvfoot */
  padding: 10px 12px 14px;
}

.agent-preview-foot.full .agent-preview-ask {
  flex: 1;
  justify-content: center;
  padding: 9px;
}

@media (pointer: coarse) { /* at least 32px to tap */
  .agent-preview.full :is(.agent-preview-ib, .agent-preview-chat, .ui.button, .agent-preview-port, .agent-preview-path, .agent-preview-menu button) {
    min-width: 32px;
    min-height: 32px;
  }
}
</style>
