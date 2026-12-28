<script lang="ts" setup>
import {computed, onBeforeUnmount, onMounted, shallowRef, useId, useTemplateRef, type ShallowRef} from 'vue';
import {Terminal, type ITheme} from '@xterm/xterm';
import {FitAddon} from '@xterm/addon-fit';
import {WebLinksAddon} from '@xterm/addon-web-links';
import '@xterm/xterm/css/xterm.css';
import SvgIcon from './SvgIcon.vue';
import {TerminalConnection, type TerminalState} from '../features/agents/terminal-connection.ts';
import {clearTerminal, openTerminalLink, signInHints, terminalLines} from '../features/agents/terminal-screen.ts';
import {touchScreen} from '../features/agents/enter-sends.ts';
import {terminalShortcut} from '../features/agents/task-terminal.ts';

const props = defineProps<{
  socketUrl: string,
  task: string,
  signInUrl: string,
  texts: Record<string, string>,
  compact?: boolean, // a panel on a page rather than the page
  once?: boolean, // what it runs runs once: no attaching again after a first attachment, as for a sign-out
  hints?: boolean, // a sign-in: the one-time code and sign-in page it shows are offered beside the screen
  drawer?: boolean, // a drawer along the bottom of a page, which gives the screen its height
  where?: string, // where the shell is, said once connected
  branch?: string,
  noFocus?: boolean, // the first attachment leaves the keyboard where it is, as for a drawer a reload brings back
  focusFrom?: Element | null, // where the keyboard was when the person asked for it, if before this mounted
  quiet?: boolean, // the state's words are the parent's (the say slot), with nothing to reconnect to and no screen
}>();
const emit = defineEmits<{state: [TerminalState], leave: []}>(); // leave: Shift+Esc with no Reconnect to go to

const state = shallowRef<TerminalState>('connecting');
const hintId = useId(); // the drawer's bar has no room for the hint, so the input says it
const terminalScreen = useTemplateRef('terminalScreen') as Readonly<ShallowRef<HTMLDivElement>>;
const reconnectButton = useTemplateRef('reconnectButton') as Readonly<ShallowRef<HTMLButtonElement>>;

const waiting = new Set<TerminalState>(['connecting', 'preparing', 'reconnecting', 'interrupted', 'overflow', 'failed', 'offline', 'busy', 'timeout']);
const dotClass = computed(() => {
  if (props.quiet) return 'tw-text-text-light-3'; // the mockup's idle dot
  if (state.value === 'connected') return 'tw-text-green';
  if (waiting.has(state.value)) return 'tw-text-yellow';
  return state.value === 'ended' || state.value === 'reset' ? 'tw-text-text-light' : 'tw-text-red';
});
// the screen shows once there is or may soon be a terminal on it, not as an empty box for a host that can't take you
const attachedOnce = shallowRef(false);
const rootUrlHere = () => `${new URL(window.config.rootUrl).origin}${window.location.pathname}${window.location.search}`;
const showScreen = computed(() => !props.quiet && (attachedOnce.value || state.value === 'connecting' || state.value === 'preparing' || state.value === 'reconnecting'));

let term: Terminal;
let fit: FitAddon;
let conn: TerminalConnection;
let observer: ResizeObserver;
let fitFrame = 0;
let focusOnAttach = !props.noFocus; // the first attachment, and one Reconnect asked for, take the focus; retries don't
let focusFrom = props.focusFrom ?? document.activeElement; // only while the keyboard is still there: a slow attachment doesn't pull it back
let unmounted = false;
let hintsFrame = 0;
const hintCode = shallowRef('');
const hintLink = shallowRef('');
const hintHost = computed(() => URL.canParse(hintLink.value) ? new URL(hintLink.value).host : '');

function findHints() {
  hintsFrame = 0;
  ({code: hintCode.value, link: hintLink.value} = signInHints(terminalLines(term)));
}

function clearScreen() {
  clearTerminal(term);
  hintCode.value = hintLink.value = '';
}

