<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, shallowRef, useId, useTemplateRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import type {SvgName} from '../svg.ts';
import AgentTaskGit from './AgentTaskGit.vue';
import AgentTaskIssues from './AgentTaskIssues.vue';
import AgentTaskEpic from './AgentTaskEpic.vue';
import AgentTaskContext from './AgentTaskContext.vue';
import AgentTaskAgents from './AgentTaskAgents.vue';
import AgentTaskPipelineRuns from './AgentTaskPipelineRuns.vue';
import AgentTaskArtifacts from './AgentTaskArtifacts.vue';
import AgentTaskArtifactCard from './AgentTaskArtifactCard.vue';
import AgentTaskAppCard from './AgentTaskAppCard.vue';
import AgentTaskPreview from './AgentTaskPreview.vue';
import AgentTaskQueued from './AgentTaskQueued.vue';
import AgentVoiceMic from './AgentVoiceMic.vue';
import AgentTaskMemoryCard from './AgentTaskMemoryCard.vue';
import AgentTaskSteps from './AgentTaskSteps.vue';
import AgentTaskAskedBy from './AgentTaskAskedBy.vue';
import AgentTaskSubAgentView from './AgentTaskSubAgentView.vue';
import AgentTaskPipelineDraftCard from './AgentTaskPipelineDraftCard.vue';
import AgentTaskFleetDraftCard from './AgentTaskFleetDraftCard.vue';
import AgentTaskRepoMCP from './AgentTaskRepoMCP.vue';
import AgentTaskTerminal from './AgentTaskTerminal.vue';
import AgentPickMenu, {type PickGroup} from './AgentPickMenu.vue';
import {confirmModal} from '../features/comp/ConfirmModal.ts';
import {deleteTask, runCommand, type CommandResult} from '../features/agents/task-commands.ts';
import {projectNote} from '../features/agents/project-leave.ts';
import {unsavedText} from '../features/agents/project-saves.ts';
import AgentTaskSavedLine from './AgentTaskSavedLine.vue';
import {confirmDelete, deleteRefusals} from '../features/agents/task-delete.ts';
import {showErrorToast} from '../modules/toast.ts';
import {GET} from '../modules/fetch.ts';
import {pageTitle, setPageTitle} from '../modules/title-count.ts';
import {formatBytes, isMac} from '../utils.ts';
import {taskListedEvent} from '../features/agents/live-fragment.ts';
import {ChatModel, agentName, allSteps, approvalCalls, askedBy, askedMode, failedLine as failedLineOf, chatRows, firstShownRow, inReviewLoop, memorySteps, runningCall, runningSubAgents, runOfStep, turnsShown, reviewFindings, statusView, suggestedReplies, type AgentEvent, type ChatItem, type PermissionCard, type PlanStep, type TurnAgent, type WorkRun} from '../features/agents/chat-model.ts';
import {stepLabel, workSummary, workingLine} from '../features/agents/work-step.ts';
import {addressOf, subInAddress} from '../features/agents/sub-agent-view.ts';
import {findRows, findWords, highlightRanges} from '../features/agents/chat-find.ts';
import {planMarkdown} from '../features/agents/chat-copy.ts';
import {arrived, jumpButton, scrolledTo, type LatestMark} from '../features/agents/jump-latest.ts';
import {taskSeen} from '../features/agents/task-seen.ts';
import {copyToClipboardWithFeedback} from '../modules/clipboard.ts';
import {TaskFeed, type AgentEngine, type AgentUser, type EventsPage, type FeedConnection, type TaskState, type TaskAgent} from '../features/agents/task-feed.ts';
import {TaskGitFeed, checkStateIcon, gitKinds, offersAdd, offersPull, type AddFailure, type ClashSide, type TaskGit, type UpstreamPreview} from '../features/agents/task-git.ts';
import type {EventRepo} from '../features/agents/added-repos.ts';
import {contextTurns, sessionLine, type ContextTurn} from '../features/agents/context-model.ts';
import {latestTurnAI, percent, tokens, type LiveContext, type TurnAI} from '../features/agents/turn-ai.ts';
import {localUserSettings} from '../modules/user-settings.ts';
import {modelOptions} from '../features/agents/model-choices.ts';
import {engineName, modelLabel} from '../features/agents/agent-profiles.ts';
import {pickable, planAgent} from '../features/agents/agent-chip.ts';
import {usageStore, type UsageState} from '../features/agents/usage-store.ts';
import {usageTexts} from '../features/agents/usage-button.ts';
import {fill as fillUsage, lineSaid, lineText, lineUntil, replyLine} from '../features/agents/usage.ts';
import {sendsOnEnter, touchScreen} from '../features/agents/enter-sends.ts';
import {repoMarkEvent, type RepoMark} from '../features/agents/repo-setup.ts';
import {pastedFiles, removeAttachment, uploadAttachment} from '../features/agents/uploads.ts';
import {nowWith, sendWhen, takenBack} from '../features/agents/queued.ts';
import {suggestionKey} from '../features/agents/suggestion-keys.ts';
import type {TaskIssue} from '../features/agents/task-issues.ts';
import {isRenameKey, onPinned, setTaskPage, taskActions, taskOffers, taskPageChanged, tellPinned, type TaskAction, type TaskActionID} from '../features/agents/task-actions.ts';
import {afterSend, saveTaskDraft, taskDraft} from '../features/agents/drafts.ts';
import {clampSideWidth, closeFileWidth, dragWidth, expandedShare, fileHasRoom, maxSideWidth, openFileWidth, previewWidth, sideMin, sideWidthKey} from '../features/agents/side-width.ts';
import {appRunning, barPorts, keepPanelSetting, panelSettingsKey, previewLine, type PanelSetting, type TaskApp} from '../features/agents/task-preview.ts';
import {inReply, useLineNotes} from '../features/agents/line-notes.ts';
import type {SideCard, TaskLayout} from '../features/agents/side-layout.ts';
import {withLine} from '../features/agents/task-files.ts';
import {shownName, takesPng, type PageQuestion} from '../features/agents/preview-messages.ts';
import {agentInFolder, clampDrawerHeight, dragHeight, drawerDefault, drawerHeightKey, drawerMin, driverBuildTurns, maxDrawerHeight, terminalOffer, terminalPlace, terminalShortcut, turnModeAt, type TaskTerminal} from '../features/agents/task-terminal.ts';
import {scrollerOf, viewBottom} from '../features/agents/scroller.ts';
import {voiceTyping, type VoiceBox, type VoiceBoxTexts, type VoiceState} from '../features/agents/voice-prompt.ts';
import {voiceTypingPossible} from '../modules/voice-typing.ts';
import {useReplyBox} from '../features/agents/reply-box.ts';
import {languageSourceFor} from '../features/agents/language-source.ts';
import {htmlEscape} from '../utils/html.ts';

type VoiceReplyTexts = Omit<VoiceBoxTexts, 'listening'> & {mic: string, stop: string, listening_foot: string, esc_stops: string, check: string, admins_only: string};

const props = defineProps<{
  stateUrl: string,
  eventsUrl: string,
  liveUrl: string, // empty for an anonymous reader
  taskUrl: string, // the base of the task's write routes
  repoId: number,
  attach: {enabled: boolean, accept: string, max_files: number}, // the instance's attachment settings, as issues'
  savedUrl: string,
  pullsUrl: string,
  artifactsUrl: string, // the Drive's artifacts of the repo; the task's are under /<index>
  memoryUrl: string, // the viewer's own Memory pages, empty without memory
  repoMemoryUrl: string,
  repoName: string, // owner/name, which a memory card's reach line names
  languagesUrl: string, // the repo's languages, for the code box's language menu
  state: TaskState,
  texts: Record<string, string>,
  where: {id: number, name: string, link: string, tooltip?: string, color: string, icon: string, fallback: string} | null, // the repo's box, in the workspace only
  terminal: TaskTerminal | null, // for a doer who may run the repo's agents
  layout: TaskLayout | null, // the viewer's order of the side cards, null for an anonymous reader
  layoutUrl: string,
  voice: {admin_url?: string, texts: VoiceReplyTexts} | null, // voice typing, when an admin turned it on
}>();

// a link naming a sub-agent and a file opens the sub-agent: they share a place, and Files reads the address as it mounts
const linkedSub = subInAddress(window.location.search).seq;
if (linkedSub !== null) window.history.replaceState(window.history.state, '', addressOf(window.location.href, linkedSub));

const whereBox = ref(props.where); // its colour and icon follow the sidebar's popup
function remark(e: Event) {
  const mark = (e as CustomEvent<RepoMark>).detail;
  if (whereBox.value && String(whereBox.value.id) === mark.repo) {
    whereBox.value = {...whereBox.value, color: mark.color, icon: mark.icon || whereBox.value.fallback};
  }
}
window.addEventListener(repoMarkEvent, remark);
onBeforeUnmount(() => window.removeEventListener(repoMarkEvent, remark));

const model = new ChatModel();
const items = shallowRef<ChatItem[]>([]);
const html: Record<string, string> = reactive({});
const eventIssues: Record<string, {ref: string, title: string, url: string}> = reactive({}); // the issues link lines name, those the reader reads
const eventRepos: Record<string, EventRepo> = reactive({}); // the repos added-repo lines name, links only to those the reader reads
const users: Record<string, AgentUser> = reactive({...props.state.users});
const state = shallowRef<TaskState>(props.state);
const connection = shallowRef<FeedConnection>('connecting');
const chatEnd = useTemplateRef<HTMLElement>('chatEnd');
const chatLog = useTemplateRef<HTMLElement>('chatLog');
const earlierButton = useTemplateRef<HTMLElement>('earlierButton');
const composer = useTemplateRef<HTMLElement>('composer');
let frame = 0;
let follow = false;
let historyEnd = false; // the feed has read up to the head
const historyIn = shallowRef(false); // and the chat shows it

const task = computed(() => state.value.task);
const status = computed(() => statusView(state.value.node && task.value.status === 'idle' ? 'done' : task.value.status, task.value.phase, task.value.archived)); // its run read a node task's answer: nobody's turn
const working = computed(() => ['queued', 'running'].includes(task.value.status));
const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const reason = (prefix: string, code: string) => props.texts[`${prefix}_${code}`] ?? code;
const clip = (text: string) => {
  const chars = Array.from(text); // not splitting a character in two
  return chars.length > 300 ? `${chars.slice(0, 300).join('')}…` : text;
};
const userName = (id: number) => users[id]?.full_name || users[id]?.name || '';

// the AI behind the task: what its latest turn ran on and how full its context is, and the driver's picks for the next
const ai = shallowRef<TurnAI | null>(null);
let live: LiveContext | null = null; // the running turn's context window, as the host last reported it
const asked = shallowRef('plan'); // the mode the latest turn was asked for, the composer's own
const suggestions = shallowRef<string[]>([]); // replies the latest turn suggested
const suggestionsSeq = shallowRef(0); // the seq of the call that suggested them
const inLoop = shallowRef(false); // the latest turn is a review or fix turn
const turnMode = shallowRef(''); // of the turn the task's status is about
const driverBuilds = shallowRef(0); // the driver's build turns, which made their folder
const readTurnMode = () => {
  turnMode.value = turnModeAt(model.events, model.head, task.value.head_seq);
  driverBuilds.value = driverBuildTurns(model.events, model.head, task.value.head_seq) ?? driverBuilds.value;
};
const findings = shallowRef(''); // the latest review's findings, as text to send back
const sentQueued = shallowRef(''); // the waiting message the latest sent one was, until the state says it's gone
const stalledSeq = shallowRef(0); // the latest review.stalled's
const contexts = shallowRef<ContextTurn[]>([]); // what each turn had in its context
const readAI = () => {
  ai.value = latestTurnAI(model.events, live);
  asked.value = askedMode(model.events);
  const suggested = suggestedReplies(model.events, props.texts.project_merge_reply);
  suggestions.value = suggested.replies;
  suggestionsSeq.value = suggested.seq;
  inLoop.value = inReviewLoop(model.events);
  readTurnMode();
  findings.value = reviewFindings(model.events);
  stalledSeq.value = model.events.findLast((e) => e.kind === 'review.stalled')?.seq ?? 0;
  sentQueued.value = model.events.findLast((e) => e.kind === 'message.user')?.data.queued ?? '';
  contexts.value = contextTurns(model.events);
};
let lastSeq = 0; // the newest seq a command of the page's own answered, which the feed may not show yet
const head = () => Math.max(model.head, lastSeq);
const effortName = (effort: string) => (effort ? format(props.texts.ai_effort_named, effort) : '');
const aiLabel = (engine: string, name: string, effort: string) => [engineName(engine), name || props.texts.ai_default_model, effortName(effort) || props.texts.ai_default_effort].join(' · ');
const badge = computed(() => {
  const a = ai.value;
  if (!a) return [engineName(task.value.engine), task.value.model].filter(Boolean).join(' · ');
  if (a.server) return [engineName(a.engine), a.model, a.server].join(' · ');
  return [engineName(a.engine), a.model || props.texts.ai_default_model, effortName(a.effort), props.texts[`ai_login_${a.login}`] ?? a.login].filter(Boolean).join(' · ');
});
const meter = computed(() => {
  const c = ai.value?.context;
  if (!c) return '';
  const p = percent(c);
  return p === null ? format(props.texts.ai_meter_tokens, tokens(c.used)) : format(props.texts.ai_meter, `${p}%`, tokens(c.used), tokens(c.window));
});
const meterTitle = computed(() => (ai.value ? format(props.texts.ai_meter_title, engineName(ai.value.engine), ai.value.model || props.texts.ai_default_model) : ''));
const session = computed(() => sessionLine(contexts.value.find((t) => t.turn === ai.value?.turn), props.texts, engineName)); // the latest turn's, as the figure is

const pickEngines = computed<AgentEngine[]>(() => {
  const shown = (state.value.engines ?? []).filter((e) => e.signed_in || e.name === task.value.engine);
  return shown.some((e) => e.name === task.value.engine) ? shown : [{name: task.value.engine, connected: true, signed_in: true, efforts: [], models: []}, ...shown];
});
// the driver's Coding agents the host runs, from Settings → Agents, on its sign-in or a model server; a model of an engine
// is a one-off pick
const codingAgents = computed(() => (state.value.coding_agents ?? []).filter((a) => pickable(a, state.value.engines ?? []) || pickEngines.value.some((e) => e.name === a.engine && !a.model_server)));
const taskAgentID = computed<number>(() => task.value.agent.id);
const pickValue = computed(() => (taskAgentID.value ? `agent:${taskAgentID.value}` : `${task.value.engine}:${task.value.model}`));
const agentHint = (a: TaskAgent) => modelLabel(a, state.value.engines ?? [], props.texts.ai_default_model);
const modelGroups = computed<PickGroup[]>(() => {
  const texts = {default: props.texts.ai_default_model, default_named: props.texts.pick_default_named, unlisted: props.texts.pick_unlisted};
  const groups = pickEngines.value.map((e) => ({
    label: engineName(e.name),
    options: modelOptions(e, e.name === task.value.engine ? task.value.model : '', texts).map((o) => ({...o, value: `${e.name}:${o.value}`})),
  }));
  const agents = [...codingAgents.value];
  if (taskAgentID.value && !agents.some((a) => a.id === taskAgentID.value)) agents.push(task.value.agent); // deleted, or off your list
  if (!agents.length) return groups;
  const options = agents.map((a) => ({value: `agent:${a.id}`, label: a.deleted ? format(props.texts.agent_deleted, a.name) : a.name, model: a.model, tile: a.engine, onServer: Boolean(a.model_server), hint: agentHint(a)}));
  return [{label: props.texts.ai_my_models, options}, ...groups];
});
const queuedKeeps = computed(() => {
  const a = ai.value;
  return task.value.status === 'queued' && a?.running && (a.agent !== taskAgentID.value || a.engine !== task.value.engine || a.model !== task.value.model || a.effort !== task.value.effort);
});
function saveSettings(body: Record<string, unknown>, picked: TaskAgent) {
  act('settings', '/settings', body, () => { // so the picker doesn't show the old value until the state is read again
    state.value = {...state.value, task: {...task.value, engine: picked.engine, model: picked.model, effort: picked.effort, agent: picked}};
  });
}
function pickModel(value: string) {
  if (value.startsWith('agent:')) {
    const a = codingAgents.value.find((c) => c.id === Number(value.slice(6)));
    if (a && a.id !== taskAgentID.value) saveSettings({agent: a.id}, a);
    return;
  }
  const [engine, ...rest] = value.split(':');
  const model = rest.join(':');
  if (taskAgentID.value || engine !== task.value.engine || model !== task.value.model) saveSettings({engine, model}, {id: 0, name: '', engine, model, effort: '', model_server: '', model_server_source: ''}); // runs with no instructions at the engine's effort
}

// the task's reviewers, agents picked from the driver's Reviewers on Settings → Agents, which review in the task's order;
// one from before agents (id 0) stays until the list changes
const maxReviewers = 8;
const reviewersMenu = useTemplateRef<HTMLDetailsElement>('reviewersMenu');
const reviewersKey = shallowRef(0); // re-renders the boxes from the saved choice, also after a refused change
const taskReviewers = computed<TaskAgent[]>(() => task.value.reviewers ?? []);
const reviewerChoices = computed(() => {
  const all = [...(state.value.reviewer_agents ?? [])];
  for (const r of taskReviewers.value) if (!r.id || !all.some((c) => c.id === r.id)) all.push(r);
  return all.map((a) => ({a, on: taskReviewers.value.some((r) => r === a || r.id && r.id === a.id)}));
});
const reviewersLabel = computed(() => (task.value.reviews && taskReviewers.value.length ? format(props.texts.reviewers_count, taskReviewers.value.length) : props.texts.reviewers_off));
async function saveReviewers(list: TaskAgent[], reviews: boolean) {
  const reviewers = list.filter((r) => r.id), on = reviews && reviewers.length > 0;
  await act('settings', '/settings', {reviewers: reviewers.map((r) => r.id), reviews: on}, () => {
    state.value = {...state.value, task: {...task.value, reviewers, reviews: on}};
  });
  reviewersKey.value++;
}
function toggleReviewer(i: number) {
  const c = reviewerChoices.value[i];
  const reviewers = c.on ? taskReviewers.value.filter((r) => r !== c.a && (!r.id || r.id !== c.a.id)) : [...taskReviewers.value, c.a];
  saveReviewers(reviewers, task.value.reviews || !taskReviewers.value.length); // a task's first reviewer turns reviews on
}
function closeReviewers(e: Event) {
  const menu = reviewersMenu.value;
  if (menu?.open && (e instanceof KeyboardEvent ? e.key === 'Escape' : !menu.contains(e.target as Node))) menu.open = false;
}
const toggleReviews = () => act('settings', '/settings', {reviews: !task.value.reviews}, () => {
  state.value = {...state.value, task: {...task.value, reviews: !task.value.reviews}};
});
// the task's linked issues, those the viewer reads
const taskIssues = computed<TaskIssue[]>(() => state.value.issues ?? []);
const sideHas = computed((): Partial<Record<SideCard, boolean>> => ({ // the cards this task has something for; the Git part adds its own
  artifacts: Boolean(state.value.artifacts?.length), epic: Boolean(state.value.epic), issues: !task.value.project, runs: Boolean(state.value.pipeline_runs),
  agents: Boolean(state.value.agents && (state.value.agents.agents.length || state.value.agents.sub_agents.total)), context: contexts.value.length > 0,
  mcp: Boolean(state.value.repo_mcp),
}));
const setIssues = (issues: TaskIssue[]) => { state.value = {...state.value, issues} };
const linkIssue = (id: number) => act('issues', '/issues', {issue_id: id});
const unlinkIssue = (id: number) => act('issues', `/issues/${id}/unlink`, {}, () => setIssues(taskIssues.value.filter((l) => l.issue_id !== id)));
const setIssueCloses = (id: number, closes: boolean) => act('issues', '/issues', {issue_id: id, closes}, () => {
  setIssues(taskIssues.value.map((l) => (l.issue_id === id ? {...l, closes} : l)));
});
// the epic card's buttons, on the epic's issue
const setEpicPilot = (on: boolean) => act('epic', '/epic/autopilot', {on});
const makeEpicSingle = () => act('epic', '/epic/single', {});
const eventRepoName = (id: number) => eventRepos[id]?.name ?? props.texts.repos_line_unknown;
const eventPullUrl = (d: any) => (eventRepos[d.repo_id]?.url && d.index ? `${eventRepos[d.repo_id].url}/pulls/${d.index}` : '');
const issueName = (id: number) => {
  const i = eventIssues[id];
  return i ? `${i.ref} ${i.title}` : `#${id}`;
};
const setRepoMCP = (digest: string) => act('mcp', '/settings', {mcp_allowed: digest}, () => {
  state.value = {...state.value, task: {...task.value, mcp_allowed: digest}};
});
// a message names its agent by the copy its turn took, as the agent was named then
const deletedAgents = computed(() => new Set([task.value.agent, ...taskReviewers.value].filter((a) => a.deleted).map((a) => a.id)));
// a turn on a model server is named by its engine, model and server, so a reply shows it came from the person's own model
const agentLabel = (a: TurnAgent) => (a.server ? [engineName(a.engine), a.model, a.server].join(' · ') :
  agentName(a, deletedAgents.value, props.texts.agent_deleted, (m) => aiLabel(m.engine, m.model ?? '', m.effort ?? '')));
