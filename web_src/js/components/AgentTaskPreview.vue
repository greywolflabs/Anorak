<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, shallowRef, useId, useTemplateRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentTaskPicture, {type DrawnFrame} from './AgentTaskPicture.vue';
import {GET, POST} from '../modules/fetch.ts';
import {showErrorToast} from '../modules/toast.ts';
import {copyToClipboardWithFeedback} from '../modules/clipboard.ts';
import {terminalRetryDelay} from '../features/agents/terminal-connection.ts';
import {PassGate, appAddress, barPorts, crashLines, crashText, fenced, firstPath, idleTime, keptPort, lookEvery, phoneWidth, previewView, stillServes, stoppedText, validPath, type TaskApp, type TaskPreview} from '../features/agents/task-preview.ts';
import {codePath, fromPage, namedPath, pictureThumb, type PageQuestion, type ToPage} from '../features/agents/preview-messages.ts';
import {newIdempotencyKey} from '../features/agents/idempotency.ts';
import {PictureConnection, cleanFileName, fileSize, maxPictureFile, pictureView, type BrowserReport, type PictureAt, type PictureChooser, type PictureDownload, type PictureState, type PictureWindow, type TicketAnswer} from '../features/agents/preview-stream.ts';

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
const real = defineModel<boolean>('real', {default: false}); // the Real page rather than the picture, kept per task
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
const unreachable = computed(() => view.value === 'app' && (error.value === 'host_unreachable' || picture.value && picState.value === 'unreachable'));
const problem = computed(() => ['crashed', 'stopped'].includes(view.value) || unreachable.value);
const barred = computed(() => ['crashed', 'stopped'].includes(view.value) || (view.value === 'app' && Boolean(port.value))); // the states with the bar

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

// the live picture from the agent host's preview browser (docs/anorak/agents.md, "The panel (step 4)"), or, on a server
// with a preview domain, the Real page in a frame once the driver chose it
const realPage = computed(() => Boolean(props.preview.real_page));
const picture = computed(() => !(realPage.value && real.value));
const realHost = shallowRef(''); // the Real page's address, which the foot names
const picState = shallowRef<PictureState>('opening');
const picCode = shallowRef('');
const cantShow = shallowRef<{browser?: BrowserReport | null, upgrade?: boolean}>({});
const frame = shallowRef<DrawnFrame | null>(null);
const cursor = shallowRef('default');
const history = shallowRef({back: false, forward: false});
const pageLoading = shallowRef(false);
const keyboard = shallowRef(false); // the picture has it
const touching = shallowRef(window.matchMedia('(pointer: coarse)').matches); // offers the Keyboard button
const leaveId = useId();
const pictureEl = useTemplateRef<InstanceType<typeof AgentTaskPicture>>('pictureEl');
let conn: PictureConnection | null = null;
// what the app made (drawing D): the newest download not saved yet, the newest window held, and a file picker that
// couldn't open the person's own by itself
const download = shallowRef<PictureDownload | null>(null);
const newWindow = shallowRef<PictureWindow | null>(null);
const chooser = shallowRef<PictureChooser | null>(null);
const choosing = shallowRef(false); // the picker waits for Choose a file
const fileInput = useTemplateRef<HTMLInputElement>('fileInput');
let copied = ''; // text the app copied, for the person's clipboard on their next click or key in the picture
let picPath = '/'; // the app's last own path, which a new ticket opens at
let openWhenSized = false;
let openFresh = false; // what waits for the size forgets the tab there was
const atApp = computed(() => view.value === 'app' && Boolean(port.value) && showing.value);
const picOpening = computed(() => picture.value && atApp.value && !frame.value && ['opening', 'reconnecting'].includes(picState.value));
const picNoBrowser = computed(() => picture.value && atApp.value && picState.value === 'no_browser');
const picFailed = computed(() => picture.value && ['busy', 'error', 'ended', 'wrong_address', 'signed_out'].includes(picState.value));
const quiet = computed(() => picOpening.value || picNoBrowser.value); // drawing C: the bar and the state, no foot
const pageShown = computed(() => (picture.value ? Boolean(frame.value) && !picFailed.value : Boolean(src.value)));
const picView = computed(() => {
  const side = phone.value && !props.full;
  return pictureView(side ? phoneWidth : viewWidth.value, side ? viewHeight.value - 1 : viewHeight.value, window.devicePixelRatio, asPhone.value); // the phone's frame has a top border
});
const pictureLabel = computed(() => (pageTitle.value ? format(props.texts.preview_picture_label, pageTitle.value, shownPath.value) : format(props.texts.preview_picture_label_path, shownPath.value)));
const cantShowText = computed(() => {
  const state = cantShow.value.browser?.state ?? 'old';
  if (['unsupported', 'failed'].includes(state)) return {text: props.texts[`preview_cant_show_${state}`], command: ''};
  if (cantShow.value.upgrade) return {text: props.texts.preview_cant_show_upgrade, command: 'curl -fsSL https://anorak.sh/install | sudo bash'};
  if (state === 'no_libraries') return {text: format(props.texts.preview_cant_show_libraries, cantShow.value.browser!.detail ?? ''), command: ''};
  return {text: props.texts.preview_cant_show_machine, command: 'sudo anorak agent-runner preview-browser-setup'};
});