function terminalUrl(rows: number, cols: number, again: boolean): string {
  const url = new URL(props.socketUrl, window.location.href);
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
  url.searchParams.set('rows', String(rows));
  url.searchParams.set('cols', String(cols));
  if (props.task) url.searchParams.set('task', props.task);
  if (again) url.searchParams.set('again', '1');
  return url.href;
}

const ansi = ['black', 'red', 'green', 'yellow', 'blue', 'magenta', 'cyan', 'white'] as const;

// theme is the page theme's console colours, as the Actions log uses them; xterm's own default for any it lacks
function theme(): ITheme {
  const style = getComputedStyle(document.documentElement);
  const color = (name: string) => style.getPropertyValue(`--color-${name}`).trim() || undefined;
  const t: Record<string, string | undefined> = {
    background: color('console-bg'),
    foreground: color('console-fg'),
    cursor: color('console-fg'),
    cursorAccent: color('console-bg'),
    selectionBackground: color('console-active-bg'),
  };
  for (const name of ansi) {
    t[name] = color(`ansi-${name}`);
    t[`bright${name[0].toUpperCase()}${name.slice(1)}`] = color(`ansi-bright-${name}`);
  }
  return t as ITheme;
}

function fitScreen() {
  fitFrame = 0;
  const dims = fit.proposeDimensions();
  if (!dims || !(dims.rows > 0) || !(dims.cols > 0)) return;
  fit.fit();
  terminalScreen.value.setAttribute('data-rows', String(term.rows));
  terminalScreen.value.setAttribute('data-cols', String(term.cols));
  conn.resize(term.rows, term.cols);
}

function queueFit() {
  if (!fitFrame) fitFrame = requestAnimationFrame(fitScreen);
}

function fullScreenHeight() {
  terminalScreen.value.style.removeProperty('height');
  terminalScreen.value.style.removeProperty('min-height');
}

// a phone's keyboard covers the page instead of shrinking it, so the screen is cut to what stays above it, prompt included
function onViewportResize() {
  const viewport = window.visualViewport!;
  const screen = terminalScreen.value;
  if (!screen.contains(document.activeElement) || viewport.scale !== 1 || viewport.height > window.innerHeight * 0.8) {
    fullScreenHeight();
    return;
  }
  screen.style.height = `${Math.max(viewport.height - 60, 120)}px`; // under the 50px top bar, which scroll-padding-top keeps clear
  screen.style.minHeight = '0';
  screen.scrollIntoView({block: 'start'});
}

function onScreenFocusOut(e: FocusEvent) { // another field can keep the keyboard open, with no resize to follow
  if (!terminalScreen.value.contains(e.relatedTarget as Node | null)) fullScreenHeight();
}

function reconnect() {
  focusOnAttach = true;
  focusFrom = document.activeElement;
  conn.connect();
}

// retryFolder connects again after the host said the folder isn't ready, leaving the keyboard where it is
function retryFolder() {
  if (unmounted || !conn || state.value !== 'no_workspace') return;
  focusOnAttach = false;
  conn.attach();
}
defineExpose({retryFolder});

function onPageHide() {
  conn.pause();
}

function onPageShow(e: PageTransitionEvent) {
  if (e.persisted) conn.attach();
}

function onOnline() {
  conn.online();
}

const darkScheme = window.matchMedia('(prefers-color-scheme: dark)');
function onSchemeChange() {
  term.options.theme = theme();
}