const nextAgentLabel = (a: TurnAgent) => (a.server ? agentLabel(a) : [engineName(a.engine), a.name || a.model || props.texts.ai_default_model].join(' · '));
const reviewerName = (m?: TurnAgent) => (m ? agentLabel(m) : '');
const writerLabel = (item: {agent?: TurnAgent, reviewer?: TurnAgent}) => (item.reviewer ? format(props.texts.reviewer_label, agentLabel(item.reviewer)) : item.agent ? agentLabel(item.agent) : '');

// atChatEnd keeps the chat following new activity only while the reader is at its end
function atChatEnd(): boolean {
  return !chatEnd.value || chatEnd.value.getBoundingClientRect().top <= viewBottom(scrollerOf(chatEnd.value)) + 160;
}

function scrollToChatEnd() {
  const end = chatEnd.value;
  if (!end) return;
  const overComposer = scrollerOf(end) === window; // where the page scrolls, the composer sticks over the chat's end
  end.style.scrollMarginBottom = overComposer ? `${composer.value!.offsetHeight}px` : ''; // the last message clears it, however tall
  end.scrollIntoView({block: 'end'});
}

const latest = shallowRef<LatestMark>({atEnd: true, unread: false});
const jump = computed(() => jumpButton(latest.value));
let latestFrame = 0;
const readLatest = () => {
  latestFrame ||= requestAnimationFrame(() => {
    latestFrame = 0;
    latest.value = scrolledTo(latest.value, atChatEnd());
  });
};
const chatObserver = new ResizeObserver(readLatest); // a fold opening or closing moves the end without a scroll
function jumpToLatest() {
  scrollToChatEnd();
  chatLog.value!.focus({preventScroll: true}); // the button goes once at the end, and focus with it
}

// update applies a change to the model and shows the result once per frame, however many deltas came meanwhile
function update(change: () => boolean) {
  if (!frame) follow = atChatEnd();
  if (!change() || frame) return;
  frame = requestAnimationFrame(async () => {
    frame = 0;
    follow ||= atChatEnd(); // the reader came back while the frame waited
    if (!follow && historyIn.value) latest.value = arrived(scrolledTo(latest.value, false)); // not the history the chat opens with
    items.value = model.items();
    historyIn.value = historyEnd;
    if (follow) {
      await nextTick();
      scrollToChatEnd();
    }
  });
}

const loadedHead: number = props.state.task.head_seq!;
const seen = taskSeen(`${props.taskUrl}/seen`, () => model.head, 0, () => task.value.driver_id === window.config.signedUserId); // from 0: once more after the load's own mark, in case that failed
const git = shallowRef<TaskGit | null>(null);
// checkpointChecks are the checkpoint lines' statuses, from the git answer, which follows them as they finish
const checkpointChecks = computed(() => new Map(Object.entries(git.value?.commit_checks ?? {}).map(([sha, c]) => [sha, {
  label: c.context || props.texts.checkpoint_checks, state: props.texts[`git_state_${c.state}`] ?? c.state, ...checkStateIcon(c.state),
}])));
const gitFailed = shallowRef(false);
const gitFeed = new TaskGitFeed({
  url: `${props.taskUrl}/git`,
  active: () => ['queued', 'running', 'needs_you'].includes(task.value.status),
  onGit: (g: TaskGit) => { git.value = g },
  onFailed: (failed: boolean) => { gitFailed.value = failed },
});

// sending the work upstream, for a repo imported from GitHub: the preview comes from the server, which also says who may
const upstream = shallowRef<UpstreamPreview | null>(null);
let upstreamReads = 0;
async function readUpstream() {
  const read = ++upstreamReads;
  try {
    const resp = await GET(`${props.taskUrl}/upstream`);
    if (!resp.ok) return; // keep what shows; the next event reads it again
    const preview: UpstreamPreview | null = await resp.json(); // null for a repo without an upstream
    if (read === upstreamReads) upstream.value = preview; // an older answer never overwrites a newer one
  } catch {}
}
const upstreamKinds = new Set([...gitKinds, 'upstream.sent', 'task.closed']);

const feed = new TaskFeed({
  stateUrl: props.stateUrl,
  eventsUrl: props.eventsUrl,
  liveUrl: props.liveUrl,
  head: () => model.head,
  status: props.state.task.status,
  onEvents: (page: EventsPage) => {
    Object.assign(html, page.html);
    Object.assign(eventIssues, page.issues);
    Object.assign(eventRepos, page.repos);
    Object.assign(users, page.users);
    if (!page.next || !page.events.length) historyEnd = true;
    update(() => model.addEvents(page.events) || historyEnd !== historyIn.value);
    readAI();
    if (page.events.some((e) => e.seq! > loadedHead && gitKinds.has(e.kind))) gitFeed.poke(); // the git's first read covers the rest
    if (page.events.some((e) => e.seq! > loadedHead && upstreamKinds.has(e.kind))) readUpstream();
    seen();
  },
  onDelta: (e: AgentEvent) => update(() => model.addDelta(e)),
  onContext: (m) => {
    live = {turn: m.turn, used: m.used_tokens, window: m.window_tokens};
    readAI();
  },
  onState: (s: TaskState) => {
    state.value = s;
    Object.assign(users, s.users);
    readTurnMode();
  },
  onConnection: (c: FeedConnection) => { connection.value = c },
  onGit: () => {
    gitFeed.poke();
    readUpstream(); // the branch may have moved without an event, as a person's push
  },
});

const failedLine = (d: {reason?: string, blocker?: string, detail?: string}) => failedLineOf(props.texts, d);
const blockedHost = computed(() => state.value.blocked_host);

function appPorts(ports?: number[]): string {
  return ports?.length ? format(props.texts[ports.length === 1 ? 'preview_port' : 'preview_ports'], ports.join(', ')) : '';
}

function systemText(item: Extract<ChatItem, {type: 'system'}>): string {
  const d = item.data;
  switch (item.kind) {
    case 'turn.failed':
      if (d.server) return format(props.texts[d.none_left ? 'server_stopped_none_left' : 'server_stopped'], d.server);
      if (failedLine(d)) return `${props.texts.failed_title} ${failedLine(d)}`;
      return format(props.texts.turn_failed, clip(d.reason ?? ''));
    case 'effort_changed':
      return format(props.texts.effort_changed, d.reported, d.requested);
    case 'turn.fallback':
      return format(props.texts[d.reason === 'model_server_missing' ? 'fallback_missing' : 'fallback_unreachable'], d.server ?? '', d.to ? nextAgentLabel(d.to) : '');
    case 'lease.lost':
      return props.texts.lease_lost;
    case 'workspace.saved':
      return props.texts.workspace_saved;
    case 'task.stopped':
      return format(props.texts.task_stopped, reason('stopped', d.reason ?? ''));
    case 'task.resumed':
      return format(props.texts.task_resumed, userName(item.userId));
    case 'task.takeover':
      return format(props.texts.task_takeover, userName(d.to_user_id), userName(d.from_user_id));
    case 'task.settings':
      if (d.mcp_allowed !== undefined) return format(props.texts[d.mcp_allowed ? 'mcp_allowed_line' : 'mcp_off_line'], userName(item.userId));
      return format(props.texts.settings_changed, userName(item.userId), d.agent?.id ? agentLabel(d.agent) : aiLabel(d.engine, d.model, d.effort));
    case 'allow_all': // the driver's setting, as task.created or task.takeover recorded it
      return format(props.texts.tools_allowed, userName(item.userId));
    case 'task.reopened':
      return format(props.texts.task_reopened, userName(item.userId));
    case 'task.renamed':
      return format(props.texts.task_renamed, userName(item.userId), d.title ?? '');
    case 'task.closed':
      if (d.reason === 'merged') return props.texts.task_merged;
      if (d.reason === 'archived') return props.texts.task_archived;
      return d.reason === 'agent' ? props.texts.task_closed_agent : props.texts.task_closed;
    case 'issue.linked':
      return format(props.texts[`issue_${d.change}_line`], userName(item.userId), issueName(d.issue_id));
    case 'issue.created':
      if (d.kind !== 'tool') return format(props.texts.issue_made_line, issueName(d.issue_id));
      return format(props.texts[d.closes ? 'issue_created_line' : 'issue_created_refs_line'], issueName(d.issue_id));
    case 'epic.unmade':
      return format(props.texts.epic_unmade_line, userName(item.userId), issueName(d.epic));
    case 'epic.created':
      return format(props.texts[d.incomplete ? 'epic_made_incomplete_line' : 'epic_made_line'], issueName(d.epic), d.steps?.length ?? 0);
    case 'autopilot.stopped':
      return format(props.texts.autopilot_stopped_line, issueName(d.epic), props.texts[`autopilot_reason_${d.reason}`] ?? d.reason ?? '');
    case 'issue.unlinked':
      if (d.reason === 'transferred') return format(props.texts.issue_unlinked_transferred_line, issueName(d.issue_id));
      return format(props.texts.issue_unlinked_line, userName(item.userId), issueName(d.issue_id));
    case 'pr.opened':
      return format(props.texts.pr_opened, d.index ?? '');
    case 'repo.added':
      return format(props.texts.repos_line_added, userName(item.userId), eventRepoName(d.repo_id));
    case 'repo.removed':
      return format(props.texts.repos_line_removed, eventRepoName(d.repo_id));
    case 'merge.ordered': {
      const names = (d.repos ?? []).map(eventRepoName).join(' → ');
      return item.userId ? format(props.texts.repos_line_ordered_by, userName(item.userId), names) : format(props.texts.repos_line_ordered, names);
    }
    case 'repo_pr.opened':
      return format(props.texts.repos_line_pr_opened, eventRepoName(d.repo_id));
    case 'repo_pr.merged':
      return format(props.texts.repos_line_pr_merged, eventRepoName(d.repo_id));
    case 'merge_all.started':
      return format(props.texts.repos_line_merge_started, userName(item.userId));
    case 'merge_all.stopped':
      return format(props.texts[`repos_line_stopped_${d.reason}`] ?? props.texts.repos_line_merge_stopped, eventRepoName(d.repo_id));
    case 'merge_all.finished':
      return props.texts.repos_line_merge_finished;
    case 'ci_pull.merged':
      return d.fleet ? props.texts.fleet_pull_merged : props.texts.ci_pull_merged;
    case 'review.requested':
      return format(props.texts.review_requested, reviewerName(d.reviewer));
    case 'review.skipped':
      return format(props.texts[`review_skipped_${d.reason}`] ?? props.texts.review_skipped, reviewerName(d.reviewer), d.reason ?? '');
    case 'upstream.sent':
      return format(props.texts.upstream_sent, userName(item.userId), `${d.repo}#${d.number}`);
    case 'review.fixes':
      return format(props.texts.review_fixes, d.round ?? 1, 2);
    case 'review.disputed':
      return format(props.texts.review_disputed, d.finding ?? '', clip(d.reason ?? ''));
    case 'history.summarized': {
      let line = format(props.texts.history_summarized_any, d.model ?? '');
      if (d.from_turn > 0) line = d.from_turn === d.to_turn ? format(props.texts.history_summarized_one, d.from_turn, d.model ?? '') : format(props.texts.history_summarized, d.from_turn, d.to_turn, d.model ?? '');
      return d.folds ? format(props.texts.history_summarized_folds, line) : line;
    }
    case 'pull.fix_landed':
      return format(props.texts.fix_landed, (d.sha ?? '').slice(0, 10));
    case 'pull.fix_held':
      return d.reason === 'protected' && d.message ? format(props.texts.fix_held_protected, clip(d.message)) : props.texts[`fix_held_${d.reason}`] ?? '';
    case 'publish.ended':
      return format(props.texts[`publish_ended_${d.outcome}`] ?? '', d.branch ?? '', (d.sha ?? '').slice(0, 10), clip(d.message ?? ''));
    case 'review.stalled': // the card by the composer says why
      return props.texts.review_stalled_line;
    case 'x.project.added': {
      const n = (d.files?.added ?? 0) + (d.files?.changed ?? 0) + (d.files?.deleted ?? 0);
      return format(props.texts[n > 1 ? 'project_added_line' : n ? 'project_added_line_one' : 'project_added_line_none'], userName(item.userId), n);
    }
    case 'x.project.saved': {
      const n = (d.files?.added ?? 0) + (d.files?.changed ?? 0) + (d.files?.deleted ?? 0);
      return n > 1 ? format(props.texts.project_saved_line, n) : props.texts[n ? 'project_saved_line_one' : 'project_saved_line_none'];
    }
    case 'x.project.unsaved':
      return unsavedText(d, props.texts);
    case 'x.preview.started':
      return format(props.texts.preview_started_line, appPorts(d.ports));
    case 'x.preview.ports':
      return format(props.texts.preview_ports_line, appPorts(d.ports));
    case 'x.preview.stopped':
      return format(props.texts.preview_stopped_line, props.texts[`preview_reason_${d.reason}`] ?? d.reason ?? '');
    case 'x.preview.crashed':
      if (d.status === 'lost') return props.texts.preview_crashed_lost;
      return format(props.texts.preview_crashed_line, d.status ?? '');
    case 'x.memory.shared': // one whose call the chat doesn't show
      return format(props.texts.memory_shared_line, clip([...d.added ?? [], ...d.removed ?? []].join(' · ')));
    case 'memory.reviewed': {
      const note = memoryNote(d);
      if (!d.entry && !d.match) { // only the owner sees what memory holds
        return format(d.action === 'remove' ? props.texts.memory_reviewed_hidden_remove : d.action === 'replace' ? props.texts.memory_reviewed_hidden_replace : props.texts.memory_reviewed_hidden_add, note);
      }
      if (d.action === 'remove') return format(props.texts.memory_reviewed_remove, note, clip(d.match ?? ''));
      return format(d.action === 'replace' ? props.texts.memory_reviewed_replace : props.texts.memory_reviewed_add, note, clip(d.entry ?? ''));
    }
  }
  return format(props.texts.extension, item.kind);
}

function memoryNote(d: any): string {
  return d.note === 'repo' ? props.texts.memory_note_repo : d.note === 'user' ? 'USER.md' : 'MEMORY.md';
}

// the Memory page row of a change, for its owner: only they get its commit and the pages' URLs
function memoryChangeUrl(note: string, commit: string | undefined): string {
  const page = note === 'repo' || note === 'mine' ? props.repoMemoryUrl : props.memoryUrl;
  return page && commit ? `${page}?change=${encodeURIComponent(commit)}#change-${encodeURIComponent(commit)}` : '';
}

// a memory tool step's change: the owner gets the call's note and its answer's commit back whole, anyone else neither
function toolMemoryChangeUrl(item: Extract<ChatItem, {type: 'tool'}>): string {
  if (!/^(mcp__anorak__)?memory$/.test(item.tool)) return '';
  try {
    return memoryChangeUrl(JSON.parse(item.input).note, JSON.parse(item.output).commit);
  } catch {
    return ''; // an answer an engine wrapped
  }
}