// what a screen reader hears as the panel's state changes
const announced = computed(() => {
  if (view.value === 'crashed') return props.texts.preview_crashed_title;
  if (view.value === 'stopped') return props.texts[props.app!.state === 'exited' ? 'preview_ended_title' : 'preview_stopped_title'];
  if (unreachable.value) return props.texts.preview_unreachable_title;
  if (picNoBrowser.value) return props.texts.preview_cant_show_title;
  if (picOpening.value) return props.texts.preview_opening_title;
  if (choosing.value) return props.texts.preview_chooser;
  if (newWindow.value) return windowLine.value.join(newWindow.value.path || newWindow.value.url);
  if (download.value) return `${downloadLine.value.before}${download.value.name}${downloadLine.value.after}`;
  return '';
});
const pictureFailure = computed(() => {
  if (picState.value === 'wrong_address') return props.texts.preview_wrong_address;
  if (picState.value === 'signed_out') return props.texts.preview_signed_out;
  return props.texts[`preview_error_${picCode.value}`] ?? props.texts.preview_error;
});

// the tab's picture of this task, kept so a reload of the page comes back to the same tab of the host's browser
const picKey = () => `agents-preview-pic:${props.taskUrl}`;
function keptPic(): string {
  try {
    const kept = JSON.parse(sessionStorage.getItem(picKey()) ?? 'null');
    return kept?.port === port.value && typeof kept.pic === 'string' ? kept.pic : '';
  } catch {
    return ''; // no storage, or something else's value: a new tab
  }
}
function keepPic(value: {port: number, pic: string} | null) {
  try {
    if (value) sessionStorage.setItem(picKey(), JSON.stringify(value));
    else sessionStorage.removeItem(picKey());
  } catch {} // without storage a reload opens a new tab
}
async function askTicket(pic: string): Promise<TicketAnswer> {
  const v = picView.value, asked = port.value, mine = conn;
  const resp = await POST(`${props.taskUrl}/preview/ticket`, {data: new URLSearchParams({
    port: String(asked), path: picPath, width: String(v.width), height: String(v.height), ratio: String(v.ratio),
    ...(v.phone && {phone: 'true'}), ...(pic && {pic}),
  })});
  const body = await resp.json().catch(() => ({}));
  if (resp.ok && body.ticket) {
    if (conn === mine && port.value === asked) keepPic({port: asked, pic: body.pic}); // not one the panel moved on from
    return {ticket: body.ticket, pic: body.pic};
  }
  return {code: body.error ?? 'error', browser: body.browser, upgrade: body.upgrade === true};
}
function pictureUrl(ticket: string): string {
  const url = new URL(`${props.taskUrl}/preview/picture`, window.location.href);
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
  url.searchParams.set('ticket', ticket);
  return url.href;
}
function setFrame(next: DrawnFrame | null) {
  const old = frame.value;
  frame.value = next;
  old?.bitmap.close();
}
function pictureConnection(): PictureConnection {
  if (conn) return conn;
  const c: PictureConnection = new PictureConnection({
    ticket: askTicket,
    socketUrl: pictureUrl,
    onState: (state, code, answer) => {
      picState.value = state;
      picCode.value = code;
      if (state === 'no_browser') cantShow.value = answer && 'code' in answer ? {browser: answer.browser, upgrade: answer.upgrade} : {};
      if (state === 'ended') emit('refresh'); // the app ended, or someone else drives now: the journal says which
    },
    onFrame: async (f, drawn) => {
      try {
        const bitmap = await createImageBitmap(new Blob([f.image], {type: 'image/jpeg'}));
        if (conn !== c) { // closed while it decoded
          bitmap.close();
          return;
        }
        setFrame({bitmap, width: f.width, height: f.height});
      } catch {} // a frame that doesn't decode is skipped
      drawn();
    },
    onMessage: (m) => {
      if (m.t === 'at') pictureAt(m.at);
      else if (m.t === 'cursor') cursor.value = m.cursor;
      else if (m.t === 'loading') pageLoading.value = m.on;
      else if (m.t === 'copied') copyLater(m.text);
      else if (m.t === 'download') download.value = m.download;
      else if (m.t === 'window') newWindow.value = m.window;
      else openChooser(m.chooser);
    },
  });
  c.pic = keptPic();
  conn = c;
  return c;
}
function pictureAt(at: PictureAt) {
  if (at.path) picPath = at.path;
  pageAt(at.path || at.url, at.title);
  history.value = {back: at.back, forward: at.forward};
}
// copyLater puts what the app copied on the person's clipboard: now when their click or key in the picture still
// allows it, else at the next one; a write the browser refuses waits for the next one too
function copyLater(text: string) {
  copied = text;
  if (navigator.userActivation?.isActive) writeCopied();
}
function writeCopied() {
  if (!copied) return;
  const text = copied;
  navigator.clipboard.writeText(text).then(() => {
    if (copied === text) copied = '';
  }, () => {});
}