onMounted(async () => {
  term = new Terminal({
    fontFamily: getComputedStyle(document.documentElement).getPropertyValue('--fonts-monospace').trim() || 'monospace',
    fontSize: 14,
    cursorBlink: true,
    screenReaderMode: true,
    theme: theme(),
    linkHandler: {activate: openTerminalLink}, // OSC 8 links, as `claude auth login` prints its sign-in page
    macOptionClickForcesSelection: true, // ⌥-drag selects also while a program takes the mouse
  });
  fit = new FitAddon();
  term.loadAddon(fit);
  term.loadAddon(new WebLinksAddon(openTerminalLink));
  term.open(terminalScreen.value);
  term.textarea!.setAttribute('aria-label', props.texts.input);
  if (props.drawer) term.textarea!.setAttribute('aria-describedby', hintId);
  term.attachCustomKeyEventHandler((e) => {
    if (props.drawer && terminalShortcut(e)) return false; // the page's, to hide the drawer; xterm sends nothing and it reaches the page
    if (e.type !== 'keydown' || (e.key !== 'Tab' && e.key !== 'Escape')) return true;
    if (e.key === 'Tab') {
      e.preventDefault(); // Shift+Tab is the shell's, not the page's
      return true;
    }
    if (!e.shiftKey) return true;
    if (props.once && attachedOnce.value) { // Reconnect is hidden, so the page takes the focus
      term.blur();
      emit('leave');
    } else {
      reconnectButton.value.focus();
    }
    return false;
  });
  conn = new TerminalConnection({
    url: terminalUrl,
    once: props.once,
    onState: (s) => {
      state.value = s;
      emit('state', s);
    },
    onAttach: () => {
      attachedOnce.value = true;
      clearScreen();
      const active = document.activeElement;
      if (focusOnAttach && (active === focusFrom || terminalScreen.value.parentElement!.contains(active))) term.focus(); // focusFrom is the body when nothing had it
      focusOnAttach = false;
    },
    onClear: clearScreen,
    onData: (data, written) => term.write(data, written),
  });
  if (props.hints) {
    term.onWriteParsed(() => {
      if (!hintsFrame) hintsFrame = requestAnimationFrame(findHints);
    });
  }
  const encoder = new TextEncoder();
  term.onData((data) => conn.send(encoder.encode(data)));
  term.onBinary((data) => conn.send(Uint8Array.from(data, (c) => c.charCodeAt(0) & 0xff)));
  await document.fonts.ready;
  if (unmounted) return;
  fitScreen();
  observer = new ResizeObserver(queueFit);
  observer.observe(terminalScreen.value);
  if (touchScreen && !props.drawer) {
    window.visualViewport!.addEventListener('resize', onViewportResize);
    terminalScreen.value.addEventListener('focusout', onScreenFocusOut);
  }
  window.addEventListener('pagehide', onPageHide);
  window.addEventListener('pageshow', onPageShow);
  window.addEventListener('online', onOnline);
  darkScheme.addEventListener('change', onSchemeChange);
  conn.connect(props.noFocus);
});

onBeforeUnmount(() => {
  unmounted = true;
  window.removeEventListener('pagehide', onPageHide);
  window.removeEventListener('pageshow', onPageShow);
  window.removeEventListener('online', onOnline);
  darkScheme.removeEventListener('change', onSchemeChange);
  if (touchScreen && !props.drawer) window.visualViewport!.removeEventListener('resize', onViewportResize);
  observer?.disconnect();
  if (fitFrame) cancelAnimationFrame(fitFrame);
  if (hintsFrame) cancelAnimationFrame(hintsFrame);
  conn.dispose();
  term.dispose();
});
</script>