// the agent's work folds into runs; open ones are kept by their steps' keys too, so a run stays open as it grows,
// when two runs join, and when live thinking turns durable
const rows = computed(() => chatRows(items.value));
const paired = computed(() => approvalCalls(items.value));
// a long task shows the latest turns it opened with, and the earlier ones a batch at a time, keeping the reader's place
const turnBatch = 10;
const shownTurns = shallowRef(turnBatch);
const firstRow = computed(() => firstShownRow(rows.value, loadedHead, shownTurns.value));
const shownRows = computed(() => (historyIn.value ? rows.value.slice(firstRow.value) : []));
watch([firstRow, historyIn], () => {
  if (historyIn.value) shownTurns.value = turnsShown(rows.value, loadedHead, shownTurns.value);
});
const prepending = shallowRef(false);
async function showEarlierTurns() {
  const anchor = chatLog.value!.firstElementChild!;
  const top = anchor.getBoundingClientRect().top;
  follow = false; // a frame already asked for stays where the reader is
  prepending.value = true;
  shownTurns.value += turnBatch;
  await nextTick();
  scrollerOf(anchor).scrollBy(0, anchor.getBoundingClientRect().top - top);
  prepending.value = false;
  if (!earlierButton.value) chatLog.value!.focus({preventScroll: true});
}
// showEvent opens an event's row, showing earlier turns until it is shown
async function showEvent(seq: number) {
  const i = rows.value.findIndex((r) => r.key === `e${seq}`);
  if (i === -1) return;
  follow = false;
  while (firstRow.value > i) shownTurns.value += turnBatch;
  await nextTick();
  const row = document.querySelector<HTMLElement>(`#agent-e${seq}`);
  if (!row) return;
  if (row instanceof HTMLDetailsElement) row.open = true;
  row.scrollIntoView({block: 'center'});
  row.querySelector('summary')?.focus({preventScroll: true});
}
// chatHasSubAgent waits for the history; false when the chat has no such step for the reader, or couldn't be read
const historyState = computed(() => (historyIn.value ? 'in' : ['gone', 'error'].includes(connection.value) ? 'failed' : 'loading'));
async function chatHasSubAgent(seq: number): Promise<boolean> {
  if (historyState.value === 'loading') {
    await new Promise<void>((resolve) => {
      const stop = watch(historyState, (state) => {
        if (state === 'loading') return;
        stop();
        resolve();
      });
    });
  }
  return historyIn.value && runOfStep(rows.value, `e${seq}`) !== -1;
}
// showSubAgent scrolls the chat to a sub-agent's call in its turn's work, opened and outlined
async function showSubAgent(seq: number): Promise<boolean> {
  const i = runOfStep(rows.value, `e${seq}`);
  if (i === -1) return false;
  const run = rows.value[i];
  if (run.type === 'work') openRuns.add(run.key);
  follow = false;
  while (firstRow.value > i) shownTurns.value += turnBatch;
  await nextTick();
  const step = document.querySelector<HTMLElement>(`#agent-e${seq}`);
  if (!step) return false;
  for (let fold = step.closest('details'); fold; fold = fold.parentElement!.closest('details')) fold.open = true; // also what it is folded in: another sub-agent's row, its later steps
  foundKey.value = `e${seq}`;
  step.scrollIntoView({block: 'center'});
  step.querySelector('summary')?.focus({preventScroll: true});
  return true;
}
// a search hit opens the task at its event (#agent-e<seq>), outlined, once the history holds it, with a find bar for
// its words (?find=) that steps through the other events holding them
const foundSeq = Number(/^#agent-e(\d+)$/.exec(window.location.hash)?.[1] ?? 0);
const foundKey = shallowRef(foundSeq ? `e${foundSeq}` : '');
const findQuery = new URLSearchParams(window.location.search).get('find')?.trim() ?? '';
const findAsked = findWords(findQuery).length > 0;
const findOpen = shallowRef(findAsked);
const findKeys = computed(() => (findOpen.value && historyIn.value ? findRows(rows.value, findWords(findQuery)) : []));
const findAt = computed(() => findKeys.value.indexOf(foundKey.value));
function findStep(by: number) {
  const keys = findKeys.value, at = findAt.value;
  if (!keys.length) return;
  const key = keys[at === -1 ? (by > 0 ? 0 : keys.length - 1) : (at + by + keys.length) % keys.length]; // from outside the matches: the first, or the last
  foundKey.value = key;
  showEvent(Number(key.slice(1)));
}
function closeFind() {
  findOpen.value = false;
  foundKey.value = '';
  CSS.highlights?.delete('agent-find');
  const url = new URL(window.location.href);
  url.searchParams.delete('find');
  url.hash = '';
  window.history.replaceState(window.history.state, '', url);
}
function findKey(e: KeyboardEvent) {
  if (e.key === 'Escape') closeFind();
  else if (e.key === 'Enter' && !e.isComposing) findStep(e.shiftKey ? -1 : 1);
  else return;
  e.preventDefault();
}
if (foundSeq || findAsked) {
  const stop = watch([historyIn, rows], () => {
    if (!historyIn.value) return;
    stop();
    if (rows.value.some((r) => r.key === foundKey.value)) showEvent(foundSeq);
    else if (findKeys.value.length) findStep(1);
  });
}
function escapeFind(e: KeyboardEvent) { // Esc anywhere but where it means something else
  const target = e.target as HTMLElement;
  if (e.key !== 'Escape' || e.defaultPrevented || !findOpen.value || target.closest('.agent-find, .agent-sub-view, a, button, summary, input, textarea, select, dialog, .ui.modal') || target.isContentEditable) return;
  e.preventDefault(); // it closed the find bar, not also a sub-agent
  closeFind();
}
document.addEventListener('keydown', escapeFind);
onBeforeUnmount(() => document.removeEventListener('keydown', escapeFind));
let marking = 0;
watch([findKeys, shownRows, () => Object.keys(html).length], async () => { // marks the words in the shown rows holding them, again when a row is drawn; browsers without custom highlights mark nothing
  const run = ++marking, keys = findKeys.value;
  if (!findOpen.value || !CSS.highlights) return;
  await nextTick();
  if (run !== marking) return; // a later change marks them
  const words = findWords(findQuery);
  const ranges = keys.flatMap((key) => {
    const row = document.querySelector(`#agent-${key}`);
    return row ? highlightRanges(row, words) : [];
  });
  CSS.highlights.set('agent-find', new Highlight(...ranges));
});
const openRuns = reactive(new Set<string>());
const openSteps = reactive(new Set<string>()); // the steps and sub-agents' rows the reader opened, and what they unfolded in them
function setStepOpen(key: string, open: boolean) {
  if (open) openSteps.add(key);
  else openSteps.delete(key);
}
const runOpen = (run: WorkRun) => openRuns.has(run.key) || run.steps.some((s) => openRuns.has(s.key));
function toggleRun(run: WorkRun, e: Event) {
  const open = (e.target as HTMLDetailsElement).open;
  for (const key of [run.key, ...run.steps.map((s) => s.key)]) {
    if (open) openRuns.add(key);
    else openRuns.delete(key);
  }
}

const permissionSettingsUrl = `${window.config.appSubUrl}/user/settings/agents`;

function permissionLine(p: PermissionCard): string {
  return [p.group_name, props.texts[`permission_undo_${p.undo}`] ?? props.texts.permission_undo_unknown, ...p.touches ?? []].join(' · ');
}

function permissionRequest(p: PermissionCard): string {
  const r = p.request;
  let text = `${r.method} ${r.path}`;
  if (r.body !== undefined) text += `\n${JSON.stringify(r.body, null, 2)}`;
  if (r.body_cut) text += `\n${props.texts.permission_body_cut}`;
  return text;
}

const workingText = computed(() => {
  const subAgents = runningSubAgents(rows.value).length, call = runningCall(rows.value);
  return subAgents || call ? workingLine(subAgents, call, props.texts) : props.texts[task.value.status === 'queued' ? 'queued' : 'working'];
});

// writing: what the doer may do comes with the state; the server checks every operation anyway
const may = computed(() => state.value.may);
const waitsOnDriver = computed(() => ['plan_ready', 'idle', 'stopped', 'failed'].includes(task.value.status));
const takesMessage = computed(() => waitsOnDriver.value || task.value.status === 'done'); // a message reopens a completed task
const draft = shallowRef(taskDraft(props.repoId, props.state.task.index));
watch(() => [task.value.status, task.value.sub_agents_running], (now, before) => {
  if (now.some((v, i) => v !== before[i])) window.dispatchEvent(new Event(taskListedEvent)); // its row in the sidebar, live for every reader
});
watch(draft, (text) => saveTaskDraft(props.repoId, task.value.index, text)); // a send or comment empties it
const mode = shallowRef('');
// an engine without a planning mode Anorak checked, such as an agent from the ACP list, can't plan
const plans = computed(() => window.config.engines.find((e) => e.name === task.value.engine)?.plans ?? true);
const queued = computed(() => (state.value.queued && state.value.queued.id !== sentQueued.value ? state.value.queued : null)); // the driver's message waiting for the turn to end
const sendMode = computed(() => mode.value || (plans.value ? interrupts.value && queued.value?.mode || asked.value : 'build')); // text added to a waiting message keeps its mode
const editing = shallowRef(''); // the revision whose plan is being edited
const editOutdated = computed(() => Boolean(editing.value) && !items.value.some((i) => i.type === 'plan' && i.latest && i.revisionId === editing.value));
const planDraft = shallowRef('');
const stepsDraft = ref<PlanStep[]>([]); // the edited plan's steps, none for a single issue
const editedSteps = shallowRef<PlanStep[]>([]); // the steps of the revision being edited, to send stepsDraft only when changed
const stepsReady = computed(() => stepsDraft.value.length !== 1 && stepsDraft.value.every((s) => s.title.trim()));
const busy = shallowRef(''); // the action on its way, one at a time
// the notes on lines of Changes, which write in the reply box too: the caret stays where it was in it
const replyText = computed({get: () => draft.value, set: (text) => {
  const box = composerInput.value;
  if (box && box === document.activeElement) { // the editor maps its caret through the change itself
    const [start, end] = [box.selectionStart, box.selectionEnd].map((at) => (text.startsWith(box.value.slice(0, at)) ? at : Math.max(0, text.length - (box.value.length - at))));
    nextTick(() => box.setSelectionRange(start, end));
  }
  draft.value = text;
}});
const lineNotes = useLineNotes(props.repoId, props.state.task.index, replyText, computed(() => busy.value === 'send' || busy.value === 'send_now'), props.texts);
const notice = shallowRef('');
watch([draft, editing], () => { notice.value = '' });

const errorTexts: Record<string, string> = {
  stale: 'err_stale', invalid_transition: 'err_stale', signed_out: 'err_signed_out', forbidden: 'err_forbidden',
  not_eligible: 'err_not_eligible', not_connected: 'err_not_connected', no_server: 'err_no_server', too_large: 'err_too_large', takeover_running: 'err_takeover_running',
  already_approved: 'err_stale', queue_moved: 'err_queue_moved', no_base: 'err_no_base', no_host: 'err_no_host', no_own_host: 'err_no_own_host', not_mapped: 'err_not_mapped', damaged: 'damaged',
  too_many: 'err_issue_too_many', invalid: 'err_issue_invalid', invalid_attachment: 'err_attachment', effort_unsupported: 'err_effort_unsupported',
  push_failed: 'err_upstream_push', upstream_refused: 'err_upstream', token_refused: 'err_upstream', rate_limited: 'err_upstream', upstream_failed: 'err_upstream',
  upstream_unreachable: 'err_upstream', fetch_failed: 'err_upstream', fetching: 'err_upstream', closed: 'git_upstream_blocker_closed', no_sign_in: 'git_upstream_blocker_no_sign_in',
  no_branch: 'git_upstream_blocker_no_branch', same_files: 'git_upstream_blocker_same_files', no_upstream_base: 'git_upstream_blocker_no_upstream_base',
  nothing_to_send: 'git_upstream_blocker_nothing_to_send', not_ready: 'git_blocker_no_checkpoint', nothing_ahead: 'git_blocker_nothing_ahead',
  unknown: 'git_blocker_unknown', upstream: 'git_blocker_upstream', pull_exists: 'git_blocker_pull_exists',
  not_offered: 'epic_card_err_not_offered', steps_started: 'epic_card_err_steps_started',
};
// the Repos card's refusals, some of whose codes other commands use for other things
const reposErrorTexts: Record<string, string> = {
  ...errorTexts, name_needed: 'repos_err_name_needed', name_changed: 'repos_err_name_changed', exists: 'repos_err_exists',
  too_many: 'repos_err_too_many', added_repo_private: 'repos_err_private', refused: 'repos_err_refused', collision: 'repos_err_collision',
  project_mode: 'repos_blocked_project_mode', same_files: 'repos_blocked_same_files', pipeline_task: 'repos_blocked_pipeline_task', not_available: 'repos_blocked_not_available',
  merge_running: 'repos_err_merge_running', moved: 'repos_err_moved', incomplete: 'repos_err_incomplete', has_pull: 'repos_err_has_pull',
  no_permission: 'repos_wait_hidden', nothing_to_merge: 'repos_err_moved', no_checkpoint: 'repos_err_no_checkpoint', not_missing: 'repos_err_moved',
};

async function act(name: string, path: string, body: Record<string, any>, done?: () => void, errors = errorTexts) {
  if (busy.value) return;
  busy.value = name;
  notice.value = '';
  const result: CommandResult = await runCommand(`${props.taskUrl}${path}`, body);
  busy.value = '';
  if (result.ok) {
    if (result.seq) lastSeq = Math.max(lastSeq, result.seq); // a send upstream answers its preview, no seq
    done?.();
  }
  else notice.value = props.texts[errors[result.error] ?? 'err_failed'];
  feed.refresh({state: true}); // the answer, and whatever moved meanwhile, show without a reload; its receipt may have hidden delete
}

// attachments: uploaded as they're added, then sent with the message, which links them to the task
// thumb: a small copy of a picture the Preview tab took
type Upload = {key: number, name: string, uuid: string, state: 'uploading' | 'done' | 'failed', thumb?: string};
const uploads: Upload[] = reactive([]);
let uploadKeys = 0;
const uploading = computed(() => uploads.some((u) => u.state === 'uploading'));
const uploaded = computed(() => uploads.filter((u) => u.state === 'done').map((u) => u.uuid));
const fileInput = useTemplateRef<HTMLInputElement>('fileInput');

function roomForFile(): boolean {
  if (uploads.filter((u) => u.state !== 'failed').length < props.attach.max_files) return true;
  notice.value = format(props.texts.attach_too_many, props.attach.max_files);
  return false;
}

async function addFiles(files: File[], thumb = '') {
  for (const file of files) {
    if (!roomForFile()) return;
    const upload: Upload = reactive({key: ++uploadKeys, name: file.name, uuid: '', state: 'uploading', thumb});
    uploads.push(upload);
    try {
      upload.uuid = await uploadAttachment(`${props.taskUrl}/attachments`, file);
      upload.state = 'done';
      if (!uploads.includes(upload)) removeUpload(upload); // its chip was removed while it uploaded
    } catch {
      upload.state = 'failed';
      notice.value = format(props.texts.attach_failed, file.name);
    }
  }
}

async function removeUpload(upload: Upload) {
  if (uploads.includes(upload)) uploads.splice(uploads.indexOf(upload), 1);
  if (upload.uuid) await removeAttachment(`${props.taskUrl}/attachments`, upload.uuid);
}

function onFilesChosen(e: Event) {
  const input = e.target as HTMLInputElement;
  addFiles(Array.from(input.files ?? []));
  input.value = '';
}

// files dropped on the box or pasted in it are attached, before the editor could insert a file's text (capture phase)
function onComposerDrop(e: DragEvent) {
  const files = Array.from(e.dataTransfer?.files ?? []);
  if (!files.length) return;
  e.preventDefault();
  e.stopPropagation();
  if (props.attach.enabled && may.value.drive && composerOpen.value) addFiles(files);
}

function onComposerPaste(e: ClipboardEvent) {
  const files = pastedFiles(e);
  if (!files.length || !props.attach.enabled || !may.value.drive || !composerOpen.value || !replyBox.value?.element().contains(e.target as Node)) return;
  e.preventDefault();
  e.stopPropagation();
  addFiles(files);
}

const taskArtifactsUrl = computed(() => `${props.artifactsUrl}/${task.value.index}`);
const attachmentUrl = (id: string) => `${props.taskUrl}/attachments/${encodeURIComponent(id)}`;
const isImage = (name: string) => /\.(?:png|jpe?g|gif|webp|avif)$/i.test(name); // not svg, which a page can't show safely inline
// a message sent while a turn runs or waits on an approval waits for it to end, unless its driver stops the turn for it
const interrupts = computed(() => working.value || task.value.status === 'needs_you');
const composerOpen = computed(() => takesMessage.value || interrupts.value);
const composerNote = computed(() => { // what sending does now
  if (queuedKeeps.value) return props.texts.ai_queued_keeps;
  if (interrupts.value) return draft.value.trim() || uploads.length ? props.texts[`composer_queues${inLoop.value ? '_loop' : ''}${touchScreen ? '_touch' : ''}`] : '';
  if (task.value.status !== 'done') return '';
  return task.value.archived ? props.texts.composer_archived : props.texts.composer_done;
});
const composerPlaceholder = computed(() => {
  if (!may.value.drive) return props.texts.comment_placeholder;
  return interrupts.value && queued.value ? props.texts.queued_placeholder : props.texts.message_placeholder;
});
const sendHint = computed(() => (may.value.drive && interrupts.value ? props.texts[isMac ? 'queue_hint_mac' : 'queue_hint'] : props.texts.send_hint));
const sendTitle = computed(() => {
  if (uploading.value) return props.texts.attach_uploading;
  return interrupts.value ? props.texts[touchScreen ? 'queue' : 'queue_title'] : props.texts.send;
});
const canSend = computed(() => composerOpen.value && !uploading.value && Boolean(draft.value.trim() || uploaded.value.length));
const showsStop = computed(() => interrupts.value && may.value.manage && !draft.value.trim() && !uploads.length && !voiceState.value); // the send button stops the turn while there's nothing to send

function send(now = false) {
  if (!canSend.value) return;
  const sent = uploaded.value;
  const reopens = task.value.status === 'done';
  const text = draft.value;
  const notes = new Map(lineNotes.list.filter((n) => inReply(text, n)).map((n) => [n.id, n.text]));
  act(now ? 'send_now' : 'send', '/messages', {text: text.trim(), mode: sendMode.value, attachments: sent, ...sendWhen(state.value, interrupts.value, now, head())}, () => {
    if (reopens) notNowToMerged();
    draft.value = afterSend(draft.value, text);
    if (notes.size) lineNotes.sent(notes);
    mode.value = '';
    uploads.splice(0, uploads.length, ...uploads.filter((u) => !sent.includes(u.uuid))); // files added meanwhile stay
  });
}

// sending while files upload sends once they're up
const sendAfterUploads = shallowRef<'' | 'send' | 'send_now'>('');
function requestSend(now = false) {
  if (voiceHolds()) return;
  if (uploading.value && composerOpen.value) sendAfterUploads.value = now ? 'send_now' : 'send';
  else send(now);
}
watch(uploading, (still) => {
  if (still || !sendAfterUploads.value) return;
  const now = sendAfterUploads.value === 'send_now';
  sendAfterUploads.value = '';
  if (!uploads.some((u) => u.state === 'failed')) send(now); // with a file failed, its driver decides: remove it or add it again
});

const sendQueued = () => act('send_queued', '/messages', {text: '', mode: queued.value!.mode, ...nowWith(state.value)});
const removeQueued = () => act('unqueue', '/queue/remove', {queued: queued.value!.id});
function editQueued() {
  const q = queued.value!;
  act('unqueue', '/queue/remove', {queued: q.id, keep_files: true}, () => {
    draft.value = takenBack(q.text, draft.value);
    mode.value = q.mode;
    uploads.unshift(...(q.attachments ?? []).map((f) => ({key: ++uploadKeys, name: f.name, uuid: f.id, state: 'done' as const})));
    nextTick(() => replyBox.value?.focus());
  });
}
function comment() {
  if (voiceHolds()) return;
  const text = draft.value;
  if (text.trim()) act('comment', '/comments', {text: text.trim()}, () => { draft.value = afterSend(draft.value, text) });
}
const copyMessage = (e: MouseEvent, text: string) => copyToClipboardWithFeedback(e.currentTarget as HTMLElement, text);
const approve = (revisionId: string) => act('approve', '/plan/approve', {revision_id: revisionId}, () => { mode.value = '' });
const startEdit = (item: Extract<ChatItem, {type: 'plan'}>) => {
  editing.value = item.revisionId;
  planDraft.value = item.text;
  editedSteps.value = item.steps;
  stepsDraft.value = item.steps.map((st) => ({title: st.title, text: st.text ?? ''}));
};
const saveEdit = () => {
  if (!planDraft.value.trim() || !stepsReady.value) return;
  const steps = stepsDraft.value.map((st) => ({title: st.title.trim(), text: (st.text ?? '').trim()}));
  const changed = JSON.stringify(steps) !== JSON.stringify(editedSteps.value.map((st) => ({title: st.title, text: st.text ?? ''})));
  act('edit', '/plan', {revision_id: editing.value, text: planDraft.value.trim(), ...(changed ? {steps} : {})}, () => { editing.value = '' });
};
const answer = (requestId: string, decision: string) => act(`answer_${decision}`, `/approvals/${encodeURIComponent(requestId)}`, {decision}, () => {
  nextTick(() => replyBox.value?.focus()); // the card goes, and focus with it
});
// an add_repo card's public name is changed by denying the card and telling the agent the name, which it asks with again
const editName = (requestId: string, name: string) => act('answer_deny', `/approvals/${encodeURIComponent(requestId)}`, {decision: 'deny'}, () => {
  draft.value = withLine(draft.value, format(props.texts.approval_edit_name_text, name)); // never drops what the driver was writing
  nextTick(() => replyBox.value?.focus());
});
const stop = () => act('stop', '/stop', {});
const openPull = () => act('pull', '/pull', {});
// Add to the project: a refusal shows on its card, not by the composer, until the branch or the project moves on
const addFailure = shallowRef<AddFailure | null>(null);
watch(() => `${git.value?.project?.state} ${git.value?.project?.head} ${git.value?.project?.base}`, () => { if (busy.value !== 'add') addFailure.value = null });
async function addToProject(keep?: ClashSide) {
  if (busy.value) return;
  busy.value = 'add';
  const {head} = git.value!.project!, base = addFailure.value?.clash?.base;
  addFailure.value = null;
  const result = await runCommand(`${props.taskUrl}/add`, {head, ...(keep && {on_clash: keep, base})});
  if (result.ok) lastSeq = Math.max(lastSeq, result.seq ?? 0);
  else addFailure.value = {error: result.error, message: result.message};
  if (!result.ok && result.error === 'clash') addFailure.value!.clash = {head: head!, base: result.current!.base, paths: result.current!.paths, kept: result.current!.base === base ? keep : undefined};
  await gitFeed.refresh();
  busy.value = '';
  feed.refresh({state: true});
}
// the third answer to a clash: a Work turn that merges the project into the chat's branch, which can then be added
const mergeClash = () => act('merge_clash', '/messages', {
  text: format(props.texts.project_clash_merge_text, git.value!.branch!.base, addFailure.value!.clash!.paths.join(', ')), mode: 'build', after_seq: head(),
}, () => { addFailure.value = null });
// leaving is what completing or deleting the task asks, which in a project first says when its work isn't there yet
async function leaving(what: 'close' | 'delete') {
  if (!task.value.project) return props.texts[`${what}_body`];
  busy.value = what;
  const note = await projectNote(props.taskUrl, {notIn: props.texts.project_not_in_yet, unknown: props.texts.project_not_in_unknown});
  busy.value = '';
  return note + props.texts[`project_${what}_body`];
}

// the Repos card's commands (docs/anorak/agents.md, "Added repos")
const setMergeOrder = (order: number[]) => act('merge_order', '/merge-order', {order}, undefined, reposErrorTexts);
const mergeAllRepos = () => act('merge_all', '/merge-all', git.value!.merge_all!.next!, undefined, reposErrorTexts);
const addRepo = (body: {repo: string, name?: string, expect?: string}) => act('add_repo', '/repos', body, undefined, reposErrorTexts);
const removeRepo = (repo: string) => act('remove_repo', '/repos/remove', {repo}, undefined, reposErrorTexts);
const restoreRepo = (repo: string) => act('restore_repo', '/repos/restore', {repo}, undefined, reposErrorTexts);
function askFix(text: string) {
  draft.value = withLine(draft.value, text);
  focusReplyEnd();
}
async function askPage({text, picture}: PageQuestion) { // the Preview tab's question about the page it shows, for the driver to write on
  if (!may.value.drive || !composerOpen.value) return;
  const attaches = picture && props.attach.enabled && takesPng(props.attach.accept);
  if (attaches) {
    if (!roomForFile()) return;
    addFiles([picture.file], picture.thumb);
  }
  draft.value = `${withLine(draft.value, text)} `;
  focusReplyEnd();
  await nextTick(); // a changed draft clears the notice
  if (!attaches) notice.value = props.texts.preview_ask_page_no_picture;
}
function sendNotes(paths: string[]) { // the notes on Changes go into the box, for the driver to send
  lineNotes.put(paths);
  focusReplyEnd();
}
function focusReplyEnd() {
  nextTick(() => {
    const box = replyBox.value;
    if (!box) return;
    box.focus();
    box.select(box.value().length); // the cursor after the words, to go on writing
  });
}

const upstreamCount = (u: UpstreamPreview) => `${u.commits.length}${u.more ? '+' : ''}`;
async function sendUpstream() {
  const u = upstream.value;
  if (!u?.head_sha || busy.value) return;
  const body = format(props.texts.upstream_confirm_body, upstreamCount(u), u.target ?? u.upstream, u.head_branch, u.upstream);
  if (!await confirmModal({header: props.texts.upstream_confirm_header, content: body})) return;
  await act('upstream', '/upstream', {head_sha: u.head_sha});
  await readUpstream();
}
// a private upstream Anorak can't fetch by itself: fetched with the reader's own sign-in
async function fetchUpstream() {
  await act('upstream_fetch', '/upstream/fetch', {});
  await readUpstream();
}

// the review loop stopped for the driver: send the findings back, or set the card aside for this stop
const stalledDismissed = shallowRef(-1);
const showStalled = computed(() => Boolean(task.value.review_stalled) && may.value.drive && waitsOnDriver.value && stalledDismissed.value !== stalledSeq.value);
const sendFindings = () => act('send', '/messages', {text: format(props.texts.review_findings_message, findings.value), mode: 'build', after_seq: head()});
const dismissStalled = () => { stalledDismissed.value = stalledSeq.value };
const resume = () => act('resume', '/resume', {after_seq: head()});

// a merged pull request asks to close the task, until it is closed or someone says not now to that pull request here
const mergedDismissed = shallowRef(''); // the key said not now to on this page, which storage may not keep
const dismissMerged = () => {
  mergedDismissed.value = mergedDismissKey.value;
  localUserSettings.setBoolean(mergedDismissKey.value, true);
};
// the merged pull request the close bar is about: the repo's own, while no work followed it, or the one upstream
const mergedPull = computed(() => {
  if (git.value?.repos_merged === false) return null; // an added repo's pull request isn't merged yet
  if (git.value?.pull?.state === 'merged' && git.value.branch?.state === 'merged') return {key: `${git.value.pull.index}`, name: `#${git.value.pull.index}`};
  const u = upstream.value;
  return u?.pr_state === 'merged' ? {key: `upstream:${u.pr_number}`, name: `${u.upstream}#${u.pr_number}`} : null;
});
const mergedDismissKey = computed(() => `agents-close-merged:${props.taskUrl}:${mergedPull.value?.key ?? ''}`);
const askCloseMerged = computed(() => may.value.manage && task.value.status !== 'done' && !working.value && mergedPull.value !== null &&
  mergedDismissed.value !== mergedDismissKey.value && !localUserSettings.getBoolean(mergedDismissKey.value));
const closeMerged = () => act('close', '/close', {});

// reopening, by Reopen or by sending, says not now to the merged pull request's prompt, which would otherwise ask to
// complete the task again at once
let notNowLater = false; // a reopen before the pull requests were read, which says not now once they are
function notNowToMerged() {
  if (mergedPull.value) dismissMerged();
  else if (!git.value) notNowLater = true;
}
watch(git, () => {
  if (!notNowLater) return;
  notNowLater = false;
  if (mergedPull.value) dismissMerged();
});
const reopen = () => act('reopen', '/reopen', {}, notNowToMerged);

// renaming: the title becomes an input in place; Enter or leaving it saves, Esc cancels
const renaming = shallowRef(false);
const titleDraft = shallowRef('');
const titleInput = useTemplateRef<HTMLInputElement>('titleInput');
const titleButton = useTemplateRef<HTMLButtonElement>('titleButton');
async function startRename() {
  titleDraft.value = task.value.title;
  renaming.value = true;
  await nextTick();
  titleInput.value!.focus(); // brought into view too, from the jump box
  titleInput.value!.select();
}
async function endRename(save: boolean, byKey = false) {
  if (!renaming.value) return; // the blur that follows Enter or Esc
  renaming.value = false;
  if (byKey) nextTick(() => titleButton.value?.focus());
  const title = titleDraft.value.trim();
  if (!save || !title || (title === task.value.title && !byKey)) return; // Enter on the same text keeps an automatic title for good
  state.value = {...state.value, task: {...task.value, title}};
  const result = await runCommand(`${props.taskUrl}/title`, {title});
  if (result.ok) {
    if (result.seq) lastSeq = Math.max(lastSeq, result.seq);
    if (result.title) state.value = {...state.value, task: {...task.value, title: result.title}}; // as stored, a secret redacted
  } else {
    showErrorToast(props.texts.rename_failed);
  }
  feed.refresh({state: true}); // after a refusal, the title the task has
}
function renameKey(e: KeyboardEvent) {
  if (e.key === 'Enter' && !e.isComposing) {
    e.preventDefault();
    endRename(true, true);
  } else if (e.key === 'Escape') {
    e.preventDefault();
    endRename(false, true);
  }
}
watch(() => task.value.title, (title, was) => {
  const page = pageTitle();
  if (page.startsWith(was)) setPageTitle(title + page.slice(was.length));
});

async function close() {
  if (busy.value) return;
  if (await confirmModal({header: props.texts.close_header, content: await leaving('close'), confirmButtonColor: 'red'})) act('close', '/close', {});
}
async function remove() {
  if (busy.value) return;
  const confirmed = await confirmDelete({header: props.texts.delete_header, body: await leaving('delete'), branch: task.value.branch || undefined, branchLabel: props.texts.delete_branch});
  if (!confirmed) return;
  busy.value = 'delete';
  notice.value = '';
  const result = await deleteTask(`${props.taskUrl}/delete`, {branch: confirmed.branch});
  busy.value = '';
  if (result.ok || result.error === 'not_found') {
    window.location.assign(props.taskUrl.replace(/\/\d+$/, '')); // the task is gone, so back to the list
    return;
  }
  notice.value = props.texts[deleteRefusals.has(result.error!) ? `delete_${result.error}` : errorTexts[result.error!] ?? 'err_failed'];
  feed.refresh();
}

async function takeOver() {
  if (await confirmModal({header: props.texts.takeover_header, content: format(props.texts.takeover_body, userName(task.value.driver_id))})) {
    act('takeover', '/takeover', {driver_id: task.value.driver_id});
  }
}

const archive = () => act('archive', '/archive', {});
const pinSet = shallowRef<boolean | null>(null); // set just now, over a state read before it
const pinned = computed(() => pinSet.value ?? Boolean(task.value.pinned));
async function togglePin() {
  if (busy.value) return;
  const pin = !pinned.value;
  busy.value = 'pin';
  const result = await runCommand(`${props.taskUrl}/${pin ? 'pin' : 'unpin'}`, {});
  busy.value = '';
  if (result.ok) tellPinned({url: props.taskUrl, pinned: pin});
  else showErrorToast(props.texts[errorTexts[result.error] ?? 'err_failed']); // whoever only reads the task has no reply box to say it above
}
const stopPinned = onPinned(async ({url, pinned: on}) => { // here or in the task list's menu
  if (url !== props.taskUrl) return;
  pinSet.value = on;
  await feed.refresh({state: true}); // done once a state read after the pin is in, or failed
  if (connection.value === 'error') state.value = {...state.value, task: {...task.value, pinned: on}};
  pinSet.value = null;
});
onBeforeUnmount(stopPinned);

// the task's actions, for the buttons here and the jump box's This task
const offers = computed(() => taskOffers({
  may: may.value, status: task.value.status, archived: task.value.archived, signedIn: Boolean(window.config.signedUserId), renaming: renaming.value,
  opensPull: offersPull(git.value), adds: offersAdd(git.value), plansNext: sendMode.value === 'plan', plans: plans.value,
}));
const rowsNow = computed((): TaskAction[] => {
  if (busy.value) return []; // one at a time
  const t = props.texts, onPlan = sendMode.value === 'plan';
  const all: Record<TaskActionID, Omit<TaskAction, 'id'>> = {
    take_over: {label: t.take_over, icon: 'octicon-arrow-switch', run: takeOver},
    stop: {label: t.stop, icon: 'octicon-square-fill', run: stop},
    resume: {label: t.resume, icon: 'octicon-play', run: resume},
    close: {label: t.close, icon: 'octicon-check', run: close},
    reopen: {label: t.reopen, icon: 'octicon-issue-reopened', run: reopen},
    archive: {label: t.archive, icon: 'octicon-archive', run: archive},
    pin: pinned.value ? {label: t.unpin, icon: 'octicon-pin-slash', run: togglePin} : {label: t.pin, icon: 'octicon-pin', run: togglePin},
    rename: {label: t.rename, icon: 'octicon-pencil', run: startRename, keys: 'F2'},
    add: {label: t.project_add, icon: 'octicon-git-merge', run: () => addToProject()},
    pull: {label: t.git_open_pull, icon: 'octicon-git-pull-request', run: openPull},
    mode: {label: onPlan ? t.jump_to_work : t.jump_to_plan, icon: 'octicon-list-unordered', hint: onPlan ? t.jump_on_plan : t.jump_on_work, run: () => { mode.value = onPlan ? 'build' : 'plan' }},
    delete: {label: t.jump_delete, icon: 'octicon-trash', run: remove, red: true},
  };
  return taskActions.filter((id) => offers.value[id]).map((id) => ({id, ...all[id]}));
});
setTaskPage({repoId: props.repoId, index: props.state.task.index, title: () => task.value.title, actions: () => rowsNow.value});
watch([rowsNow, () => task.value.title], taskPageChanged);
onBeforeUnmount(() => setTaskPage(null));

function onRenameKey(e: KeyboardEvent) {
  if (!isRenameKey(e) || !offers.value.rename || menuOpen()) return;
  e.preventDefault();
  startRename();
}

function onComposerKey(e: KeyboardEvent) {
  if (voiceBox?.key(e) || !sendsOnEnter(e)) return; // Enter while listening only stops it
  e.preventDefault();
  sendFromKey(e);
}
function sendFromKey(e: KeyboardEvent) { // Enter, or Ctrl/⌘+Enter: while the agent works that's "send now"
  const now = interrupts.value && (e.ctrlKey || e.metaKey);
  if (!may.value.drive) comment();
  else if (now && queued.value && !draft.value.trim() && !uploads.length) sendQueued();
  else requestSend(now);
}
function onBoxKey(e: KeyboardEvent) { // voice typing's keys win over the editor's own Enter, as the textarea's keydown did
  if (replyBox.value?.editor() && replyBox.value.element().contains(e.target as Node)) voiceBox?.key(e);
}

const composerInput = useTemplateRef<HTMLTextAreaElement>('composerInput');
const codeButton = useTemplateRef<HTMLButtonElement>('codeButton');
const replyBox = useReplyBox({draft, field: composerInput, button: codeButton, host: composer, onSend: sendFromKey, languages: languageSourceFor(() => props.languagesUrl)});
const codeTexts = computed(() => JSON.stringify(Object.fromEntries(['plain_text', 'hint_new_line', 'hint_leaves', 'remove', 'language', 'languages', 'search', 'in_repo', 'common', 'rest', 'none', 'pasted', 'offer_box', 'offer_dismiss']
  .map((name) => [name, props.texts[`code_box_${name}`]]))));

// voice typing in the reply box, as in Home's (agents/voice-prompt.ts), which also works while a turn runs
const voiceShown = Boolean(props.voice) && voiceTypingPossible();
const voiceState = shallowRef<VoiceState>(null);
const voiceLine = shallowRef<{message: string, trouble: boolean, admin: boolean} | null>(null);
const voiceSaid = shallowRef('');
const voiceLevels = shallowRef<number[]>([]);
const voiceTime = shallowRef('0:00');
let voiceBox: VoiceBox | null = null;
watch(composerInput, (text) => { // the box comes and goes with the right to write in it
  voiceBox?.close();
  voiceBox = text && voiceShown ? voiceTyping({
    text, box: text.parentElement!, use: 'reply', texts: {...props.voice!.texts, listening: ''}, canStart: () => !busy.value.startsWith('send') && !text.disabled, current: () => draft.value,
    view: {
      look(state) {
        voiceState.value = state;
        if (state === 'listening') sendAfterUploads.value = ''; // still writing
      },
      line: (message, trouble, admin) => voiceLine.value = message ? {message, trouble, admin} : null,
      said: (words) => voiceSaid.value = words,
      levels: (levels) => voiceLevels.value = levels,
      time: (words) => voiceTime.value = words,
    },
  }) : null;
}, {flush: 'post'});
const voiceHolds = () => { // send while listening stops it and sends nothing; while the last words come back, it waits for them
  if (!voiceBox?.active()) return false;
  voiceBox.stop();
  return true;
};
const voiceToggle = () => voiceBox!.toggle(); // the mic shows only once the box has its engine
const voiceKey = (e: KeyboardEvent) => voiceBox!.key(e);
const leaveVoice = () => voiceBox?.leave();
window.addEventListener('pagehide', leaveVoice);
onBeforeUnmount(() => {
  window.removeEventListener('pagehide', leaveVoice);
  voiceBox?.close();
});
function onComposerInput() {
  fitComposer();
  voiceBox?.typed();
}
watch(composerOpen, (open) => open || voiceBox?.stop());

// the line under the box when the task's engine is low or at a limit (docs/anorak/design/agents/token-usage.html frame 4),
// from the page's usage store, which the task list beside it refreshes
const usageWords = document.querySelector('#agent-usage-texts') ? usageTexts() : null;
const usage = shallowRef<UsageState | null>(null);
const usageNow = shallowRef(Date.now());
const usageLine = computed(() => {
  const line = usageWords && replyLine(usage.value?.limits ?? null, {engine: task.value.engine, model: task.value.model, status: task.value.status, agent: task.value.agent},
    Boolean(may.value.drive), pickEngines.value, (engine) => planAgent(codingAgents.value, state.value.engines ?? [], engine)?.model ?? '', usageNow.value);
  return line ? {...line, text: lineText(line, engineName(line.engine), usageWords!)} : null;
});
function useEngine(engine: string) {
  if (busy.value) return; // as the picker, which is disabled meanwhile
  const a = planAgent(codingAgents.value, state.value.engines ?? [], engine);
  pickModel(a ? `agent:${a.id}` : `${engine}:`); // the person's agent on it, else the engine's default model, as in the picker
  replyBox.value!.focus(); // the line goes with its button, so the focus goes back to the message
}
const usageSaid = shallowRef(''); // a screen reader hears the line once it shows or says something else, not each minute
watch(() => lineSaid(usageLine.value), () => usageSaid.value = usageLine.value?.text ?? '');
let usageOff: (() => void) | undefined;
let usageAgain: ReturnType<typeof setTimeout> | undefined;
watch(usageLine, (line) => { // the wait counts down, and the line goes at the reset, even when the store's read then fails
  clearTimeout(usageAgain);
  if (line) usageAgain = setTimeout(() => usageNow.value = Date.now(), lineUntil(line));
});
onMounted(() => {
  if (usageWords) usageOff = usageStore().subscribe((s) => {
    usage.value = s;
    usageNow.value = Date.now();
  });
});
onBeforeUnmount(() => {
  usageOff?.();
  clearTimeout(usageAgain);
});

const pickedSeq = shallowRef(0); // the suggestions a reply was sent from, hidden until a later turn suggests some
const showSuggestions = computed(() => may.value.drive && waitsOnDriver.value && suggestions.value.length > 0 && !draft.value && pickedSeq.value !== suggestionsSeq.value && !voiceState.value);
function useSuggestion(reply: string) {
  if (busy.value || sendAfterUploads.value || pickedSeq.value === suggestionsSeq.value) return;
  pickedSeq.value = suggestionsSeq.value;
  draft.value = reply;
  requestSend();
}
function onSuggestionKey(e: KeyboardEvent) {
  if (!showSuggestions.value || reviewersMenu.value?.open || composer.value!.querySelector('.ui.dropdown.active') || document.querySelector('.ui.dimmer.active')) return;
  const i = suggestionKey(e, replyBox.value?.element() ?? null, suggestions.value.length);
  if (i < 0) return;
  e.preventDefault();
  useSuggestion(suggestions.value[i]);
}
function fitComposer() {
  const el = composerInput.value;
  if (!el || replyBox.value?.editor()) return; // the editor grows by itself, to agents.css's limit
  el.style.height = 'auto';
  el.style.height = `${Math.min(el.scrollHeight, window.innerHeight * 0.5)}px`;
}
watch(draft, () => nextTick(() => {
  fitComposer();
  if (touchScreen && composer.value) liftComposer(); // a growing box keeps Send above the keyboard
}), {immediate: true}); // a kept draft fits too

// the side panel's width, dragged or keyed on its handle and kept per browser; expanded, it takes a share of the page
const widthSetting = 'agents-side-width';
const taskBody = useTemplateRef<HTMLElement>('taskBody');
const bodyWidth = shallowRef(0);
const bodyObserver = new ResizeObserver(([entry]) => { bodyWidth.value = entry.contentRect.width });
// the title stays on screen over the chat; the side column, find in page and jumps start under it, and the side column
// ends above the footer, which the end of the chat shows, so its top never slides under the title
const taskHead = useTemplateRef<HTMLElement>('taskHead');
const taskHeading = useTemplateRef<HTMLElement>('taskHeading');
const sizeVars = new Map<Element, string>();
const sizes = reactive<Record<string, number>>({}); // the same heights, for the terminal drawer's room
const sizeObserver = new ResizeObserver((entries) => {
  for (const {target} of entries) {
    const name = sizeVars.get(target)!, px = (target as HTMLElement).offsetHeight;
    sizes[name] = px;
    if (target === terminalDrawer.value) sizes.screen = target.querySelector<HTMLElement>('.agent-terminal-screen')?.offsetHeight ?? 0; // hidden until connected
    if (name.startsWith('--')) document.documentElement.style.setProperty(name, `${px}px`);
  }
});
// the terminal drawer: the driver's, on a computer; hiding it closes its connection, and the host keeps the shell. On a
// phone the button is a link to the Terminal page instead
const wideQuery = window.matchMedia('(min-width: 768px)');
const wide = shallowRef(wideQuery.matches);
const onWideChange = () => { wide.value = wideQuery.matches };
const terminalKind = computed(() => props.terminal ? terminalOffer(may.value, wide.value) : '');
const offersTerminal = computed(() => terminalKind.value === 'drawer');
const theirsTerminal = computed(() => terminalKind.value === 'theirs'); // greyed: the folder is the driver's
const theirsTip = computed(() => format(props.terminal?.texts[task.value.status === 'done' ? 'task_theirs_done' : 'task_theirs'] ?? '', userName(task.value.driver_id)));
const theirsTipId = useId();
// open is kept per task for the browser tab, so a reload brings back only a drawer the person opened here
const openKey = `agent-terminal-open:${props.taskUrl}`;
function keepOpen(open: boolean) {
  try {
    if (open) sessionStorage.setItem(openKey, '1');
    else sessionStorage.removeItem(openKey);
  } catch {
    // a reload just starts closed
  }
}
const keptOpen = () => {
  try {
    return sessionStorage.getItem(openKey) === '1';
  } catch {
    return false;
  }
};
const restoresTerminal = Boolean(props.terminal) && props.state.may.terminal && wideQuery.matches && keptOpen(); // once, as the page loads
const terminalOpen = shallowRef(restoresTerminal);
const terminalRestored = shallowRef(restoresTerminal); // a drawer the reload brought back leaves the keyboard where it is
const terminalButton = useTemplateRef<HTMLElement>('terminalButton');
const terminalDrawer = useTemplateRef<HTMLElement>('terminalDrawer');
const taskName = useTemplateRef<HTMLElement>('taskName');
const terminalTip = computed(() => `${htmlEscape(props.terminal?.texts.task_button_title ?? '')} <kbd>Ctrl</kbd> <kbd>\`</kbd>`);
let focusBefore: HTMLElement | null = null; // where the keyboard was when the person opened the drawer
const terminalPlaced = computed(() => terminalPlace(props.terminal?.texts ?? {}, task.value as {index: number, workspace_mode?: string, branch?: string}));
watch(offersTerminal, (offered) => { // before the render that removes the button and the drawer
  if (offered) return;
  const hadFocus = terminalButton.value?.contains(document.activeElement) || terminalDrawer.value?.contains(document.activeElement);
  terminalOpen.value = false;
  if (hadFocus) nextTick(() => (terminalButton.value ?? taskName.value!).focus()); // the button stays: greyed for someone else, a link on a phone
});
function toggleTerminal() {
  if (terminalOpen.value) {
    hideTerminal();
    return;
  }
  const active = document.activeElement as HTMLElement | null;
  focusBefore = active && active !== document.body ? active : null;
  terminalRestored.value = false;
  terminalOpen.value = true;
  keepOpen(true);
}
// hiding gives the keyboard back to where it was before the drawer opened, or to the button, when the drawer had it
function hideTerminal() {
  const active = document.activeElement;
  const hadFocus = !active || active === document.body || terminalDrawer.value?.contains(active);
  terminalOpen.value = false;
  keepOpen(false);
  if (!hadFocus) return;
  const back = focusBefore?.isConnected ? focusBefore : null;
  nextTick(() => (back ?? terminalButton.value)?.focus());
}
function menuOpen() {
  return reviewersMenu.value?.open || document.querySelector('.ui.dropdown.active, .ui.dimmer.active, dialog[open]');
}
function onTerminalKey(e: KeyboardEvent) { // Ctrl+` anywhere on the page, also from inside the terminal, which passes it up
  if (!terminalShortcut(e) || e.defaultPrevented || !offersTerminal.value || menuOpen()) return;
  e.preventDefault();
  if (!e.repeat) toggleTerminal(); // a held key toggles once
}

// the drawer's height, dragged or keyed on its top edge and kept per browser; what shows also fits the window, which can
// leave less room than the kept height until it grows again
const heightSetting = 'agents-terminal-height';
const storedHeight = shallowRef(clampDrawerHeight(Number(localUserSettings.getString(heightSetting, String(drawerDefault))), Infinity));
const viewHeight = shallowRef(window.innerHeight);
const onWindowResize = () => { viewHeight.value = window.innerHeight };
// under the title, pinned at agents.css's --agent-task-pinned-bottom, and above the message box and the drawer's own bars
const drawerRoom = computed(() => {
  const head = sizes['--agent-task-head-height'], composerHeight = sizes.composer, drawer = sizes['--agent-task-terminal-height'], screen = sizes.screen;
  if (head === undefined || drawer === undefined) return Infinity;
  return viewHeight.value - (50 + 12 + head + 14) - (composerHeight ?? 0) - (drawer - (screen ?? 0)) - 12;
});
const drawerHeight = computed(() => clampDrawerHeight(storedHeight.value, drawerRoom.value));
const drawerMax = computed(() => (Number.isFinite(drawerRoom.value) ? maxDrawerHeight(drawerRoom.value) : drawerHeight.value));
const drawerStyle = computed(() => ({'--agent-terminal-drawer-height': `${drawerHeight.value}px`}));
const resizingDrawer = shallowRef(false);
watch(resizingDrawer, (on) => document.body.classList.toggle('tw-select-none', on)); // the whole page, the task list too
let drawerDrag: {y: number, height: number, pointer: number} | null = null;
const saveDrawerHeight = () => localUserSettings.setString(heightSetting, String(storedHeight.value));
function startDrawerResize(e: PointerEvent) { // the mouse leaves the keyboard where it is, mostly in the terminal (mousedown.prevent)
  if (e.button !== 0 || drawerDrag) return; // a second finger doesn't take the drag over
  drawerDrag = {y: e.clientY, height: drawerHeight.value, pointer: e.pointerId};
  (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId); // the terminal under the pointer doesn't take the mouse
  resizingDrawer.value = true;
}
function moveDrawerResize(e: PointerEvent) {
  if (drawerDrag?.pointer === e.pointerId) storedHeight.value = dragHeight(drawerDrag, e.clientY, drawerRoom.value);
}
function endDrawerResize(e: PointerEvent) {
  if (drawerDrag?.pointer !== e.pointerId) return;
  drawerDrag = null;
  resizingDrawer.value = false;
  saveDrawerHeight();
}
function drawerResizeKey(e: KeyboardEvent) {
  if (e.altKey || e.ctrlKey || e.metaKey) return;
  const px = drawerHeightKey(e, drawerHeight.value, Number.isFinite(drawerRoom.value) ? drawerRoom.value : drawerHeight.value);
  if (px === null) return;
  e.preventDefault();
  storedHeight.value = px;
  saveDrawerHeight();
}
function resetDrawerHeight() {
  storedHeight.value = drawerDefault;
  saveDrawerHeight();
}
watch(terminalDrawer, (el, old) => { // the message box and the side column end above it
  if (old) {
    sizeObserver.unobserve(old);
    sizeVars.delete(old);
    delete sizes['--agent-task-terminal-height'];
    delete sizes.screen;
    drawerDrag = null; // its edge went with it, so no pointer event ends the drag
    resizingDrawer.value = false;
    document.documentElement.style.removeProperty('--agent-task-terminal-height');
  }
  if (el) {
    sizeVars.set(el, '--agent-task-terminal-height');
    sizeObserver.observe(el);
  }
});
// the side panel's Details | Preview tabs, while Preview is on for the instance; the open one and the preview's width
// are kept per task in the browser
const preview = computed(() => state.value.preview);
const taskApp = computed(() => task.value.app as TaskApp | undefined);
const keptPanel: PanelSetting = localUserSettings.getJsonObject<Record<string, PanelSetting>>(panelSettingsKey, {})[props.taskUrl] ?? {};
const sideTab = shallowRef<'details' | 'preview'>(keptPanel.tab === 'preview' && !new URLSearchParams(window.location.search).has('file') ? 'preview' : 'details');
const previewPhone = shallowRef(Boolean(keptPanel.phone));
const previewReal = shallowRef(Boolean(keptPanel.real));

// a sub-agent opened beside the chat, over the side column's cards or its Preview, which wait behind it; full screen
// without the room. The page's address names it (?sub=<seq>), so each open, switch and close is a step Back undoes
const roomQuery = window.matchMedia('(min-width: 1024px)');
const wideEnough = shallowRef(roomQuery.matches);
const onRoomChange = () => { wideEnough.value = roomQuery.matches };
const subRoom = computed(() => wideEnough.value && fileHasRoom(bodyWidth.value));
const openSub = shallowRef<number | null>(null);
const subBeside = computed(() => openSub.value !== null && subRoom.value);
const subFull = computed(() => openSub.value !== null && !subRoom.value);
const subMissing = shallowRef(false); // the address named one the task doesn't have
const gitPanel = useTemplateRef<InstanceType<typeof AgentTaskGit>>('gitPanel');
const subView = useTemplateRef<InstanceType<typeof AgentTaskSubAgentView>>('subView');
const subDialog = useTemplateRef<HTMLDialogElement>('subDialog');
const sideColumn = useTemplateRef<HTMLElement>('sideColumn');
let subFrom: HTMLElement | null = null; // what opened it, which gets the focus back
let cardsScroll = 0;

const onPreview = computed(() => Boolean(preview.value) && sideTab.value === 'preview' && !subBeside.value && wideEnough.value); // stacked, it opens full screen
watch([sideTab, previewPhone, previewReal], () => {
  localUserSettings.setJsonObject(panelSettingsKey, keepPanelSetting(localUserSettings.getJsonObject(panelSettingsKey, {}), props.taskUrl, {
    tab: sideTab.value, phone: previewPhone.value, ...(previewReal.value && {real: true}),
  }));
});
const sideTabs = ['details', 'preview'] as const;
const shownTab = computed(() => (onPreview.value ? 'preview' : 'details'));
function selectSideTab(tab: 'details' | 'preview', focus = false) {
  if (tab === 'preview' || !subBeside.value) sideTab.value = tab;
  if (tab === 'preview') closeSub(false);
  if (focus) nextTick(() => document.querySelector<HTMLElement>(`#agent-side-tab-${tab}`)?.focus());
}
function onSideTabKey(e: KeyboardEvent) {
  const at = sideTabs.indexOf(shownTab.value);
  const to = {ArrowLeft: at - 1, ArrowRight: at + 1, Home: 0, End: sideTabs.length - 1}[e.key];
  if (to === undefined) return;
  e.preventDefault();
  selectSideTab(sideTabs[(to + sideTabs.length) % sideTabs.length], true);
}
function openPreview() { // a card's Open preview
  if (!wideEnough.value) {
    openPreviewFull(document.activeElement as HTMLElement | null);
    return;
  }
  selectSideTab('preview');
}
const askPreview = (text: string) => act('send', '/messages', {text, mode: 'build', ...sendWhen(state.value, interrupts.value, false, head())});

// without the room for the side panel (drawing G of docs/anorak/design/agents/task-preview.html): one more folded line
// above the chat, which opens the preview full screen, as Changes opens there
const previewLineNow = computed(() => previewLine(preview.value, taskApp.value, may.value.drive));
const previewLineText = computed(() => {
  const line = previewLineNow.value!;
  return format(props.texts[line.text], line.text === 'preview_line_only' ? userName(task.value.driver_id) : appPorts(barPorts(taskApp.value)));
});
const previewFull = shallowRef(false);
const previewDialog = useTemplateRef<HTMLDialogElement>('previewDialog');
const previewLineButton = useTemplateRef<HTMLButtonElement>('previewLineButton');
const previewPanel = useTemplateRef<InstanceType<typeof AgentTaskPreview>>('previewPanel');
let previewFrom: HTMLElement | null = null; // what opened it, which gets the focus back
async function openPreviewFull(from: HTMLElement | null) {
  if (previewFull.value && previewDialog.value!.open) return;
  closeSub(false);
  previewFrom = from;
  if (previewFull.value) previewDialog.value!.showModal(); // closed by Esc or a phone's back, its close event not come yet
  else previewFull.value = true;
  await nextTick();
  previewPanel.value?.focusChat();
}
// leavePreviewFull takes the frame out before the panel moves, so a moved frame never loads its used pass again
async function leavePreviewFull() {
  previewPanel.value!.drop();
  await nextTick();
  previewFull.value = false;
  await nextTick();
}
// closePreviewFull goes back to the chat; then is what it closed for, which writes in the reply box or opens what takes
// the focus
async function closePreviewFull(then?: () => void) {
  if (!previewFull.value) return;
  const from = previewFrom;
  previewFrom = null;
  await leavePreviewFull();
  if (then) then();
  else (from?.isConnected && from.checkVisibility() ? from : previewLineButton.value)?.focus();
}
const fromPreview = (then: () => void) => (previewFull.value ? closePreviewFull(then) : then());
watch(previewFull, (full) => {
  if (full) previewDialog.value!.showModal();
  else if (previewDialog.value!.open) previewDialog.value!.close();
}, {flush: 'post'});
const onPreviewDialogClose = () => { if (previewFull.value && !previewDialog.value!.open) closePreviewFull() }; // Esc or a phone's back; not the page closing it, whose event may come after it opened again
watch(wideEnough, async (room) => { // the page grew: the preview goes on in the side panel
  if (!room || !previewFull.value) return;
  previewFrom = null;
  await leavePreviewFull();
  sideTab.value = 'preview';
});

const storedWidth = shallowRef(clampSideWidth(Number(localUserSettings.getString(widthSetting, String(sideMin))), Infinity));
const expanded = shallowRef(false);
const previewPx = shallowRef<number | null>(null); // dragged on Preview, for this page only: Details keeps its own width
const sideWidth = computed(() => {
  if (onPreview.value) return previewWidth(previewPx.value, bodyWidth.value);
  return clampSideWidth(expanded.value ? expandedShare * bodyWidth.value : storedWidth.value, bodyWidth.value);
});
const sideStyle = computed(() => {
  if (onPreview.value) return {'--agent-side-width': previewPx.value === null ? `${expandedShare * 100}%` : `${previewPx.value}px`};
  return {'--agent-side-width': expanded.value ? `${expandedShare * 100}%` : `${storedWidth.value}px`};
});
const resizing = shallowRef(false);
let drag: {x: number, width: number, pointer: number} | null = null;
const saveSideWidth = () => localUserSettings.setString(widthSetting, String(storedWidth.value));
let fileWidened = false; // an open file of Files, or a sub-agent, expanded the panel, which closing it undoes unless the person changed it since
function setSideWidth(px: number) {
  if (px === sideWidth.value) return; // expanded stays until the width really changes
  if (onPreview.value) {
    previewPx.value = px;
    return;
  }
  expanded.value = false;
  fileWidened = false;
  storedWidth.value = px;
}
function toggleExpanded() {
  if (onPreview.value) {
    previewPx.value = null;
    return;
  }
  expanded.value = !expanded.value;
  fileWidened = false;
}
function onFileOpen() {
  ({expanded: expanded.value, widened: fileWidened} = openFileWidth({px: sideWidth.value, expanded: expanded.value, widened: fileWidened, bodyWidth: bodyWidth.value}));
}
function onFileClose() {
  ({expanded: expanded.value, widened: fileWidened} = closeFileWidth({expanded: expanded.value, widened: fileWidened}));
}

// showSub shows a sub-agent, or none, without touching the address
async function showSub(seq: number | null, focus = true) {
  const was = openSub.value, wasBeside = subBeside.value;
  if (seq !== null) {
    subMissing.value = false;
    if (was === null) cardsScroll = sideColumn.value!.scrollTop;
    gitPanel.value!.leave();
  }
  if (seq === was) return;
  openSub.value = seq;
  if (subBeside.value && !wasBeside) onFileOpen();
  else if (wasBeside && !subBeside.value) onFileClose();
  await nextTick();
  if (openSub.value !== seq) return;
  if (seq !== null) {
    if (subBeside.value) sideColumn.value!.scrollTop = 0;
    else subDialog.value!.scrollTop = 0;
    subView.value!.focus();
    return;
  }
  sideColumn.value!.scrollTop = cardsScroll;
  const from = subFrom;
  subFrom = null;
  if (!focus) return;
  const places = [from, `.agent-used [data-sub="${was}"]`, '.agent-used summary', `#agent-e${was} > summary`];
  places.map((p) => (typeof p === 'string' ? document.querySelector<HTMLElement>(p) : p)).find((el) => el?.isConnected && el.checkVisibility())?.focus();
}
const pushSub = (seq: number | null) => window.history.pushState(window.history.state, '', addressOf(window.location.href, seq));
function openSubAgent(seq: number, from?: HTMLElement) {
  if (seq === openSub.value) return;
  if (openSub.value === null) subFrom = from ?? null; // one opened from another's view goes back to where the first was opened
  pushSub(seq); // before an open file closes, which takes itself out of the address
  showSub(seq);
}
function closeSub(focus = true) {
  if (openSub.value === null) return;
  pushSub(null);
  showSub(null, focus);
}
// takeAddress shows what the page's address names, as the page opens and on Back and Forward: a sub-agent, else a file,
// either of which takes a full-screen preview's place
async function takeAddress() {
  if (previewFull.value) await closePreviewFull(() => {});
  const {seq, wrong} = subInAddress(window.location.search);
  if (wrong) {
    missSub();
    return;
  }
  const file = seq === null ? new URLSearchParams(window.location.search).get('file') : null;
  if (file) sideTab.value = 'details';
  showSub(seq, !file);
  if (seq === null) gitPanel.value!.showFile(file);
}
function missSub() {
  window.history.replaceState(window.history.state, '', addressOf(window.location.href, null));
  sideTab.value = 'details';
  showSub(null);
  subMissing.value = true;
  if (!wideEnough.value) showErrorToast(props.texts.agents_not_in_task); // the cards are under the chat there, out of view
}
watch(subRoom, async (room) => { // the page grew or shrank under an open one
  if (openSub.value === null) return;
  if (room) onFileOpen();
  else onFileClose();
  await nextTick();
  subView.value?.focus();
});
watch(subFull, (full) => {
  if (full) subDialog.value!.showModal();
  else subDialog.value!.close();
}, {flush: 'post'});
const onSubDialogClose = () => { if (subFull.value) closeSub() }; // Esc, not the page making room or closing it itself
async function showSubInChat(seq: number): Promise<boolean> {
  if (!await chatHasSubAgent(seq) || openSub.value !== seq) return openSub.value !== seq;
  if (subFull.value) { // it covers the chat
    closeSub(false);
    await nextTick();
  }
  return showSubAgent(seq);
}
const stepOf = (seq: number) => rows.value.flatMap((r) => (r.type === 'work' ? allSteps(r.steps) : [])).find((step) => step.key === `e${seq}` && step.steps);
const subStep = computed(() => (openSub.value === null ? undefined : stepOf(openSub.value)));
const askerOf = (a: Extract<ChatItem, {type: 'approval'}>) => { // the sub-agent a card's approval was asked for, when the page has it
  const key = askedBy(a, paired.value);
  return key ? stepOf(Number(key.slice(1))) : undefined;
};
const subNameOf = (seq: number) => {
  const step = stepOf(seq);
  return step ? stepLabel(step, props.texts) : '';
};
function escapeSub(e: KeyboardEvent) { // Esc anywhere but where it means something else; full screen is the dialog's own
  const target = e.target as HTMLElement;
  if (e.key !== 'Escape' || e.defaultPrevented || !subBeside.value || menuOpen() || target.isContentEditable) return;
  if (target.closest('.agent-find, .agent-task-terminal-drawer, input, textarea, select, [role="menu"], [role="listbox"]')) return;
  e.preventDefault();
  closeSub();
}
document.addEventListener('keydown', escapeSub);
window.addEventListener('popstate', takeAddress);
roomQuery.addEventListener('change', onRoomChange);
onBeforeUnmount(() => {
  document.removeEventListener('keydown', escapeSub);
  window.removeEventListener('popstate', takeAddress);
  roomQuery.removeEventListener('change', onRoomChange);
});
function startResize(e: PointerEvent) {
  if (e.button !== 0 || drag) return; // a second finger doesn't take the drag over
  drag = {x: e.clientX, width: sideWidth.value, pointer: e.pointerId};
  (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
  resizing.value = true;
}
function moveResize(e: PointerEvent) {
  if (drag?.pointer === e.pointerId) setSideWidth(dragWidth(drag, e.clientX, bodyWidth.value));
}
function endResize(e: PointerEvent) {
  if (drag?.pointer !== e.pointerId) return;
  drag = null;
  resizing.value = false;
  saveSideWidth();
}
function resizeKey(e: KeyboardEvent) {
  if (e.altKey || e.ctrlKey || e.metaKey) return; // Alt+Left is the browser's back
  if (e.key === 'Enter') {
    e.preventDefault();
    toggleExpanded();
    return;
  }
  const px = sideWidthKey(e, sideWidth.value, bodyWidth.value);
  if (px === null) return;
  e.preventDefault();
  setSideWidth(px);
  saveSideWidth();
}
function resetSideWidth() {
  if (onPreview.value) {
    previewPx.value = null;
    return;
  }
  expanded.value = false;
  fileWidened = false;
  storedWidth.value = sideMin;
  saveSideWidth();
}

// an open pull request upstream changes on GitHub, which sends no event here
const upstreamTimer = setInterval(() => {
  const u = upstream.value;
  if (u?.pr_number && (!u.pr_state || u.pr_state === 'open') && document.visibilityState === 'visible') readUpstream();
}, 60_000);
// a phone's keyboard covers the page instead of shrinking it, so the composer rises above it, Send included
function liftComposer() {
  const viewport = window.visualViewport!;
  const box = composer.value!;
  const covered = window.innerHeight - viewport.offsetTop - viewport.height;
  const lift = box.contains(document.activeElement) && viewport.scale === 1 && covered > 0 ? `${covered}px` : '';
  box.style.bottom = lift;
  const sticky = getComputedStyle(box).position === 'sticky'; // beside the task list the page doesn't scroll
  // room to scroll it up by, the keyboard's height: on a short chat a sticky box can't rise past its column's top
  taskBody.value!.style.paddingBottom = lift && sticky ? `${window.innerHeight - viewport.height}px` : '';
  const under = lift && sticky ? box.getBoundingClientRect().bottom - viewport.offsetTop - viewport.height : 0;
  if (under > 1) window.scrollBy(0, under);
}

function dropComposer(e: FocusEvent) { // the keyboard closes with the focus, sometimes before the viewport says so
  if (composer.value!.contains(e.relatedTarget as Node | null)) return;
  composer.value!.style.removeProperty('bottom');
  taskBody.value!.style.removeProperty('padding-bottom');
}

onMounted(() => {
  readUpstream();
  if (touchScreen) {
    window.visualViewport!.addEventListener('resize', liftComposer);
    window.visualViewport!.addEventListener('scroll', liftComposer);
  }
  feed.start();
  feed.watchState(props.state);
  gitFeed.start();
  bodyObserver.observe(taskBody.value!);
  bodyWidth.value = taskBody.value!.clientWidth; // before the observer's first answer, for the sub-agent the address names
  if (new URLSearchParams(window.location.search).has('sub')) takeAddress();
  document.addEventListener('scroll', readLatest, {capture: true, passive: true}); // the page's, or the chat's own beside the task list
  chatObserver.observe(chatLog.value!);
  window.addEventListener('resize', readLatest);
  sizeVars.set(taskHead.value!, '--agent-task-head-height').set(taskHeading.value!, '--agent-task-heading-height');
  const footer = document.querySelector('.page-footer');
  if (footer) sizeVars.set(footer, '--agent-page-footer-height');
  if (composer.value) sizeVars.set(composer.value, 'composer');
  for (const el of sizeVars.keys()) sizeObserver.observe(el);
  document.addEventListener('keydown', onTerminalKey);
  window.addEventListener('resize', onWindowResize);
  document.addEventListener('click', closeReviewers);
  document.addEventListener('keydown', closeReviewers);
  document.addEventListener('keydown', onSuggestionKey);
  document.addEventListener('keydown', onRenameKey);
  wideQuery.addEventListener('change', onWideChange);
});
onBeforeUnmount(() => {
  clearInterval(upstreamTimer);
  if (touchScreen) {
    window.visualViewport!.removeEventListener('resize', liftComposer);
    window.visualViewport!.removeEventListener('scroll', liftComposer);
  }
  bodyObserver.disconnect();
  document.removeEventListener('scroll', readLatest, {capture: true});
  chatObserver.disconnect();
  window.removeEventListener('resize', readLatest);
  cancelAnimationFrame(latestFrame);
  sizeObserver.disconnect();
  for (const name of sizeVars.values()) document.documentElement.style.removeProperty(name);
  document.removeEventListener('keydown', onTerminalKey);
  document.body.classList.remove('tw-select-none');
  window.removeEventListener('resize', onWindowResize);
  document.removeEventListener('click', closeReviewers);
  document.removeEventListener('keydown', closeReviewers);
  document.removeEventListener('keydown', onSuggestionKey);
  document.removeEventListener('keydown', onRenameKey);
  wideQuery.removeEventListener('change', onWideChange);
  feed.stop();
  gitFeed.stop();
  if (frame) cancelAnimationFrame(frame);
});
</script>

<template>
  <div class="agent-task">
    <!-- eslint-disable-next-line vue/no-v-html -- a locale string the server formatted, its link escaped -->
    <div v-if="state.node" class="ui info message agent-node-run-notice" v-html="state.node.ended ? texts.node_run_ended : texts.node_run"/>
    <div ref="taskHead" class="agent-task-head">
      <div ref="taskHeading" class="agent-task-heading">
        <h2 ref="taskName" class="agent-task-name tw-break-anywhere" :class="{'tw-flex-1': renaming}" tabindex="-1">
          <input
            v-if="renaming" ref="titleInput" v-model="titleDraft" class="agent-task-title-input tw-w-full" type="text" maxlength="80"
            :aria-label="texts.rename_label" @keydown="renameKey" @blur="endRename(true)"
          >
          <button v-else-if="may.rename" ref="titleButton" class="agent-task-title" type="button" :title="texts.rename" aria-keyshortcuts="F2" @click="startRename">
            {{ task.title }}<SvgIcon name="octicon-pencil" class="agent-task-title-pencil"/>
          </button>
          <template v-else>{{ task.title }}</template>
        </h2>
        <span class="agent-task-status" :class="status.color">{{ texts[`status_${status.key}`] }}</span>
      </div>
      <div class="agent-task-actions flex-text-block tw-flex-wrap">
        <a
          v-if="terminalKind === 'link'" ref="terminalButton" class="ui small basic button agent-task-terminal-button" :href="terminal!.page_url"
          :aria-label="terminal!.texts.task_button_title"
        ><SvgIcon name="octicon-terminal"/> {{ terminal!.texts.title }}</a>
        <button
          v-else-if="offersTerminal || theirsTerminal" ref="terminalButton" class="ui small basic button agent-task-terminal-button" type="button"
          :class="{active: terminalOpen, off: !offersTerminal}" :aria-disabled="offersTerminal ? undefined : 'true'"
          :aria-expanded="offersTerminal ? terminalOpen : undefined" :aria-controls="offersTerminal ? 'agent-task-terminal' : undefined"
          :aria-label="terminal!.texts.task_button_title" :aria-keyshortcuts="offersTerminal ? 'Control+`' : undefined"
          :aria-describedby="offersTerminal ? undefined : theirsTipId" :data-tooltip-content="offersTerminal ? terminalTip : htmlEscape(theirsTip)"
          data-tooltip-render="html" @click="offersTerminal && toggleTerminal()"
        >
          <SvgIcon name="octicon-terminal"/> {{ terminal!.texts.title }}<span v-if="!offersTerminal" :id="theirsTipId" class="tw-sr-only">{{ theirsTip }}</span>
        </button>
        <button v-if="offers.take_over" class="ui small basic button" type="button" :class="{loading: busy === 'takeover'}" @click="takeOver">{{ texts.take_over }}</button>
        <button v-if="offers.stop" class="ui small basic button" type="button" :class="{loading: busy === 'stop'}" @click="stop"><SvgIcon name="octicon-square-fill"/> {{ texts.stop }}</button>
        <button v-if="offers.resume" class="ui small basic button" type="button" :class="{loading: busy === 'resume'}" @click="resume">{{ texts.resume }}</button>
        <button v-if="offers.archive" class="ui small basic button" type="button" :class="{loading: busy === 'archive'}" @click="archive"><SvgIcon name="octicon-archive"/> {{ texts.archive }}</button>
        <button v-if="offers.close" class="ui small basic button" type="button" :class="{loading: busy === 'close'}" @click="close"><SvgIcon name="octicon-check"/> {{ texts.close }}</button>
        <button v-if="offers.reopen" class="ui small basic button" type="button" :class="{loading: busy === 'reopen'}" @click="reopen"><SvgIcon name="octicon-issue-reopened"/> {{ texts.reopen }}</button>
        <button v-if="offers.delete" class="ui small basic button agent-task-delete" type="button" :class="{loading: busy === 'delete'}" @click="remove"><SvgIcon name="octicon-trash"/> {{ texts.delete }}</button>
      </div>
      <div class="agent-task-meta">
        <a v-if="whereBox" class="agent-where" :href="whereBox.link" :data-tooltip-content="whereBox.tooltip || undefined">
          <span class="repo-tile" :class="`repo-c-${whereBox.color}`" aria-hidden="true"><SvgIcon :name="whereBox.icon as SvgName" :size="11"/></span>{{ whereBox.name }}
        </a>
        <span v-if="!task.project" class="tw-font-mono tw-break-anywhere">{{ task.branch ? `${task.branch} ← ` : '' }}{{ task.base_branch }}</span>
        <span v-else class="agent-pill">{{ texts[task.workspace_mode === 'same_files' ? 'project_where_same_files' : 'project_where_own_branch'] }}</span>
        <template v-if="users[task.driver_id]">
          <span aria-hidden="true">·</span>
          <span>{{ format(texts.driving, userName(task.driver_id)) }}</span>
        </template>
        <span class="agent-pill" :title="texts.ai_badge_title">{{ badge }}</span>
      </div>
    </div>

    <div ref="taskBody" class="agent-task-body" :class="{'tw-select-none': resizing}" :style="sideStyle">
      <div class="agent-task-pane">
        <div id="agent-task-side" ref="sideColumn" class="agent-task-side" :class="{'agent-task-side-preview': onPreview}">
          <div v-if="preview && wideEnough" class="agent-side-tabs" role="tablist" :aria-label="texts.preview_tabs" @keydown="onSideTabKey">
            <button
              id="agent-side-tab-details" type="button" role="tab" class="agent-side-tab" :aria-selected="shownTab === 'details'" :tabindex="shownTab === 'details' ? 0 : -1"
              aria-controls="agent-side-panel-details" @click="selectSideTab('details')"
            >
              {{ texts.preview_tab_details }}
            </button>
            <button
              id="agent-side-tab-preview" type="button" role="tab" class="agent-side-tab" :aria-selected="shownTab === 'preview'" :tabindex="shownTab === 'preview' ? 0 : -1"
              aria-controls="agent-side-panel-preview" @click="selectSideTab('preview')"
            >
              <SvgIcon name="octicon-globe"/>{{ texts.preview_tab_preview }}
              <span v-if="appRunning(taskApp)" class="agent-live" role="img" :aria-label="texts.preview_running"/>
            </button>
          </div>
          <div
            v-show="!onPreview" id="agent-side-panel-details" :role="preview && wideEnough ? 'tabpanel' : undefined"
            :aria-labelledby="preview && wideEnough ? 'agent-side-tab-details' : undefined"
          >
            <div v-if="subMissing" class="agent-sub-missing" role="status">{{ texts.agents_not_in_task }}</div>
            <AgentTaskGit
              v-show="!subBeside" ref="gitPanel" :git="git" :failed="gitFailed" :texts="texts" :task-url="taskUrl" :upstream="upstream"
              :sending="busy === 'upstream'" :fetching="busy === 'upstream_fetch'" :opening="busy === 'pull'" :expanded="expanded" :file-room="fileHasRoom(bodyWidth)"
              :home-id="repoId" :home-name="repoName" :task-index="task.index" :drives="may.drive" :busy="busy" :working="working"
              :layout="layout" :layout-url="layoutUrl" :has="sideHas" :active="!onPreview && !subBeside"
              @send="sendUpstream" @fetch-upstream="fetchUpstream" @open-pull="openPull" @add="addToProject" @merge-clash="mergeClash" @leave-clash="addFailure = null" @expand="toggleExpanded" @stale="gitFeed.poke()" @file-open="onFileOpen" @file-close="onFileClose"
              @order="setMergeOrder" @merge-all="mergeAllRepos" @add-repo="addRepo" @remove-repo="removeRepo" @restore-repo="restoreRepo" @ask-fix="askFix"
              :notes="lineNotes" :driver="userName(task.driver_id)" :add-failure="addFailure" @send-notes="sendNotes"
            >
              <template #artifacts>
                <AgentTaskArtifacts v-if="state.artifacts?.length" :artifacts="state.artifacts" :all-url="`${artifactsUrl}?task=${task.index}`" :texts="texts"/>
              </template>
              <template #epic>
                <AgentTaskEpic v-if="state.epic" :epic="state.epic" :busy="busy === 'epic'" :texts="texts" @pilot="setEpicPilot" @single="makeEpicSingle"/>
              </template>
              <template #issues>
                <AgentTaskIssues
                  :issues="taskIssues" :lines-stale="Boolean(state.issue_lines_stale)" :can-link="may.link_issues" :busy="busy === 'issues'" :repo-id="repoId"
                  :driver-name="userName(task.driver_id)" :no-issue="task.no_issue ?? ''" :texts="texts"
                  @link="linkIssue" @unlink="unlinkIssue" @closes="setIssueCloses"
                />
              </template>
              <template #runs>
                <AgentTaskPipelineRuns v-if="state.pipeline_runs" :runs="state.pipeline_runs" :texts="texts"/>
              </template>
              <template #agents>
                <AgentTaskAgents v-if="state.agents" :agents="state.agents" :texts="texts" :agents-url="`${taskUrl}/agents`" :unfold="subMissing" @open="openSubAgent"/>
              </template>
              <template #context>
                <AgentTaskContext :turns="contexts" :texts="texts" :task-url="taskUrl" :issues="eventIssues" @show-event="showEvent"/>
              </template>
              <template #mcp>
                <AgentTaskRepoMCP
                  v-if="state.repo_mcp" :mcp="state.repo_mcp" :allowed="task.mcp_allowed ?? ''" :unsaved="Boolean(git?.same_files?.unsaved)"
                  :drives="may.drive" :busy="busy === 'mcp'" :texts="texts" @allow="setRepoMCP" @revoke="setRepoMCP('')"
                />
              </template>
            </AgentTaskGit>
            <Teleport v-if="subDialog && openSub !== null" :to="subDialog" :disabled="!subFull">
              <AgentTaskSubAgentView
                ref="subView" :class="{full: subFull}" :seq="openSub" :step="subStep" :history="historyState" :task-url="taskUrl" :head="task.head_seq"
                :choices="state.engines ?? []" :texts="texts" :repo="repoName" :checks="checkpointChecks" :memory-url="toolMemoryChangeUrl"
                :name-of="subNameOf" :open-sub="openSubAgent" :show-in-chat="showSubInChat" @close="closeSub()" @missing="missSub"
              />
            </Teleport>
          </div>
          <dialog ref="subDialog" class="agent-full-dialog" :aria-label="texts.agents_sub_agent" @close="onSubDialogClose"/><!-- not in Details, which Preview hides -->
          <dialog id="agent-preview-dialog" ref="previewDialog" class="agent-full-dialog" :aria-label="texts.preview_tab_preview" @close="onPreviewDialogClose"/>
          <Teleport v-if="preview" defer to="#agent-preview-dialog" :disabled="!previewFull">
            <AgentTaskPreview
              ref="previewPanel" v-show="onPreview || previewFull" id="agent-side-panel-preview" v-model:phone="previewPhone" v-model:real="previewReal" :role="previewFull ? undefined : 'tabpanel'"
              :aria-labelledby="previewFull ? undefined : 'agent-side-tab-preview'"
              :preview="preview" :app="taskApp" :drives="may.drive" :driver-name="userName(task.driver_id)" :task-url="taskUrl" :active="onPreview || previewFull" :full="previewFull"
              :can-ask="may.drive && takesMessage" :can-type="may.drive && composerOpen" :terminal="offersTerminal" :texts="texts"
              @ask="(text: string) => fromPreview(() => askPreview(text))" @draft="(text: string) => fromPreview(() => askFix(text))" @page="(q: PageQuestion) => fromPreview(() => askPage(q))"
              @refresh="feed.refresh({state: true})" @terminal="fromPreview(() => !terminalOpen && toggleTerminal())" @details="fromPreview(() => selectSideTab('details'))" @chat="closePreviewFull()"
            />
          </Teleport>
        </div>
        <div
          class="agent-task-resize" :class="{active: resizing}" role="separator" tabindex="0" aria-orientation="vertical" aria-controls="agent-task-side"
          :aria-label="texts.side_resize" :aria-valuenow="sideWidth" :aria-valuemin="sideMin" :aria-valuemax="maxSideWidth(bodyWidth)"
          @pointerdown="startResize" @pointermove="moveResize" @pointerup="endResize" @pointercancel="endResize" @lostpointercapture="endResize"
          @keydown="resizeKey" @dblclick="resetSideWidth"
        />
        <div class="agent-task-main">
          <!-- the Preview tab's place on a narrow page, above the chat as drawing G has it -->
          <button
            v-if="!wideEnough && previewLineNow" ref="previewLineButton" type="button" class="agent-side-fold-line agent-preview-line" aria-haspopup="dialog"
            @click="openPreviewFull($event.currentTarget as HTMLElement)"
          >
            <span class="agent-preview-line-text"><SvgIcon name="octicon-globe" :size="14"/> {{ previewLineText }}</span>
            <span v-if="previewLineNow.dot !== 'none'" class="agent-live" :class="previewLineNow.dot" aria-hidden="true"/>
          </button>
          <div v-if="task.damaged" class="ui negative message">{{ texts.damaged }}</div>
          <div v-if="task.pending_saves?.length" class="ui info message">{{ texts.pending_saves }} <a v-if="liveUrl" :href="savedUrl">{{ texts.saved_work }}</a></div>
          <div v-if="['gone', 'signed_out', 'reconnecting', 'error'].includes(connection)" class="ui small message" role="status">
            {{ texts[`connection_${connection}`] }}
          </div>

          <div v-if="findOpen" class="agent-find" role="search" :aria-label="texts.find_label" @keydown="findKey">
            <SvgIcon name="octicon-search" :size="14"/>
            <strong class="agent-find-query">{{ findQuery }}</strong>
            <span class="agent-find-count" aria-live="polite">{{ !historyIn ? '' : findKeys.length ? format(texts.find_count, Math.max(findAt, 0) + 1, findKeys.length) : texts.find_none }}</span>
            <button class="agent-find-step" type="button" :disabled="!findKeys.length" :aria-label="texts.find_prev" :title="texts.find_prev" @click="findStep(-1)"><SvgIcon name="octicon-arrow-up" :size="14"/></button>
            <button class="agent-find-step" type="button" :disabled="!findKeys.length" :aria-label="texts.find_next" :title="texts.find_next" @click="findStep(1)"><SvgIcon name="octicon-arrow-down" :size="14"/></button>
            <kbd>Esc</kbd>
            <button class="agent-find-close" type="button" :aria-label="texts.find_close" :title="texts.find_close" @click="closeFind"><SvgIcon name="octicon-x" :size="14"/></button>
          </div>
          <button v-if="historyIn && firstRow" ref="earlierButton" class="agent-earlier" type="button" aria-controls="agent-chat" @click="showEarlierTurns">{{ texts.earlier_turns }}</button>
          <div id="agent-chat" ref="chatLog" class="agent-chat" :class="{'is-loading': !historyIn}" role="log" tabindex="-1" :aria-label="texts.conversation" :aria-busy="!historyIn || prepending">
            <template v-for="item in shownRows" :key="item.key">
              <template v-if="item.type === 'work'">
                <details class="agent-work" :data-run="item.key" :open="runOpen(item)" @toggle="toggleRun(item, $event)">
                  <summary>{{ workSummary(item, texts) }}<span v-if="item.counts.failed" class="tw-text-red"> · {{ format(texts.work_failed, item.counts.failed) }}</span></summary>
                  <AgentTaskSteps :steps="item.steps" :texts="texts" :repo="repoName" :found-key="foundKey" :checks="checkpointChecks" :memory-url="toolMemoryChangeUrl" :opened="openSteps" :set-open="setStepOpen" :open-sub="openSubAgent"/>
                </details>
                <!-- a memory save shows also while its work is folded -->
                <div v-if="!runOpen(item) && memorySteps(item.steps).length" class="agent-work">
                  <AgentTaskMemoryCard v-for="card in memorySteps(item.steps)" :key="card.key" :card="card.memory" :repo="repoName" :texts="texts"/>
                </div>
              </template>

              <div v-else-if="item.type === 'user' || item.type === 'comment'" :id="`agent-${item.key}`" class="agent-msg agent-msg-human" :class="{'agent-msg-comment': item.type === 'comment', 'agent-found': item.key === foundKey}">
                <img v-if="users[item.userId]" class="ui avatar agent-msg-avatar" :src="users[item.userId].avatar" alt="" width="28" height="28">
                <div class="agent-msg-body">
                  <div class="agent-msg-who">
                    <strong>{{ userName(item.userId) }}</strong>
                    <span v-if="item.type === 'comment'" class="tw-text-text-light">· {{ texts.comment_label }}</span>
                    <span v-else-if="item.mode" class="ui mini basic label">{{ texts[`mode_${item.mode}`] }}</span>
                    <relative-time class="tw-text-text-light" :datetime="item.time" prefix=""/>
                    <button v-if="item.text" type="button" class="btn interact-bg agent-copy" :aria-label="texts.copy_message" :title="texts.copy_message" @click="copyMessage($event, item.text)"><SvgIcon name="octicon-copy" :size="13"/></button>
                  </div>
                  <!-- eslint-disable-next-line vue/no-v-html -- code and links drawn by the server, the rest escaped, see agents_person_text.go -->
                  <div v-if="item.text && html[item.id]" class="agent-bubble agent-bubble-markup markup" v-html="html[item.id]"/>
                  <div v-else-if="item.text" class="agent-bubble tw-whitespace-pre-wrap">{{ item.text }}</div>
                  <div v-if="item.type === 'user' && item.attachments.length" class="agent-attachments" :aria-label="texts.attachments">
                    <a v-for="a in item.attachments" :key="a.id" class="agent-attachment" :href="attachmentUrl(a.id)" target="_blank" rel="noopener">
                      <img v-if="isImage(a.name)" :src="attachmentUrl(a.id)" :alt="a.name" loading="lazy">
                      <span v-else class="flex-text-inline"><SvgIcon name="octicon-file"/> {{ a.name }} <span class="tw-text-text-light tw-whitespace-nowrap">{{ formatBytes(a.size) }}</span></span>
                    </a>
                  </div>
                </div>
              </div>

              <div v-else-if="item.type === 'agent' || item.type === 'streaming' && item.kind === 'message'" :id="`agent-${item.key}`" class="agent-msg" :class="{'agent-found': item.key === foundKey}" :aria-live="item.type === 'streaming' ? 'off' : undefined">
                <span class="agent-msg-avatar agent-anorak" aria-hidden="true"><SvgIcon name="octicon-sparkle-fill" :size="16"/></span>
                <div class="agent-msg-body">
                  <div class="agent-msg-who">
                    <strong>Anorak</strong>
                    <span v-if="writerLabel(item)" class="agent-msg-agent">{{ writerLabel(item) }}</span>
                    <button v-if="item.type === 'agent' && item.text" type="button" class="btn interact-bg agent-copy" :aria-label="texts.copy_message" :title="texts.copy_message" @click="copyMessage($event, item.text)"><SvgIcon name="octicon-copy" :size="13"/></button>
                  </div>
                  <!-- eslint-disable-next-line vue/no-v-html -- rendered and sanitized by the server as a comment, see agents_tasks.go -->
                  <div v-if="item.type === 'agent' && html[item.id]" class="markup agent-reply" v-html="html[item.id]"/>
                  <div v-else class="agent-reply tw-whitespace-pre-wrap">{{ item.text }}</div>
                </div>
              </div>

              <div v-else-if="item.type === 'plan'" :id="`agent-${item.key}`" class="agent-plan" :class="{'agent-plan-old': !item.latest, 'agent-found': item.key === foundKey}">
                <div class="agent-msg-who">
                  <strong>{{ texts.plan }}</strong> <span class="tw-text-text-light">{{ format(texts.plan_revision, item.number) }}</span>
                  <button v-if="editing !== item.revisionId" type="button" class="btn interact-bg agent-copy" :aria-label="texts.copy_plan" :title="texts.copy_plan" @click="copyMessage($event, planMarkdown(item.text, item.steps))"><SvgIcon name="octicon-copy" :size="13"/></button>
                </div>
                <div v-if="editing === item.revisionId" class="ui form">
                  <textarea v-model="planDraft" rows="8" :aria-label="texts.plan"/>
                  <div v-if="stepsDraft.length" class="agent-plan-steps-edit tw-mt-2" role="group" :aria-label="format(texts.plan_epic, stepsDraft.length)">
                    <div class="tw-text-text-light">{{ format(texts.plan_epic, stepsDraft.length) }}</div>
                    <div v-for="(step, i) in stepsDraft" :key="i" class="agent-plan-step-edit">
                      <div class="flex-text-block">
                        <span class="tw-text-text-light">{{ i + 1 }}.</span>
                        <input v-model="step.title" type="text" maxlength="120" :aria-label="format(texts.plan_step_title, i + 1)" :placeholder="format(texts.plan_step_title, i + 1)">
                        <button class="ui small basic icon button" type="button" :disabled="stepsDraft.length <= 2" :title="format(texts.plan_step_remove, i + 1)" :aria-label="format(texts.plan_step_remove, i + 1)" @click="stepsDraft.splice(i, 1)"><SvgIcon name="octicon-trash"/></button>
                      </div>
                      <textarea v-model="step.text" rows="2" :aria-label="format(texts.plan_step_text, i + 1)" :placeholder="format(texts.plan_step_text, i + 1)"/>
                    </div>
                  </div>
                  <div v-if="editOutdated" class="tw-text-text-light tw-mt-2" role="status">{{ texts.plan_outdated }}</div>
                  <div class="flex-text-block tw-mt-2">
                    <button class="ui small primary button" type="button" :class="{loading: busy === 'edit'}" :disabled="editOutdated || !stepsReady" @click="saveEdit">{{ texts.save }}</button>
                    <button class="ui small basic button" type="button" @click="editing = ''">{{ texts.cancel }}</button>
                    <button v-if="stepsDraft.length && stepsDraft.length < 20" class="ui small basic button" type="button" @click="stepsDraft.push({title: '', text: ''})"><SvgIcon name="octicon-plus"/> {{ texts.plan_step_add }}</button>
                    <button v-if="stepsDraft.length" class="ui small basic button" type="button" :title="texts.plan_single_title" @click="stepsDraft = []">{{ texts.plan_single }}</button>
                    <button v-else class="ui small basic button" type="button" :title="texts.plan_split_title" @click="stepsDraft = [{title: '', text: ''}, {title: '', text: ''}]">{{ texts.plan_split }}</button>
                  </div>
                </div>
                <!-- eslint-disable-next-line vue/no-v-html -- rendered and sanitized by the server as a comment, see agents_tasks.go -->
                <div v-else-if="html[item.id]" class="markup" v-html="html[item.id]"/>
                <div v-else class="tw-whitespace-pre-wrap">{{ item.text }}</div>
                <div v-if="item.steps.length && editing !== item.revisionId" class="agent-plan-steps tw-mt-2">
                  <div><strong>{{ format(texts.plan_epic, item.steps.length) }}</strong></div>
                  <div class="tw-text-text-light">{{ texts.plan_epic_hint }}</div>
                  <ol>
                    <li v-for="(step, i) in item.steps" :key="i">
                      <details v-if="step.text"><summary>{{ step.title }}</summary><div class="tw-whitespace-pre-wrap tw-text-text-light">{{ step.text }}</div></details>
                      <template v-else>{{ step.title }}</template>
                    </li>
                  </ol>
                </div>
                <div v-if="item.approvedBy" class="ui green basic label tw-mt-2 tw-flex-wrap tw-whitespace-normal">
                  <SvgIcon name="octicon-check"/> {{ format(texts.plan_approved, userName(item.approvedBy)) }}
                  · <relative-time :datetime="item.approvedAt" prefix=""/>
                  <span v-if="item.branch" class="tw-font-mono tw-break-anywhere">· {{ item.branch }}</span>
                </div>
                <div v-if="item.latest && may.drive && waitsOnDriver && editing !== item.revisionId" class="flex-text-block tw-mt-2">
                  <button v-if="!item.approvedBy" class="ui small primary button" type="button" :class="{loading: busy === 'approve'}" @click="approve(item.revisionId)"><SvgIcon name="octicon-check"/> {{ texts.approve }}</button>
                  <button class="ui small basic button" type="button" @click="startEdit(item)">{{ texts.edit }}</button>
                </div>
              </div>

              <div v-else-if="item.type === 'approval' && item.permission" class="agent-permission" role="group" :aria-label="texts.permission_title">
                <div class="agent-permission-title">{{ texts.permission_title }}</div>
                <AgentTaskAskedBy v-if="askerOf(item)" :step="askerOf(item)!" :texts="texts" :open-sub="openSubAgent" tile/>
                <div class="agent-permission-sentence">{{ item.permission.sentence }}</div>
                <div class="agent-permission-line">{{ permissionLine(item.permission) }}</div>
                <div class="agent-permission-why" :title="texts.permission_why_title"><span class="tw-text-text-light-2">{{ texts.permission_why }}</span> “{{ item.permission.reason }}”</div>
                <details class="agent-permission-details" :open="!item.permission.known">
                  <summary>{{ texts.permission_details }}</summary>
                  <pre>{{ permissionRequest(item.permission) }}</pre>
                </details>
                <div class="flex-text-block agent-permission-actions">
                  <template v-if="may.drive">
                    <button v-for="option in item.options" :key="option" class="ui small button" type="button" :class="[option === 'allow_once' ? 'primary' : 'red', {loading: busy === `answer_${option}`}]" :disabled="Boolean(busy) && busy !== `answer_${option}`" @click="answer(item.requestId, option)">{{ texts[`answer_${option}`] ?? option }}</button>
                  </template>
                  <span v-else class="tw-text-text-light">{{ texts.approval_waiting }}</span>
                  <a v-if="may.drive" class="tw-ml-auto" :href="permissionSettingsUrl">{{ texts.permission_settings }}</a>
                </div>
              </div>

              <div v-else-if="item.type === 'approval'" class="agent-approval" role="group" :aria-label="texts.approval_title">
                <div><strong class="agent-approval-lead">{{ texts.status_needs_you }}</strong> · {{ texts.approval_title }} <span class="tw-text-text-light">{{ item.tool }}</span></div>
                <AgentTaskAskedBy v-if="askerOf(item)" :step="askerOf(item)!" :texts="texts" :open-sub="openSubAgent" tile/>
                <code class="agent-approval-summary">{{ item.summary }}</code>
                <div class="tw-text-text-light tw-mt-2">
                  <div v-if="may.drive" class="flex-text-block">
                    <button v-for="option in item.options" :key="option" class="ui small button" type="button" :class="[option === 'allow_once' ? 'primary' : 'basic', {loading: busy === `answer_${option}`}]" :title="texts[`answer_${option}_title`]" :disabled="Boolean(busy) && busy !== `answer_${option}`" @click="answer(item.requestId, option)">{{ texts[`answer_${option}`] ?? option }}</button>
                    <button v-if="item.edit" class="ui small basic button" type="button" :title="texts.approval_edit_name_title" :disabled="Boolean(busy)" @click="editName(item.requestId, item.edit)">{{ texts.approval_edit_name }}</button>
                  </div>
                  <template v-else>{{ texts.approval_waiting }}</template>
                </div>
              </div>

              <div v-else-if="item.type === 'review'" :id="`agent-${item.key}`" class="agent-review" :class="[item.verdict === 'sign_off' ? 'agent-review-ok' : 'agent-review-changes', {'agent-found': item.key === foundKey}]">
                <div class="flex-text-block">
                  <strong>{{ format(texts.review_title, reviewerName(item.reviewer)) }}</strong>
                  <span class="ui mini label" :class="item.verdict === 'sign_off' ? 'green' : 'orange'">{{ texts[`review_${item.verdict}`] ?? item.verdict }}</span>
                  <relative-time class="tw-text-text-light" :datetime="item.time" prefix=""/>
                </div>
                <div v-if="item.summary" class="tw-whitespace-pre-wrap tw-mt-2">{{ item.summary }}</div>
                <ul v-if="item.findings.length" class="agent-review-findings">
                  <li v-for="(f, i) in item.findings" :key="i">
                    <span class="ui mini basic label" :class="{red: f.severity === 'high', orange: f.severity === 'medium'}">{{ texts[`review_severity_${f.severity}`] ?? f.severity }}</span>
                    <code v-if="f.file" class="tw-break-anywhere">{{ f.file }}<template v-if="f.line">:{{ f.line }}</template></code>
                    <span class="tw-whitespace-pre-wrap">{{ f.text }}</span>
                  </li>
                </ul>
              </div>

              <AgentTaskPipelineDraftCard v-else-if="item.type === 'pipeline_draft'" :item="item" :draft="git?.ci_branches?.find((b) => b.repo === item.repo)?.draft ?? null" :agent="engineName(task.engine)" :texts="texts" @changed="gitFeed.poke()"/>
              <AgentTaskFleetDraftCard v-else-if="item.type === 'fleet_draft'" :item="item" :draft="git?.fleet_draft ?? null" :texts="texts" @changed="gitFeed.poke()"/>
              <AgentTaskAppCard v-else-if="item.type === 'app'" :item="item" :app="taskApp" :drives="may.drive" :driver-name="userName(task.driver_id)" :texts="texts" @open="openPreview"/>
              <AgentTaskArtifactCard v-else-if="item.type === 'artifact'" :item="item" :base="taskArtifactsUrl" :deleted-by="item.deletedBy ? userName(item.deletedBy) : ''" :texts="texts"/>

              <details v-else-if="item.type === 'system' && item.kind === 'memory.reviewed' && (item.data.entry || item.data.match)" class="agent-note">
                <summary>{{ format(texts.memory_note, memoryNote(item.data)) }}</summary>
                <div class="tw-whitespace-pre-wrap">{{ systemText(item) }}</div>
                <a v-if="memoryChangeUrl(item.data.note, item.data.commit)" :href="memoryChangeUrl(item.data.note, item.data.commit)">{{ texts.memory_see_change }}</a>
              </details>
              <div v-else-if="item.type === 'system' && item.kind === 'memory.reviewed'" class="agent-note">{{ systemText(item) }}</div>
              <div v-if="item.type === 'system' && item.kind === 'memory.reviewed' && item.data.shared" class="agent-note">
                <AgentTaskMemoryCard :card="item.data.shared" :repo="repoName" :texts="texts" :entries="!item.data.entry && !item.data.match"/>
              </div>

              <details v-else-if="item.type === 'system' && item.kind === 'history.summarized'" :id="`agent-${item.key}`" class="agent-note">
                <summary>{{ systemText(item) }}</summary>
                <div class="tw-whitespace-pre-wrap tw-break-anywhere">{{ item.data.text }}</div>
              </details>

              <AgentTaskSavedLine v-else-if="item.type === 'system' && item.kind === 'x.project.saved'" :save="item.data" :task-url="taskUrl" :texts="texts"/>
              <div v-else-if="item.type === 'system' && item.kind === 'x.project.unsaved'" class="ui warning message agent-unsaved">
                <b>{{ unsavedText(item.data, texts) }}</b> {{ texts.project_unsaved_kept }}
                <div v-if="item.data.reason === 'protected' && item.data.message" class="tw-break-anywhere">{{ item.data.message }}</div>
              </div>
              <div v-else-if="item.type === 'system' && item.kind === 'turn.fallback' && item.data.from_turn" class="ui warning message agent-moved">
                <b>{{ format(texts.server_stopped, item.data.server ?? '') }}</b> {{ format(texts.fallback_moved, item.data.to ? nextAgentLabel(item.data.to) : '') }}
              </div>
              <div v-else-if="item.type === 'system' && item.kind === 'turn.failed' && !item.data.server && failedLine(item.data)" class="ui error message agent-failed">
                <b>{{ texts.failed_title }}</b> {{ failedLine(item.data) }}
                <template v-if="blockedHost && item.data.turn === blockedHost.turn">
                  <a v-if="blockedHost.link" :href="blockedHost.link">{{ format(texts.blocked_open_host, blockedHost.name) }}</a>
                  <template v-else>{{ texts.blocked_own_host }}</template>
                </template>
              </div>
              <div v-else-if="item.type === 'system'" class="agent-divider" :class="{'tw-text-red': item.kind === 'turn.failed'}">
                {{ systemText(item) }}
                <a v-if="item.kind === 'workspace.saved'" :href="savedUrl">{{ texts.saved_work }}</a>
                <a v-if="item.kind === 'pr.opened'" :href="`${pullsUrl}/${item.data.index}`">#{{ item.data.index }}</a>
                <a v-if="(item.kind === 'repo_pr.opened' || item.kind === 'repo_pr.merged') && eventPullUrl(item.data)" :href="eventPullUrl(item.data)">#{{ item.data.index }}</a>
                <a v-if="item.kind === 'ci_pull.merged' && (item.data.url?.startsWith('https://') || item.data.url?.startsWith('http://'))" :href="item.data.url">{{ item.data.repo }}#{{ item.data.index }}</a>
                <a v-if="item.kind === 'upstream.sent' && item.data.url?.startsWith('https://')" :href="item.data.url" target="_blank" rel="noopener noreferrer">{{ texts.upstream_open }}</a>
              </div>
            </template>
            <div v-if="working" class="agent-working tw-text-text-light"><span class="ui active mini inline loader"/> {{ workingText }}</div>
          </div>
          <div ref="chatEnd" class="agent-chat-end"/>
        </div>
      </div>
      <div ref="composer" class="agent-composer" :data-voice="voiceState || undefined" :aria-busy="['send', 'send_now', 'comment'].includes(busy) || undefined" @focusin="liftComposer" @focusout="dropComposer">
        <button
          v-if="jump.shown" type="button" class="agent-jump-latest" :aria-label="jump.dot ? texts.jump_latest_new : texts.jump_latest"
          :title="jump.dot ? texts.jump_latest_new : texts.jump_latest" @click="jumpToLatest"
        >
          <SvgIcon name="octicon-arrow-down" :size="16"/><span v-if="jump.dot" class="agent-jump-dot"/>
        </button>
        <div v-if="askCloseMerged" class="ui info message flex-text-block tw-mb-2" role="status">
          <span class="tw-flex-1">{{ format(texts.close_merged, mergedPull!.name) }}</span>
          <button class="ui small primary button" type="button" :class="{loading: busy === 'close'}" @click="closeMerged">{{ texts.close }}</button>
          <button class="ui small basic button" type="button" @click="dismissMerged">{{ texts.close_merged_dismiss }}</button>
        </div>
        <div v-if="showStalled" class="ui small message tw-mb-2" role="status">
          <div>{{ texts[`review_stalled_${task.review_stalled}`] ?? format(texts.review_stalled, task.review_stalled) }}</div>
          <div class="flex-text-block tw-flex-wrap tw-mt-2">
            <button v-if="findings" class="ui small primary button" type="button" :class="{loading: busy === 'send'}" :disabled="Boolean(busy)" @click="sendFindings">{{ texts.review_send_again }}</button>
            <button class="ui small basic button" type="button" @click="dismissStalled">{{ texts.review_dismiss }}</button>
          </div>
        </div>
        <div v-if="showSuggestions" class="agent-suggestions" role="group" :aria-label="texts.suggested_replies">
          <button
            v-for="(reply, i) in suggestions" :key="reply" class="ui small basic button tw-inline-flex tw-items-baseline tw-gap-2" type="button"
            :aria-keyshortcuts="String(i + 1)" :disabled="Boolean(busy)" @click="useSuggestion(reply)"
          >
            <kbd aria-hidden="true">{{ i + 1 }}</kbd>{{ reply }}
          </button>
        </div>
        <AgentTaskQueued v-if="queued && may.drive" :message="queued" :in-loop="inLoop" :busy="busy" :texts="texts" @now="sendQueued" @edit="editQueued" @remove="removeQueued"/>
        <div v-if="may.drive || may.comment" class="agent-composer-box" @dragover.prevent @drop.capture="onComposerDrop" @drop.prevent @paste.capture="onComposerPaste" @keydown.capture="onBoxKey">
          <div v-if="notice" class="agent-composer-notice flex-text-block" role="alert">
            <span class="tw-flex-1">{{ notice }}</span>
            <button class="ui mini basic icon button" type="button" :aria-label="texts.dismiss" @click="notice = ''"><SvgIcon name="octicon-x"/></button>
          </div>
          <div v-if="uploads.length" class="agent-uploads">
            <span v-for="u in uploads" :key="u.key" class="agent-upload" :class="{'agent-upload-failed': u.state === 'failed', 'agent-upload-page': u.thumb}">
              <img v-if="u.thumb" :src="u.thumb" alt="" width="44" height="30">
              <SvgIcon v-if="!u.thumb || u.state === 'uploading'" :name="u.state === 'uploading' ? 'octicon-sync' : 'octicon-paperclip'" :size="14" :class="{'rotate-clockwise': u.state === 'uploading'}"/>
              <span class="gt-ellipsis">{{ u.thumb ? shownName(u.name) : u.name }}</span>
              <button class="agent-upload-remove" type="button" :aria-label="format(texts.attach_remove, u.name)" :disabled="busy.startsWith('send')" @click="removeUpload(u)"><SvgIcon name="octicon-x" :size="12"/></button>
            </span>
          </div>
          <label for="agent-reply-text" class="tw-sr-only">{{ composerPlaceholder }}</label>
          <textarea
            id="agent-reply-text" ref="composerInput" v-model="draft" rows="1" class="agent-composer-input"
            :placeholder="composerPlaceholder"
            :disabled="may.drive && !composerOpen" @keydown="onComposerKey" @input="onComposerInput"
          />
          <div v-if="may.drive && composerNote" class="agent-composer-note">{{ composerNote }}</div>
          <div class="agent-composer-controls">
            <template v-if="may.drive">
              <template v-if="attach.enabled">
                <button class="agent-composer-icon" type="button" :aria-label="texts.attach" :title="texts.attach" :disabled="!composerOpen" @click="fileInput?.click()"><SvgIcon name="octicon-paperclip"/></button>
                <input ref="fileInput" type="file" multiple hidden :accept="attach.accept" @change="onFilesChosen">
              </template>
              <button
                ref="codeButton" class="agent-composer-icon agent-code tw-hidden" type="button" aria-pressed="false" :aria-label="texts.code_box_button"
                :data-tooltip-content="`${texts.code_box_button} (\`\`\`)`" :data-texts="codeTexts" :disabled="!composerOpen"
              >
                <SvgIcon name="octicon-code"/>
              </button>
              <div class="agent-seg" role="group" :aria-label="texts.mode">
                <button type="button" :class="{active: sendMode === 'build'}" :aria-pressed="sendMode === 'build'" @click="mode = 'build'">{{ texts.mode_build }}</button>
                <button type="button" :class="{active: sendMode === 'plan'}" :aria-pressed="sendMode === 'plan'" :aria-disabled="!plans" :title="plans ? '' : format(texts.mode_no_plan, engineName(task.engine))" @click="plans && (mode = 'plan')">{{ texts.mode_plan }}</button>
              </div>
              <template v-if="task.status !== 'done'">
                <AgentPickMenu
                  :groups="modelGroups" :value="pickValue" :label="texts.ai_model" :filter-placeholder="texts.ai_model_filter" :none-text="texts.ai_model_none"
                  :disabled="Boolean(busy)" @pick="pickModel"
                />
                <details ref="reviewersMenu" class="agent-reviewers">
                  <summary class="agent-pick" :title="texts.reviewers">
                    <SvgIcon name="octicon-eye" :size="14"/> {{ reviewersLabel }}
                  </summary>
                  <div :key="reviewersKey" class="agent-reviewers-menu" role="group" :aria-label="texts.reviewers">
                    <div v-if="!reviewerChoices.length" class="tw-text-text-light">{{ texts.reviewers_none }}</div>
                    <label v-for="(c, i) in reviewerChoices" :key="i" class="flex-text-block">
                      <input type="checkbox" :checked="c.on" :disabled="Boolean(busy) || !c.on && taskReviewers.length >= maxReviewers" @change="toggleReviewer(i)">
                      <span class="gt-ellipsis">{{ c.a.name ? (c.a.deleted ? format(texts.agent_deleted, c.a.name) : c.a.name) : reviewerName(c.a) }}</span>
                      <small v-if="c.a.name" class="tw-ml-auto tw-pl-2 tw-text-12 tw-text-text-light-3 tw-whitespace-nowrap">{{ agentHint(c.a) }}</small>
                    </label>
                    <label v-if="reviewerChoices.length" class="flex-text-block agent-reviewers-switch">
                      <input type="checkbox" :checked="task.reviews" :disabled="Boolean(busy) || !taskReviewers.length" @change="toggleReviews"> {{ texts.reviews_switch }}
                    </label>
                    <div v-if="reviewerChoices.length" class="tw-text-text-light tw-text-12">{{ texts.reviewers_hint }}</div>
                  </div>
                </details>
              </template>
              <span class="agent-composer-ends">
                <AgentVoiceMic
                  v-if="voiceShown" :state="voiceState" :levels="voiceLevels" :time="voiceTime" :texts="voice!.texts" :disabled="!voiceState && (!composerOpen || busy.startsWith('send'))"
                  @toggle="voiceToggle" @key="voiceKey"
                />
                <button v-if="showsStop" class="agent-send" type="button" :class="{loading: busy === 'stop'}" :disabled="Boolean(busy)" :aria-label="texts.stop" :title="texts.stop" @click="stop"><SvgIcon name="octicon-square-fill"/></button>
                <template v-else>
                  <button v-if="interrupts" class="agent-stop-send" type="button" :title="isMac ? texts.stop_send_title_mac : texts.stop_send_title" :disabled="Boolean(busy) || !voiceState && !canSend && !uploading" @click="requestSend(true)"><SvgIcon name="octicon-square-fill" :size="12"/> {{ texts.stop_send }}</button>
                  <button class="agent-send" type="button" :class="{loading: busy === 'send' || sendAfterUploads}" :disabled="!voiceState && !canSend && !uploading" :aria-label="sendTitle" :title="sendTitle" @click="requestSend()"><SvgIcon name="octicon-arrow-up"/></button>
                </template>
              </span>
            </template>
            <template v-else>
              <button
                ref="codeButton" class="agent-composer-icon agent-code tw-hidden" type="button" aria-pressed="false" :aria-label="texts.code_box_button"
                :data-tooltip-content="`${texts.code_box_button} (\`\`\`)`" :data-texts="codeTexts"
              >
                <SvgIcon name="octicon-code"/>
              </button>
              <span class="tw-flex-1 tw-text-text-light tw-text-12">{{ texts.comment_hint }}</span>
              <AgentVoiceMic
                v-if="voiceShown" :state="voiceState" :levels="voiceLevels" :time="voiceTime" :texts="voice!.texts" :disabled="!voiceState && busy === 'comment'"
                @toggle="voiceToggle" @key="voiceKey"
              />
              <button class="ui small button" type="button" :class="{loading: busy === 'comment'}" :disabled="!voiceState && !draft.trim()" @click="comment">{{ texts.comment }}</button>
            </template>
          </div>
        </div>
        <div v-if="voiceLine" class="agent-voice-line" :class="{'agent-voice-trouble': voiceLine.trouble}">
          <SvgIcon v-if="voiceLine.trouble" name="octicon-alert" :size="14" class="agent-voice-alert"/>
          <span>{{ voiceLine.message }}<template v-if="voiceLine.admin && voice!.admin_url"> <a :href="voice!.admin_url">{{ voice!.texts.check }}</a> {{ voice!.texts.admins_only }}</template></span>
        </div>
        <span v-if="voiceShown" class="tw-sr-only" role="status">{{ voiceSaid }}</span>
        <div v-if="usageLine" class="agent-usage-line">
          <svg class="agent-usage-line-icon" width="13" height="13" viewBox="0 0 16 16" aria-hidden="true"><path d="M8 2.5l6 10.5H2zM8 6.5v3M8 11.3v.2" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg>
          <span class="agent-usage-line-text">{{ usageLine.text }}</span>
          <button
            v-if="usageLine.swap" type="button" class="agent-usage-line-use" :aria-disabled="Boolean(busy)"
            :title="busy ? usageWords!.line_use_busy : fillUsage(usageWords!.line_use_title, engineName(usageLine.swap))" @click="useEngine(usageLine.swap)"
          >
            {{ fillUsage(usageWords!.line_use, engineName(usageLine.swap)) }}
          </button>
        </div>
        <span v-if="usageWords" class="tw-sr-only" role="status">{{ usageSaid }}</span>
        <p class="agent-composer-foot tw-text-text-light">
          <SvgIcon name="octicon-lock" :size="12"/> {{ task.project ? texts[task.seen_by === 'only_you' ? 'project_chat_seen_only_you' : 'project_chat_seen_others'] : texts.visibility }}<template v-if="voiceState === 'listening'"> · {{ voice!.texts.listening_foot }}<template v-if="!touchScreen"> · {{ voice!.texts.esc_stops }}</template></template><template v-else-if="(may.drive || may.comment) && !touchScreen"> · {{ sendHint }}</template>
          <template v-if="meter || session">
            · <span class="tw-inline-block"><!-- the figure and the line wrap as one --><span v-if="meter" class="agent-meter" :title="meterTitle">{{ meter }}</span><template v-if="meter && session"> · </template><span v-if="session" :title="session.title">{{ session.line }}</span></span>
          </template>
        </p>
      </div>
    </div>
    <div v-if="terminalOpen" ref="terminalDrawer" class="agent-task-terminal-drawer" :style="drawerStyle">
      <div
        class="agent-task-terminal-grab" :class="{active: resizingDrawer}" role="separator" tabindex="0" aria-orientation="horizontal" aria-controls="agent-task-terminal"
        :aria-label="terminal!.texts.task_resize" :aria-valuenow="drawerHeight" :aria-valuemin="drawerMin" :aria-valuemax="drawerMax"
        @pointerdown="startDrawerResize" @pointermove="moveDrawerResize" @pointerup="endDrawerResize" @pointercancel="endDrawerResize" @lostpointercapture="endDrawerResize"
        @keydown="drawerResizeKey" @dblclick="resetDrawerHeight" @mousedown.prevent
      >
        <i/>
      </div>
      <AgentTaskTerminal
        :terminal="terminal!" :task="task.index" :where="terminalPlaced.where" :branch="terminalPlaced.branch" :restored="terminalRestored"
        :agent-working="agentInFolder(task.status, turnMode)" :status="task.status" :builds="driverBuilds" :project="task.workspace_mode === 'project'" :saved-url="savedUrl"
        :class="{'tw-pointer-events-none': resizingDrawer}" @hide="hideTerminal"
      />
    </div>
  </div>
</template>

<style scoped>
.agent-task-terminal-drawer { /* as wide as the task, at the bottom of the window while the chat scrolls */
  position: sticky;
  bottom: 0;
  z-index: 6;
  margin-top: 12px;
  border-top: 1px solid var(--color-secondary-dark-1);
}

.agent-task-terminal-grab { /* the mockup's .grab, docs/anorak/design/agents/task-terminal.html */
  display: flex;
  align-items: center;
  justify-content: center;
  height: 8px;
  background: var(--color-body);
  cursor: row-resize;
  touch-action: none;
}

.agent-task-terminal-grab i {
  width: 34px;
  height: 3px;
  border-radius: 2px;
  background: var(--color-secondary-dark-1);
}

.agent-task-terminal-grab:hover i,
.agent-task-terminal-grab:focus-visible i,
.agent-task-terminal-grab.active i {
  width: 100%;
  height: 2px;
  border-radius: 0;
  background: var(--color-primary);
}

.agent-task-terminal-grab:focus-visible {
  outline: none; /* the line is the focus ring */
}

.ui.basic.button.agent-task-terminal-button.off, /* the mockup's .b.off: someone else drives */
.ui.basic.button.agent-task-terminal-button.off:hover {
  background: none;
  color: var(--color-text-light-3);
  cursor: not-allowed;
}

.ui.basic.button.agent-task-terminal-button.active {
  border-color: var(--color-primary);
  background: var(--color-primary-alpha-20);
}

.agent-task-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.agent-task-pane { /* the chat and the side panel scroll together here only when they stack beside the task list */
  display: contents;
}

.agent-task-main,
.agent-task-side,
.agent-composer { /* a readable column, centred, as the side panel is when it stacks under or over it */
  width: 100%;
  max-width: 820px;
  min-width: 0;
  margin-inline: auto;
}

.agent-task-resize {
  display: none;
}

.agent-side-tabs { /* the mockup's .tabs over the side panel */
  display: flex;
  gap: 2px;
  margin-bottom: 10px;
  border-bottom: 1px solid var(--color-secondary);
}

.agent-side-tab {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  margin-bottom: -1px;
  padding: 7px 12px;
  border: 0;
  border-bottom: 2px solid transparent;
  background: none;
  color: var(--color-text-light-2);
  font: inherit;
  font-weight: var(--font-weight-medium);
  cursor: pointer;
}

.agent-side-tab:hover,
.agent-side-tab[aria-selected="true"] {
  color: var(--color-text);
}

.agent-preview-line { /* the mockup's .fold on a phone */
  display: flex;
  align-items: center;
  gap: 7px;
  width: 100%;
  margin-bottom: 12px;
  padding: 8px 10px;
  border-radius: 6px;
  color: var(--color-text);
  font-size: 12.5px;
  text-align: left;
  white-space: nowrap;
}

.agent-preview-line-text { /* the closed triangle of the folded lines under it */
  display: list-item;
  min-width: 0;
  overflow: hidden;
  list-style: inside disclosure-closed;
  text-overflow: ellipsis;
}

@media (min-width: 1024px) {
  .agent-task-body {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 16px clamp(300px, var(--agent-side-width, 300px), calc(100% - 420px - 16px)); /* the bounds of side-width.ts */
    align-items: start;
    column-gap: 0; /* the handle is the gutter */
  }

  .agent-task-main,
  .agent-composer { /* beside the side panel the conversation takes the whole middle of the page */
    grid-area: 1 / 1;
    max-width: none;
  }

  .agent-composer {
    grid-area: 2 / 1;
  }

  .agent-task-side { /* the whole column stays in view, so nothing in it scrolls under the rest */
    grid-area: 1 / 3 / 3;
    max-width: none;
    margin-inline: 0;
    position: sticky;
    top: var(--agent-task-pinned-bottom, 12px); /* under the title where it stays on screen */
    --agent-side-room: calc(100dvh - var(--agent-task-pinned-bottom, 12px) - max(var(--page-space-bottom) + var(--agent-page-footer-height, 48px), var(--agent-task-terminal-height, 0px) + 12px));
    max-height: var(--agent-side-room);
    overflow-y: auto;
    scrollbar-width: none; /* as the task list: no bar over the panel's edge */
  }

  .agent-task-side-preview { /* the preview fills the column under its tabs */
    display: flex;
    flex-direction: column;
    height: var(--agent-side-room);
    overflow: hidden;
  }

  .agent-task-side-preview .agent-preview {
    height: auto;
    flex: 1;
  }

  .agent-task-resize {
    display: block;
    grid-area: 1 / 2 / 3;
    align-self: stretch;
    position: relative;
    cursor: col-resize;
    touch-action: none;
    user-select: none;
  }

  .agent-task-resize::before {
    content: "";
    position: absolute;
    inset: 0 calc(50% - 1px);
  }

  .agent-task-resize:hover::before,
  .agent-task-resize:focus-visible::before,
  .agent-task-resize.active::before {
    background: var(--color-primary);
  }

  .agent-task-resize:focus-visible {
    outline: none; /* the line is the focus ring, the box being as tall as the chat */
  }
}

.agent-chat {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.agent-chat.is-loading {
  min-height: 120px;
}

.agent-chat:focus {
  outline: none; /* focused only to keep the reader's place once every turn shows */
}

.agent-sub-missing {
  padding: 0 2px 8px;
  color: var(--color-text-light-2);
  font-size: 12.5px;
}

.agent-find {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 12px;
  padding: 5px 9px;
  border: 1px solid color-mix(in srgb, var(--color-purple) 45%, transparent);
  border-radius: var(--border-radius-medium);
  background: var(--color-box-body);
  color: var(--color-text-light);
}

.agent-find-query {
  color: var(--color-text);
}

.agent-find-count {
  flex: 1;
  min-width: 0;
}

.agent-find-step,
.agent-find-close {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  padding: 2px;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  background: none;
  color: var(--color-text-light);
  cursor: pointer;
}

.agent-find-close {
  border-color: transparent;
}

.agent-find-step:disabled {
  opacity: 0.5;
  cursor: default;
}

.agent-earlier { /* as T3 Code's: a quiet line across the chat */
  display: flex;
  align-items: center;
  gap: 12px;
  width: 100%;
  margin-bottom: 12px;
  padding: 4px 0;
  border: none;
  background: none;
  color: var(--color-text-light);
  font: inherit;
  cursor: pointer;
}

.agent-earlier::before,
.agent-earlier::after {
  content: "";
  flex: 1;
  border-top: 1px solid var(--color-secondary);
}

.agent-earlier:hover,
.agent-earlier:focus-visible {
  color: var(--color-text);
}

.agent-msg {
  display: flex;
  gap: 10px;
}

.agent-msg-avatar {
  flex-shrink: 0;
  width: 28px;
  height: 28px;
}

.agent-anorak {
  display: inline-grid;
  place-items: center;
  border-radius: 50%;
  color: var(--color-primary);
  background: var(--color-primary-alpha-10);
}

.agent-msg-body {
  flex: 1;
  min-width: 0;
}

.agent-msg-who {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-bottom: 4px;
}

.agent-copy { /* as Copy path on a row of Changes: shown on hover, keyboard focus, and always on a touch screen */
  display: inline-grid;
  place-items: center;
  width: 22px;
  height: 22px;
  margin-block: -3px;
  padding: 0;
  border: 1px solid transparent;
  border-radius: 5px;
  color: var(--color-text-light-2);
  opacity: 0;
  transition: var(--transition-hover-fade);
}

.agent-msg:hover .agent-copy,
.agent-plan:hover .agent-copy,
.agent-copy:focus-visible {
  opacity: 1;
}

@media (hover: none) {
  .agent-copy {
    opacity: 1;
  }
}

.agent-bubble {
  padding: 8px 12px;
  border-radius: var(--border-radius);
  background: var(--color-box-body-highlight);
  overflow-wrap: anywhere;
}

/* people on the right, Anorak's plain text on the left, as in every AI chat */
.agent-msg-human {
  flex-direction: row-reverse;
}

.agent-msg-human .agent-msg-body {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
}

.agent-msg-human .agent-msg-body > * { /* what's wider would spill off the left, where the page can't scroll */
  max-width: 100%;
}

.agent-msg-human .agent-msg-who {
  flex-wrap: wrap;
  justify-content: flex-end;
  overflow-wrap: anywhere;
}

.agent-msg-human .agent-bubble {
  max-width: 85%;
  border-radius: 16px;
}

.agent-msg-human .agent-attachments {
  justify-content: flex-end;
}

.agent-reply {
  overflow-wrap: anywhere;
}

.agent-msg-comment .agent-bubble {
  border: 1px dashed var(--color-secondary);
  background: transparent;
}

.agent-work, /* the agent's work, quieter than the replies */
.agent-note {
  margin-left: 38px;
  color: var(--color-text-light);
  font-size: 13px;
}

.agent-work > summary,
.agent-note > summary {
  cursor: pointer;
}

.agent-plan {
  margin-left: 38px;
  padding: 10px 14px;
  border: 1px solid var(--color-primary);
  border-radius: var(--border-radius);
  background: var(--color-primary-alpha-10);
}

.agent-plan-old {
  border-color: var(--color-secondary);
  background: transparent;
}

.agent-plan-steps {
  padding-top: 8px;
  border-top: 1px solid var(--color-secondary);
}

.agent-plan-steps ol {
  margin: 4px 0 0;
  padding-left: 20px;
}

.agent-plan-step-edit {
  margin-top: 6px;
}

.agent-plan-step-edit input {
  flex: 1;
}

.agent-plan-step-edit textarea {
  margin-top: 4px;
}

.agent-approval {
  margin-left: 38px;
  padding: 10px 14px;
  border: 1px solid var(--color-yellow);
  border-radius: var(--border-radius);
  background: color-mix(in srgb, var(--color-yellow) 10%, transparent);
}

.agent-permission {
  margin: 4px 0 14px 38px;
  padding: 12px 14px;
  border: 1px solid var(--color-purple);
  border-radius: 10px;
  background: color-mix(in srgb, var(--color-purple) 8%, var(--color-box-body));
}

.agent-permission-title {
  font-size: 12px;
  font-weight: var(--font-weight-semibold);
  color: var(--color-purple);
  text-transform: uppercase;
  letter-spacing: 0.04em;
}

.agent-permission-sentence {
  font-size: 15.5px;
  font-weight: var(--font-weight-semibold);
  margin: 4px 0 2px;
}

.agent-permission-line {
  color: var(--color-text-light-1);
  font-size: 13px;
}

.agent-permission-why {
  margin-top: 8px;
  font-size: 13px;
  color: var(--color-text-light);
}

.agent-permission-details {
  margin-top: 8px;
  font-size: 12.5px;
}

.agent-permission-details pre {
  margin: 4px 0 0;
  max-height: 240px;
  overflow: auto;
  white-space: pre-wrap;
  word-break: break-all;
}

.agent-permission-actions {
  margin-top: 10px;
}

.agent-permission-actions a {
  color: var(--color-text-light-1);
  font-size: 12.5px;
  text-decoration: underline;
}

.agent-approval-lead {
  color: var(--color-yellow);
}

.agent-review {
  margin-left: 38px;
  padding: 10px 14px;
  border: 1px solid var(--color-secondary);
  border-left-width: 3px;
  border-radius: var(--border-radius);
}

.agent-review-ok {
  border-left-color: var(--color-green);
}

.agent-review-changes {
  border-left-color: var(--color-orange);
}

.agent-review-findings {
  margin: 8px 0 0;
  padding-left: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.agent-reviewers {
  position: relative;
}

.agent-reviewers > summary {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  cursor: pointer;
  list-style: none;
}

.agent-reviewers > summary::-webkit-details-marker {
  display: none;
}

.agent-reviewers-menu {
  position: absolute;
  bottom: calc(100% + 4px);
  left: 0;
  z-index: 10;
  width: min(300px, calc(100vw - 32px)); /* the mockup's, frame 4 */
  padding: 8px 10px;
  font-size: 13px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  background: var(--color-box-body);
  box-shadow: 0 4px 12px var(--color-shadow);
}

.agent-reviewers-switch {
  padding-top: 6px;
  border-top: 1px solid var(--color-secondary);
}

.agent-approval-summary {
  display: inline-block;
  margin-top: 6px;
  white-space: pre-wrap; /* a card's lines and a command's, as written */
}

.agent-divider {
  display: flex;
  align-items: center;
  gap: 8px;
  color: var(--color-text-light);
  font-size: 12px;
}

.agent-divider::before,
.agent-divider::after {
  content: "";
  flex: 1;
  border-top: 1px solid var(--color-secondary);
}

.agent-moved.ui.message,
.agent-failed.ui.message {
  margin: 0;
  padding: 10px 12px;
}

.agent-moved b {
  color: var(--color-warning-text);
}

.agent-working {
  margin-left: 38px;
}

/* the composer floats over the conversation at the bottom of the window, as in every AI chat, over the terminal when it's open */
.agent-composer {
  position: sticky;
  bottom: var(--agent-task-terminal-height, 0px);
  z-index: 5;
  margin-top: 16px;
  padding: 16px 0 8px;
  background: linear-gradient(to bottom, transparent, var(--color-body) 16px);
}

/* beside the task list the page never scrolls (agents.css): the title, the composer and the terminal stay put, and the
   chat and the side panel scroll, and spring at their ends, by themselves; stacked, they scroll as one */
@media (min-width: 768px) {
  .agent-workspace .agent-task {
    display: flex;
    flex: 1;
    flex-direction: column;
    min-height: 0;
  }

  .agent-workspace .agent-task-body {
    flex: 1;
    min-height: 0;
    gap: 0;
  }

  .agent-workspace .agent-task-pane {
    display: flex;
    flex: 1;
    flex-direction: column;
    gap: 12px;
    min-height: 0;
    padding-bottom: 16px; /* the last line clears the composer's fade */
    overflow-y: auto;
    overscroll-behavior: contain;
  }

  .agent-workspace .agent-task-main {
    order: -1;
  }

  .agent-workspace .agent-composer {
    position: relative;
    bottom: auto;
    flex: none;
    margin-top: 0;
    padding-top: 0;
    background: var(--color-body);
  }

  .agent-workspace .agent-composer::before { /* the chat fades out over it, as it did when it scrolled under it */
    content: "";
    position: absolute;
    inset: auto 0 100%;
    height: 16px;
    background: linear-gradient(to bottom, transparent, var(--color-body));
    pointer-events: none;
  }

  .agent-workspace .agent-task-terminal-drawer {
    position: relative;
    flex: none;
  }
}

@media (min-width: 1024px) {
  @container agent-main (min-width: 924px) {
    .agent-workspace .agent-task-pane {
      display: contents;
    }

    .agent-workspace .agent-task-body {
      grid-template-rows: minmax(0, 1fr) auto;
      align-items: stretch;
    }

    .agent-workspace .agent-task-main,
    .agent-workspace .agent-task-side {
      position: relative;
      top: auto;
      max-height: none;
      overflow-y: auto;
      overscroll-behavior: contain;
    }

    .agent-workspace .agent-task-main {
      padding-bottom: 16px;
    }

    .agent-workspace .agent-task-side-preview {
      height: auto;
      overflow: hidden;
    }
  }
}

/* over the chat just above the composer, so nothing in the composer is ever under it */
.agent-jump-latest {
  position: absolute;
  bottom: 100%;
  left: 50%;
  display: grid;
  place-items: center;
  width: 36px;
  height: 36px;
  padding: 0;
  border: 1px solid var(--color-secondary);
  border-radius: 50%;
  background: var(--color-box-body);
  color: var(--color-text);
  box-shadow: 0 2px 6px var(--color-shadow);
  cursor: pointer;
  transform: translateX(-50%);
}

.agent-jump-latest:hover {
  background: var(--color-hover);
}

.agent-jump-dot {
  position: absolute;
  top: 1px;
  right: 1px;
  width: 10px;
  height: 10px;
  border: 2px solid var(--color-box-body);
  border-radius: 50%;
  background: var(--color-primary);
}

.agent-suggestions {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-bottom: 8px;
}

.agent-suggestions .ui.button {
  max-width: 100%;
  margin: 0;
  white-space: normal;
  overflow-wrap: anywhere;
  text-align: left;
}

.agent-composer-box {
  position: relative; /* voice typing's mirror sits on the textarea */
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 12px 14px 10px;
  border: 1px solid var(--color-secondary);
  border-radius: 16px;
  background: var(--color-box-body);
  box-shadow: 0 4px 16px var(--color-shadow);
}

.agent-composer-input.agent-voice-hidden-text { /* voice typing's mirror shows the text meanwhile, the live words grey */
  color: transparent;
  caret-color: var(--color-text);
}

.agent-composer-box:focus-within {
  border-color: var(--color-primary);
}

.agent-composer-input {
  width: 100%;
  min-height: 24px;
  padding: 4px 2px;
  border: none;
  outline: none;
  resize: none;
  background: transparent;
  color: var(--color-text);
  font: inherit;
  line-height: 1.5;
}

@media (min-width: 768px) {
  .agent-composer-input { /* three lines to write in; phones keep one, the keyboard takes their room */
    min-height: 4.5em;
  }
}

.agent-attachments {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-start;
  gap: 6px;
  margin-top: 6px;
}

.agent-attachment {
  display: inline-flex;
  align-items: center;
  max-width: 100%;
  overflow-wrap: anywhere;
  padding: 4px 8px;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  color: var(--color-text);
  text-decoration: none;
}

.agent-attachment:hover {
  border-color: var(--color-primary);
}

.agent-attachment img {
  display: block;
  max-width: 240px;
  max-height: 180px;
  margin: -4px -8px;
  border-radius: var(--border-radius);
}

.agent-composer-notice {
  padding: 4px 8px;
  border-radius: var(--border-radius);
  background: var(--color-error-bg);
  color: var(--color-error-text);
}

.agent-composer-note {
  font-size: 12px;
  color: var(--color-text-light-2);
}

.agent-composer-controls {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.agent-composer-ends { /* wraps as one */
  display: inline-flex;
  align-items: center;
  gap: 6px;
  margin-left: auto;
}

.agent-pick { /* chips, as the workspace composer's */
  max-width: 11rem;
  height: 28px;
  padding: 0 10px;
  border: 1px solid var(--color-secondary);
  border-radius: 999px;
  background: transparent;
  color: var(--color-text);
  font-size: 13px;
}

.agent-msg-agent { /* the mockup's, frame 4 */
  font-size: 11px;
  line-height: 18px;
  padding: 0 6px;
  border: 1px solid var(--color-secondary-dark-1);
  border-radius: 4px;
  color: var(--color-text-light);
}

.agent-meter {
  font-variant-numeric: tabular-nums;
}

.agent-composer-foot {
  margin: 6px 0 0;
  font-size: 12px;
  text-align: center;
}

@media (pointer: coarse) { /* at least 32px to tap */
  .agent-work > summary {
    padding-block: 6px;
  }

  .agent-pick {
    height: 32px;
  }
}
</style>