const pictureFiles = () => `${props.taskUrl}/preview/picture/${conn?.pic ?? ''}`;
const downloadUrl = computed(() => (download.value ? `${pictureFiles()}/download/${download.value.id}` : ''));
const downloadLine = computed(() => {
  const [before, after] = props.texts.preview_downloaded.split('%[1]s');
  return {before, after: after.replace('%[2]s', () => fileSize(download.value?.size ?? 0))};
});
const windowLine = computed(() => props.texts.preview_new_window.split('%s'));
function showWindow() {
  if (newWindow.value) sendPicture({t: 'show_window', id: newWindow.value.id});
  newWindow.value = null;
}

// openChooser opens the person's own file picker for the app's: at once when the click that opened the app's still
// allows it, else from Choose a file
function openChooser(c: PictureChooser) {
  chooser.value = c;
  choosing.value = false;
  const input = fileInput.value!;
  input.value = '';
  input.accept = c.accept;
  input.multiple = c.multiple;
  try {
    if ('showPicker' in input) input.showPicker();
    else (input as HTMLInputElement).click();
  } catch {
    choosing.value = true; // the browser wants a click of the person's
  }
}
function chooseFile() {
  choosing.value = false;
  fileInput.value!.click();
}
function cancelChooser() {
  if (chooser.value) sendPicture({t: 'chooser', id: chooser.value.id, files: []});
  chooser.value = null;
  choosing.value = false;
}
// uploadChosen sends the chosen files up, one by one, and gives the app's picker the ones that went
async function uploadChosen() {
  const c = chooser.value, files = Array.from(fileInput.value!.files ?? []).slice(0, c?.multiple ? 16 : 1);
  if (!c) return;
  chooser.value = null;
  const ids: string[] = [];
  let failed = '';
  for (const file of files) {
    if (file.size > maxPictureFile) {
      failed = 'too_big';
      continue;
    }
    const url = `${pictureFiles()}/upload?${new URLSearchParams({chooser: c.id, name: cleanFileName(file.name)})}`;
    try {
      const resp = await POST(url, {body: file, headers: {'content-type': 'application/octet-stream'}});
      const body = await resp.json().catch(() => ({}));
      if (resp.ok && body.id) ids.push(body.id);
      else failed = body.error ?? 'error';
    } catch {
      failed = 'error';
    }
  }
  if (failed) showErrorToast(props.texts[`preview_upload_${failed}`] ?? props.texts.preview_upload_error);
  sendPicture({t: 'chooser', id: c.id, files: ids});
}