<template>
  <div class="agent-terminal">
    <div class="agent-terminal-bar flex-text-block" :class="{drawer, 'tw-flex-wrap': drawer}">
      <slot name="label"/>
      <SvgIcon name="octicon-dot-fill" :class="dotClass"/>
      <span :class="drawer ? 'tw-min-w-0' : 'tw-flex-1'" role="status" aria-live="polite" aria-atomic="true">
        <slot v-if="quiet" name="say"/>
        <template v-else>
          <template v-if="state === 'connected' && where"><span class="tw-sr-only">{{ texts.connected }}. </span>{{ where }}</template><!-- the mockup's bar says the place alone -->
          <template v-else>{{ texts[state] }}</template>
          <a v-if="state === 'signed_out'" :href="signInUrl">{{ texts.sign_in }}</a>
          <a v-if="state === 'wrong_address'" :href="rootUrlHere()">{{ texts.open_root_url }}</a>
        </template>
      </span>
      <template v-if="drawer">
        <span :id="hintId" class="tw-sr-only">{{ texts.leave_hint }}</span>
        <span v-if="state === 'connected' && branch" class="agent-terminal-branch tw-font-mono" :title="branch"><SvgIcon name="octicon-git-branch" :size="12"/><span class="gt-ellipsis">{{ branch }}</span></span>
        <span class="tw-flex-1"/>
      </template>
      <span v-else-if="state === 'connected'" class="agent-terminal-hint tw-text-text-light tw-text-12">{{ texts.leave_hint }}</span>
      <button v-show="!(once && attachedOnce) && !quiet" ref="reconnectButton" class="ui basic button" :class="drawer || task ? 'mini' : 'small'" type="button" :aria-label="task && !drawer ? texts.reconnect : undefined" @click="reconnect">
        <SvgIcon name="octicon-sync"/><span :class="{'agent-terminal-reconnect-text': task && !drawer}"> {{ texts.reconnect }}</span>
      </button>
      <slot name="end"/>
    </div>
    <slot name="notice" :screen="showScreen"/>
    <div v-if="state === 'connected' && (hintCode || hintLink)" class="agent-terminal-hints flex-text-block tw-flex-wrap" aria-live="polite">
      <template v-if="hintCode">
        <span class="tw-text-text-light">{{ texts.code }}</span>
        <code class="tw-text-16 tw-font-semibold">{{ hintCode }}</code>
        <button class="ui mini basic button" type="button" :data-clipboard-text="hintCode" :aria-label="texts.copy_code_label"><SvgIcon name="octicon-copy"/> {{ texts.copy_code }}</button>
      </template>
      <a v-if="hintLink" class="flex-text-inline" :href="hintLink" target="_blank" rel="noopener noreferrer"><SvgIcon name="octicon-link-external"/> {{ texts.open_link }} <span class="tw-text-text-light">{{ hintHost }}</span></a>
    </div>
    <div v-show="showScreen" ref="terminalScreen" class="agent-terminal-screen" :class="{compact, drawer, dimmed: drawer && attachedOnce && state !== 'connected'}"/>
  </div>
</template>

<style scoped>
.agent-terminal-bar {
  padding: 6px 10px;
  border-bottom: 1px solid var(--color-secondary);
}

.agent-terminal-hints {
  padding: 6px 10px;
  border-bottom: 1px solid var(--color-secondary);
}

.agent-terminal-screen {
  position: relative;
  height: calc(100vh - 350px);
  min-height: 240px;
  background: var(--color-console-bg);
}

.agent-terminal-screen.compact {
  height: 320px;
}

.agent-terminal-bar.drawer { /* the mockup's drawer bar, docs/anorak/design/agents/task-terminal.html */
  gap: 8px;
  min-height: 34px;
  padding: 5px 10px;
}

.agent-terminal-branch {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 1px 8px;
  border: 1px solid var(--color-secondary-dark-1);
  border-radius: 999px;
  max-width: 100%;
  min-width: 0;
  font-size: 11px;
  color: var(--color-text-light);
  white-space: nowrap;
}

.agent-terminal-screen.drawer {
  height: var(--agent-terminal-drawer-height, 150px); /* the bar plus about eight lines */
  min-height: 0;
}

.agent-terminal-screen.dimmed { /* the last screen, kept while it tries again */
  opacity: 0.5;
}

/* above xterm's positioned elements, which would cover an outline */
.agent-terminal-screen:focus-within::after {
  content: "";
  position: absolute;
  inset: 0;
  z-index: 10;
  border: 2px solid var(--color-primary);
  pointer-events: none;
}

@media (max-width: 767.98px) {
  .agent-terminal-hint,
  .agent-terminal-reconnect-text { /* a task's terminal page on a phone: the mockup's icon, and the button's title says it */
    display: none;
  }
}
</style>

<style> /* eslint-disable-line vue-scoped-css/enforce-style-type */
/* xterm's elements aren't Vue's; the fit addon leaves room for padding on .xterm, not on its parent */
.agent-terminal-screen .xterm {
  padding: 6px;
}

.agent-terminal-screen .xterm .xterm-viewport {
  background-color: var(--color-console-bg); /* xterm.css paints it black, which the padding shows */
}
</style>