// openPicture opens the port's picture, coming back to the tab there is unless fresh, once the view has its size
function openPicture(fresh = false) {
  if (!port.value) return;
  if (fresh) {
    setFrame(null);
    cursor.value = 'default';
  }
  if (!viewWidth.value || !viewHeight.value) {
    openWhenSized = true;
    openFresh ||= fresh;
    return;
  }
  const again = fresh || openFresh;
  openWhenSized = openFresh = false;
  pictureConnection().open(again);
}
function closePicture(keep = false) {
  if (!keep) keepPic(null);
  conn?.dispose();
  conn = null;
  openWhenSized = openFresh = false;
  setFrame(null);
  picState.value = 'opening';
  keyboard.value = false;
  download.value = newWindow.value = chooser.value = null;
  choosing.value = false;
  copied = '';
}
function sendPicture(m: Record<string, unknown>) {
  conn?.send(m);
}
let viewTimer: ReturnType<typeof setTimeout> | undefined;
let sentView = '';
watch(picView, (v) => {
  if (openWhenSized && viewWidth.value && viewHeight.value) openPicture();
  clearTimeout(viewTimer);
  viewTimer = setTimeout(() => {
    const key = JSON.stringify(v);
    if (key === sentView || !conn?.live) return;
    sentView = key;
    sendPicture({t: 'view', ...v});
  }, 150);
});
watch(frame, (f, old) => { // a new viewing's first frame: what it was opened at is what it has
  if (f && !old) sentView = JSON.stringify(picView.value);
});
function showRealPage() {
  if (menuOpen.value) closeMenu();
  if (!picture.value) return;
  closePicture();
  real.value = true;
  loadFrame();
}
function showPicture() {
  if (menuOpen.value) closeMenu();
  if (picture.value) return;
  frameGate.next();
  forgetPage();
  clearTimeout(retryTimer);
  error.value = src.value = '';
  real.value = false;
  picPath = shownPath.value; // the picture opens where the frame was
  openPicture(true);
}

async function askPass(tab: boolean): Promise<{url?: string, code?: string}> {
  const resp = await POST(`${props.taskUrl}/preview`, {data: new URLSearchParams({port: String(port.value), path: shownPath.value, ...(tab && {tab: 'true'})})});
  const body = await resp.json().catch(() => ({}));
  return resp.ok ? {url: body.url} : {code: body.error ?? 'error'};
}

// load opens the app: its picture, or the real page in a frame after Show the real page instead
function load() {
  if (picture.value) openPicture();
  else loadFrame();
}

// loadFrame asks a fresh pass for the frame: an answer that comes after something newer was asked is dropped
async function loadFrame() {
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
  realHost.value = new URL(answer.url!).host;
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
  let at: string, png: Blob | null;
  if (picture.value) { // the preview browser's own picture of its tab
    at = shownPath.value;
    png = await (conn?.capture() ?? null);
  } else {
    const drawn = new Promise<{at: string, png: Blob | null}>((resolve) => { drawing = (at, png) => resolve({at, png}) });
    askPicture();
    ({at, png} = await drawn);
    clearTimeout(drawingTimer);
    drawing = undefined;
    nonces.picture = '';
  }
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
  conn?.leave(); // the host keeps its tab a minute for the panel to come back
  keyboard.value = false;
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
    closePicture(!old?.[1]); // only a new run forgets the picture: the page first sees none, then the run it reloaded on
    picPath = shownPath.value;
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
  if (full === wasFull || !shown || !wasShown || picture.value) return; // a picture only draws its last frame again
  unload();
  load();
});
watch(ports, (now) => { // the port shown stopped listening
  const next = keptPort(port.value, now);
  if (next === port.value) return;
  port.value = next;
  closePicture();
  picPath = '/';
  if (!next) unload(); // none listens now: one coming back, even the same, loads afresh
  else if (showing.value) load();
});

function pickPort(e: Event) {
  port.value = Number((e.target as HTMLSelectElement).value);
  path.value = shownPath.value = picPath = '/';
  closePicture();
  load();
}
const pathBad = shallowRef(false);
function goPath() {
  const p = path.value.trim() || '/';
  pathBad.value = !validPath(p);
  if (pathBad.value) return;
  path.value = shownPath.value = p;
  typing = false;
  if (picture.value && conn?.live) {
    sendPicture({t: 'go', path: p});
    return;
  }
  picPath = p;
  if (picture.value) closePicture();
  load();
}
function reload() { // a fresh pass, never the frame's first address again
  if (outputOpen.value) readOutput();
  if (view.value === 'app' && picture.value && conn?.live) {
    sendPicture({t: 'reload'});
    return;
  }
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
function goHistory(t: 'back' | 'forward') {
  closeMenu();
  sendPicture({t});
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
  const loadedSrc = src.value; // each load's own address
  const resp = await POST(`${props.taskUrl}/preview/look`).catch(() => null); // a missed one only brings the idle stop nearer
  const code = resp && !resp.ok ? (await resp.json().catch(() => ({}))).error : '';
  if (src.value !== loadedSrc) return; // it says nothing of the page loaded since
  if (!showing.value || !loadedSrc || picture.value || code !== 'host_unreachable') { // a picture's own socket says the host is gone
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
  clearTimeout(viewTimer);
  closePicture(true);
  viewObserver.disconnect();
  for (const gate of [frameGate, askGate, tailGate, outputGate]) gate.next();
});
</script>

<template>
  <div class="agent-preview" :class="{'agent-preview-problem': problem || quiet, full}">
    <span class="tw-sr-only" role="status">{{ announced }}</span>
    <div v-if="full && !barred" class="agent-preview-bar">
      <button ref="chatButton" class="agent-preview-chat" type="button" :title="texts.preview_chat_title" @click="emit('chat')"><SvgIcon name="octicon-chevron-left"/>{{ texts.preview_chat }}</button>
    </div>
    <div v-if="view === 'off'" class="agent-preview-empty">
      <span class="agent-preview-big"><SvgIcon name="octicon-globe" :size="20"/></span>
      <strong role="heading" aria-level="3">{{ texts.preview_off_title }}</strong>
      <p>{{ texts[`preview_off_${preview.off}`] }}</p>
    </div>
    <div v-else-if="view === 'lock'" class="agent-preview-empty">
      <span class="agent-preview-big"><SvgIcon name="octicon-lock" :size="20"/></span>
      <strong role="heading" aria-level="3">{{ format(texts.preview_only_title, driverName) }}</strong>
      <p>{{ format(texts.preview_only_text, driverName) }}</p>
      <p class="agent-preview-small">{{ format(texts.preview_only_hint, driverName) }}</p>
    </div>
    <div v-else-if="view === 'none'" class="agent-preview-empty">
      <span class="agent-preview-big"><SvgIcon name="octicon-globe" :size="20"/></span>
      <strong role="heading" aria-level="3">{{ texts.preview_none_title }}</strong>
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
      <strong role="heading" aria-level="3">{{ texts.preview_no_port_title }}</strong>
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
        <span v-if="realPage && !full" class="agent-preview-modes" role="group" :aria-label="texts.preview_view">
          <button type="button" :aria-pressed="picture" @click="showPicture">{{ texts.preview_picture }}</button>
          <button type="button" :aria-pressed="!picture" @click="showRealPage">{{ texts.preview_real }}</button>
        </span>
        <span v-if="!full" class="agent-preview-widths" role="group" :aria-label="texts.preview_width">
          <button class="agent-preview-ib" type="button" :aria-pressed="phone" :aria-label="texts.preview_phone" :data-tooltip-content="texts.preview_phone" @click="phone = true"><SvgIcon name="octicon-device-mobile"/></button>
          <button class="agent-preview-ib" type="button" :aria-pressed="!phone" :aria-label="texts.preview_computer" :data-tooltip-content="texts.preview_computer" @click="phone = false"><SvgIcon name="octicon-device-desktop"/></button>
        </span>
        <button v-if="!full && !picture" class="agent-preview-ib" type="button" :aria-label="texts.preview_new_tab" :data-tooltip-content="texts.preview_new_tab" @click="openTab"><SvgIcon name="octicon-link-external"/></button>
        <button
          v-if="picture && frame && touching" class="agent-preview-chat" type="button" :aria-pressed="keyboard"
          @mousedown.prevent @click="pictureEl?.toggleKeyboard()"
        >
          {{ texts.preview_keyboard }}
        </button>
        <span ref="menuRoot" class="agent-preview-more" @keydown.esc="menuOpen && escapeMenu($event)">
          <button ref="menuButton" class="agent-preview-ib" type="button" :aria-label="texts.preview_more" :aria-expanded="menuOpen" :aria-controls="menuId" @click="menuOpen = !menuOpen"><SvgIcon name="octicon-kebab-horizontal"/></button>
          <ul v-if="menuOpen" :id="menuId" class="agent-preview-menu">
            <li v-if="realPage && full">
              <button v-if="picture" type="button" @click="showRealPage"><SvgIcon name="octicon-browser"/> {{ texts.preview_show_real }}</button>
              <button v-else type="button" @click="showPicture"><SvgIcon name="octicon-image"/> {{ texts.preview_show_picture }}</button>
            </li>
            <template v-if="picture">
              <li><button type="button" :disabled="!history.back || !pageShown" @click="goHistory('back')"><SvgIcon name="octicon-arrow-left"/> {{ texts.preview_back }}</button></li>
              <li><button type="button" :disabled="!history.forward || !pageShown" @click="goHistory('forward')"><SvgIcon name="octicon-arrow-right"/> {{ texts.preview_forward }}</button></li>
            </template>
            <li v-if="terminalApp"><span class="agent-preview-menu-note">{{ texts.preview_stop_terminal }}</span></li>
            <li v-else><button type="button" :disabled="stopping" @click="stopApp"><SvgIcon name="octicon-square-fill"/> {{ texts[stopping ? 'preview_stopping' : 'preview_stop'] }}</button></li>
            <li v-if="!terminalApp"><button type="button" @click="openOutput"><SvgIcon name="octicon-log"/> {{ texts.preview_show_output }}</button></li>
            <li><button type="button" @click="copyAddress"><SvgIcon name="octicon-copy"/> {{ texts.preview_copy_address }}</button></li>
          </ul>
        </span>
      </div>
      <div v-if="keyboard && !outputOpen" :id="leaveId" class="agent-preview-leave">
        <span>{{ texts.preview_leave_hint }}</span>
        <button class="agent-preview-chat" type="button" @mousedown.prevent @click="pictureEl?.release()">{{ texts.preview_leave }}</button>
      </div>
      <template v-if="picture && !outputOpen">
        <div v-if="download" class="agent-preview-strip">
          <SvgIcon class="agent-preview-strip-icon" name="octicon-paperclip" :size="14"/>
          <span>{{ downloadLine.before }}<b>{{ download.name }}</b>{{ downloadLine.after }}</span>
          <a class="agent-preview-plain sm" :href="downloadUrl" download @click="download = null">{{ texts.preview_save }}</a>
        </div>
        <div v-if="newWindow" class="agent-preview-strip">
          <SvgIcon class="agent-preview-strip-icon" name="octicon-link-external" :size="14"/>
          <span>{{ windowLine[0] }}<span class="agent-preview-mono">{{ newWindow.path || newWindow.url }}</span>{{ windowLine[1] }}</span>
          <button class="agent-preview-plain sm" type="button" @click="showWindow">{{ texts.preview_show_window }}</button>
        </div>
        <div v-if="choosing" class="agent-preview-strip">
          <SvgIcon class="agent-preview-strip-icon" name="octicon-upload" :size="14"/>
          <span>{{ texts.preview_chooser }}</span>
          <button class="agent-preview-plain sm" type="button" @click="cancelChooser">{{ texts.cancel }}</button>
          <button class="agent-preview-plain sm" type="button" @click="chooseFile">{{ texts.preview_choose_file }}</button>
        </div>
      </template>
      <input ref="fileInput" type="file" class="tw-sr-only" tabindex="-1" aria-hidden="true" @change="uploadChosen" @cancel="cancelChooser">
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
        <strong role="heading" aria-level="3">{{ texts.preview_crashed_title }}</strong>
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
        <strong role="heading" aria-level="3">{{ texts[app!.state === 'exited' ? 'preview_ended_title' : 'preview_stopped_title'] }}</strong>
        <p>{{ stopped }}</p>
        <div v-if="preview.reopen || canAsk" class="agent-preview-acts">
          <button v-if="preview.reopen" class="ui small primary button" type="button" :disabled="reopening" @click="reopen">{{ texts.preview_reopen }}</button>
          <button v-else class="ui small primary button" type="button" @click="emit('ask', texts.preview_ask_start_text)">{{ texts.preview_ask_again }}</button>
        </div>
      </div>
      <div v-else-if="unreachable" v-show="!outputOpen" class="agent-preview-empty">
        <span class="agent-preview-big"><SvgIcon name="anorak-no-connection" :size="20"/></span>
        <strong role="heading" aria-level="3">{{ texts.preview_unreachable_title }}</strong>
        <p>{{ texts.preview_unreachable_text }}</p>
        <div class="agent-preview-acts"><button class="ui small basic button" type="button" @click="reconnect">{{ texts.preview_reconnect }}</button></div>
      </div>
      <div v-else-if="picNoBrowser" v-show="!outputOpen" class="agent-preview-empty">
        <span class="agent-preview-big"><SvgIcon name="octicon-alert" :size="20"/></span>
        <strong role="heading" aria-level="3">{{ texts.preview_cant_show_title }}</strong>
        <p>{{ cantShowText.text }}</p>
        <div v-if="cantShowText.command" class="agent-preview-cmd">{{ cantShowText.command }}</div>
        <div v-if="realPage" class="agent-preview-acts"><button class="agent-preview-plain" type="button" @click="showRealPage">{{ texts.preview_real_page }}</button></div>
      </div>
      <div v-else v-show="!outputOpen" ref="viewEl" class="agent-preview-view" :class="{phone: phone && !full, quiet: picOpening}" :aria-busy="picture && pageLoading">
        <div v-if="picture && picFailed" class="agent-preview-empty">
          <p>{{ pictureFailure }}</p>
          <button v-if="picState !== 'signed_out'" class="ui small basic button" type="button" @click="openPicture(true)">{{ texts.preview_try_again }}</button>
        </div>
        <div v-else-if="picOpening" class="agent-preview-empty">
          <span class="agent-preview-spin" aria-hidden="true"/>
          <strong role="heading" aria-level="3">{{ texts.preview_opening_title }}</strong>
          <p>{{ texts.preview_opening_text }}</p>
        </div>
        <AgentTaskPicture
          v-else-if="picture && frame" ref="pictureEl" class="agent-preview-picture" :frame="frame" :width="picView.width" :height="picView.height" :label="pictureLabel"
          :described-by="leaveId" :cursor="cursor" :send="sendPicture" @keyboard="keyboard = $event" @touched="touching = true" @gesture="writeCopied"
        />
        <div v-else-if="!picture && error" class="agent-preview-empty">
          <p>{{ texts[`preview_error_${error}`] ?? texts.preview_error }}</p>
          <button class="ui small basic button" type="button" @click="load">{{ texts.preview_try_again }}</button>
        </div>
        <iframe
          v-else-if="!picture && src" ref="frameEl" class="agent-preview-frame" :src="src" @load="frameLoaded" :title="pageTitle || format(texts.preview_frame_title, port)" referrerpolicy="no-referrer"
          sandbox="allow-scripts allow-same-origin allow-forms allow-popups allow-modals allow-downloads"
        />
        <span v-if="phone && !full && !error" class="agent-preview-size">{{ phoneWidth }} × {{ viewHeight - 14 }}</span>
      </div>
      <div v-if="!problem && !quiet && full && canType" class="agent-preview-foot full">
        <button class="agent-preview-ask" type="button" :disabled="!pageShown || asking || outputOpen" :aria-busy="asking" @click="askPage"><SvgIcon name="octicon-comment" :size="14"/> {{ texts.preview_ask_page }}</button>
      </div>
      <div v-else-if="!problem && !quiet" class="agent-preview-foot">
        <span class="agent-live" aria-hidden="true"/>
        <span class="agent-preview-foot-text">
          {{ texts[stopping ? 'preview_stopping' : picture ? 'preview_live_picture' : 'preview_live_from'] }} · <span class="tw-font-mono">{{ !picture && realHost ? realHost : `localhost:${port}` }}</span><template v-if="terminalApp"> · {{ texts.preview_from_terminal }}</template>
        </span>
        <button v-if="canType" class="agent-preview-ask" type="button" :disabled="!pageShown || asking || outputOpen" :aria-busy="asking" @click="askPage"><SvgIcon name="octicon-comment" :size="14"/> {{ texts.preview_ask_page }}</button>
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
  font-weight: var(--font-weight-bold);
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

.agent-preview-spin { /* the mockup's .spin */
  width: 18px;
  height: 18px;
  border: 2px solid var(--color-secondary-dark-1);
  border-radius: 50%;
  animation: agent-preview-spin 1s linear infinite;
}

@keyframes agent-preview-spin {
  to {
    transform: rotate(360deg);
  }
}

@media (prefers-reduced-motion: reduce) {
  .agent-preview-spin {
    animation: none;
  }
}

.agent-preview-cmd { /* the mockup's .cmd */
  padding: 5px 8px;
  border: 1px solid var(--color-secondary);
  border-radius: 6px;
  font: 12px/1.45 var(--fonts-monospace);
}

.agent-preview-plain { /* the mockup's .btn */
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 5px 10px;
  border: 1px solid var(--color-secondary-dark-1);
  border-radius: 6px;
  background: var(--color-box-body);
  color: var(--color-text);
  font-size: 12.5px;
  line-height: 1.45;
  white-space: nowrap;
  cursor: pointer;
}

.agent-preview-plain:hover {
  background: var(--color-hover);
}

.agent-preview-leave, /* the mockup's .strip: the picture has the keyboard */
.agent-preview-strip { /* and what the app made, drawing D */
  display: flex;
  flex: none;
  align-items: center;
  gap: 8px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--color-secondary);
  background: var(--color-box-body);
  color: var(--color-text-light);
  font-size: 12px;
}

.agent-preview-leave span,
.agent-preview-strip > span {
  flex: 1;
  min-width: 0;
}

.agent-preview-strip-icon {
  color: var(--color-text-light-2);
}

.agent-preview-mono { /* the mockup's .mono */
  font-family: var(--fonts-monospace);
}

.agent-preview-plain.sm { /* the mockup's .btn.sm */
  padding: 3px 8px;
  font-size: 12px;
}

.agent-preview-view.phone .agent-preview-picture {
  box-sizing: content-box;
  border: 1px solid var(--color-secondary-dark-1);
  border-bottom: 0;
  border-radius: 14px 14px 0 0;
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

.agent-preview-modes { /* the mockup's .tseg */
  display: inline-flex;
  flex: none;
  overflow: hidden;
  border: 1px solid var(--color-secondary-dark-1);
  border-radius: 6px;
  font-size: 12px;
}

.agent-preview-modes button {
  padding: 3px 9px;
  line-height: 1.45; /* the mockup's body line-height, which buttons otherwise reset */
  border: 0;
  background: none;
  color: var(--color-text-light-2);
  cursor: pointer;
}

.agent-preview-modes button:hover {
  color: var(--color-text);
}

.agent-preview-modes button[aria-pressed="true"] {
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

.agent-preview-view.quiet { /* drawing C centres Opening the app */
  display: flex;
  flex-direction: column;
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
  background: rgb(255, 255, 255); /* the app's own page, until it paints */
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
  color: rgb(255, 255, 255); /* on its own black, in every theme */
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
