<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, shallowRef, useTemplateRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import type {SvgName} from '../svg.ts';
import AgentTaskGit from './AgentTaskGit.vue';
import AgentTaskIssues from './AgentTaskIssues.vue';
import AgentTaskEpic from './AgentTaskEpic.vue';
import AgentTaskContext from './AgentTaskContext.vue';
import AgentTaskPipelineRuns from './AgentTaskPipelineRuns.vue';
import AgentTaskArtifacts from './AgentTaskArtifacts.vue';
import AgentTaskArtifactCard from './AgentTaskArtifactCard.vue';
import AgentTaskMemoryCard from './AgentTaskMemoryCard.vue';
import AgentTaskPipelineDraftCard from './AgentTaskPipelineDraftCard.vue';
import AgentTaskFleetDraftCard from './AgentTaskFleetDraftCard.vue';
import AgentTaskRepoMCP from './AgentTaskRepoMCP.vue';
import AgentPickMenu, {type PickGroup} from './AgentPickMenu.vue';
import {confirmModal} from '../features/comp/ConfirmModal.ts';
import {deleteTask, runCommand, type CommandResult} from '../features/agents/task-commands.ts';
import {confirmDelete, deleteRefusals} from '../features/agents/task-delete.ts';
import {showErrorToast} from '../modules/toast.ts';
import {GET} from '../modules/fetch.ts';
import {formatBytes} from '../utils.ts';
import {ChatModel, agentName, askedMode, failedLine as failedLineOf, chatRows, firstShownRow, inReviewLoop, turnsShown, reviewFindings, shortPath, statusView, suggestedReplies, toolKind, type AgentEvent, type ChatItem, type PermissionCard, type PlanStep, type TurnAgent, type WorkRun, type WorkStep} from '../features/agents/chat-model.ts';
import {findRows, findWords, highlightRanges} from '../features/agents/chat-find.ts';
import {TaskFeed, type AgentEngine, type AgentUser, type EventsPage, type FeedConnection, type TaskState, type TaskAgent} from '../features/agents/task-feed.ts';
import {TaskGitFeed, checkStateIcon, gitKinds, type TaskGit, type UpstreamPreview} from '../features/agents/task-git.ts';
import type {EventRepo} from '../features/agents/added-repos.ts';
import {contextTurns, type ContextTurn} from '../features/agents/context-model.ts';
import {latestTurnAI, percent, tokens, type LiveContext, type TurnAI} from '../features/agents/turn-ai.ts';
import {localUserSettings} from '../modules/user-settings.ts';
import {modelOptions} from '../features/agents/model-choices.ts';
import {engineName, modelLabel} from '../features/agents/agent-profiles.ts';
import {pickable} from '../features/agents/agent-chip.ts';
import {sendsOnEnter, touchScreen} from '../features/agents/enter-sends.ts';
import {repoMarkEvent, type RepoMark} from '../features/agents/repo-setup.ts';
import {pastedFiles, removeAttachment, uploadAttachment} from '../features/agents/uploads.ts';
import {suggestionKey} from '../features/agents/suggestion-keys.ts';
import type {TaskIssue} from '../features/agents/task-issues.ts';
import {clampSideWidth, dragWidth, expandedShare, maxSideWidth, sideMin, sideWidthKey} from '../features/agents/side-width.ts';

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
  state: TaskState,
  texts: Record<string, string>,
  where: {id: number, name: string, link: string, pipeline?: string, color: string, icon: string} | null, // the repo's box, in the workspace only
}>();

const whereBox = ref(props.where); // its colour and icon follow the sidebar's popup
function remark(e: Event) {
  const mark = (e as CustomEvent<RepoMark>).detail;
  if (whereBox.value && String(whereBox.value.id) === mark.repo) {
    whereBox.value = {...whereBox.value, color: mark.color, icon: mark.icon || (whereBox.value.pipeline ? 'octicon-workflow' : 'octicon-repo')};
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
const shortSha = (sha: string) => sha.slice(0, 10);

// the AI behind the task: what its latest turn ran on and how full its context is, and the driver's picks for the next
const ai = shallowRef<TurnAI | null>(null);
let live: LiveContext | null = null; // the running turn's context window, as the host last reported it
const asked = shallowRef('plan'); // the mode the latest turn was asked for, the composer's own
const suggestions = shallowRef<string[]>([]); // replies the latest turn suggested
const suggestionsSeq = shallowRef(0); // the seq of the call that suggested them
const inLoop = shallowRef(false); // the latest turn is a review or fix turn
const findings = shallowRef(''); // the latest review's findings, as text to send back
const stalledSeq = shallowRef(0); // the latest review.stalled's
const contexts = shallowRef<ContextTurn[]>([]); // what each turn had in its context
const readAI = () => {
  ai.value = latestTurnAI(model.events, live);
  asked.value = askedMode(model.events);
  const suggested = suggestedReplies(model.events);
  suggestions.value = suggested.replies;
  suggestionsSeq.value = suggested.seq;
  inLoop.value = inReviewLoop(model.events);
  findings.value = reviewFindings(model.events);
  stalledSeq.value = model.events.findLast((e) => e.kind === 'review.stalled')?.seq ?? 0;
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
  return !chatEnd.value || chatEnd.value.getBoundingClientRect().top <= window.innerHeight + 160;
}

function scrollToChatEnd() {
  const end = chatEnd.value;
  if (!end) return;
  end.style.scrollMarginBottom = `${composer.value!.offsetHeight}px`; // the last message clears the composer over it, however tall
  end.scrollIntoView({block: 'end'});
}

// update applies a change to the model and shows the result once per frame, however many deltas came meanwhile
function update(change: () => boolean) {
  if (!frame) follow = atChatEnd();
  if (!change() || frame) return;
  frame = requestAnimationFrame(async () => {
    frame = 0;
    items.value = model.items();
    historyIn.value = historyEnd;
    if (follow) {
      await nextTick();
      scrollToChatEnd();
    }
  });
}

const loadedHead: number = props.state.task.head_seq!;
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
  },
  onDelta: (e: AgentEvent) => update(() => model.addDelta(e)),
  onContext: (m) => {
    live = {turn: m.turn, used: m.used_tokens, window: m.window_tokens};
    readAI();
  },
  onState: (s: TaskState) => {
    state.value = s;
    Object.assign(users, s.users);
  },
  onConnection: (c: FeedConnection) => { connection.value = c },
  onGit: () => {
    gitFeed.poke();
    readUpstream(); // the branch may have moved without an event, as a person's push
  },
});

const failedLine = (d: {reason?: string, blocker?: string, detail?: string}) => failedLineOf(props.texts, d);
const blockedHost = computed(() => state.value.blocked_host);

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
    case 'review.stalled': // the card by the composer says why
      return props.texts.review_stalled_line;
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

const decisionText: Record<string, string> = {allow_once: 'allow_once', allow_task: 'allow_task', allow_all: 'allow_all', deny: 'deny'};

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
  window.scrollBy(0, anchor.getBoundingClientRect().top - top);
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
  if (e.key !== 'Escape' || e.defaultPrevented || !findOpen.value || target.closest('.agent-find, a, button, summary, input, textarea, select, dialog, .ui.modal') || target.isContentEditable) return;
  closeFind();
}
document.addEventListener('keydown', escapeFind);
onBeforeUnmount(() => document.removeEventListener('keydown', escapeFind));
let marking = 0;
watch([findKeys, shownRows], async () => { // marks the words in the shown rows holding them; browsers without custom highlights mark nothing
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
// the memory saves of a run, with the note each went to
const memorySteps = (run: WorkRun) => run.steps.flatMap((s) => (s.item.type === 'tool' && s.item.memory ? [{key: s.key, memory: s.item.memory}] : []));
const runOpen = (run: WorkRun) => openRuns.has(run.key) || run.steps.some((s) => openRuns.has(s.key));
function toggleRun(run: WorkRun, e: Event) {
  const open = (e.target as HTMLDetailsElement).open;
  for (const key of [run.key, ...run.steps.map((s) => s.key)]) {
    if (open) openRuns.add(key);
    else openRuns.delete(key);
  }
}

function duration(ms: number): string {
  const s = Math.round(ms / 1000), m = Math.floor(s / 60), h = Math.floor(m / 60);
  if (h) return `${h}h ${m % 60}m`;
  return m ? `${m}m ${s % 60}s` : `${s}s`;
}

function workSummary(run: WorkRun): string {
  const c = run.counts;
  const parts = (['read', 'edit', 'command', 'other', 'checkpoint'] as const).filter((k) => c[k]).map((k) => format(props.texts[`work_${k}${c[k] === 1 ? '' : '_n'}`], c[k]));
  const ms = run.start && run.end ? Date.parse(run.end) - Date.parse(run.start) : 0;
  if (!parts.length) return ms >= 1000 ? format(props.texts.thought_for, duration(ms)) : props.texts.step_thought;
  return [ms >= 1000 ? format(props.texts.work_for, duration(ms)) : props.texts.work, ...parts].join(' · ');
}

const statusIcons: Record<string, {icon: SvgName, color: string}> = {
  running: {icon: 'octicon-dot-fill', color: 'tw-text-blue'},
  ok: {icon: 'octicon-check', color: 'tw-text-green'},
  error: {icon: 'octicon-x', color: 'tw-text-red'},
  denied: {icon: 'octicon-circle-slash', color: 'tw-text-red'},
};

function stepStatus(step: WorkStep): string {
  const i = step.item;
  if (i.type === 'tool') return i.status ? (statusIcons[i.status] ? i.status : 'error') : 'running';
  if (i.type === 'streaming') return 'running';
  if (i.type === 'approval') return i.decision === 'deny' || i.state === 'voided' ? 'denied' : 'ok';
  return '';
}

function stepTitle(step: WorkStep): string {
  const i = step.item;
  if (i.type === 'tool') return i.title || i.tool;
  return i.type === 'approval' ? i.summary : '';
}

function stepLabel(step: WorkStep): string {
  const i = step.item;
  if (i.type === 'thinking') return props.texts.step_thought;
  if (i.type === 'streaming') return props.texts.thinking;
  if (i.type === 'approval') return `${i.tool} · ${shortPath(i.summary)}`;
  if (i.type !== 'tool') return '';
  const title = shortPath(i.title || i.tool), kind = toolKind(i.tool);
  if (kind === 'command') return title;
  if (kind === 'mcp') {
    const [server, ...name] = i.tool.slice('mcp__'.length).split('__');
    return title === name.join('__') ? `${server} · ${title}` : `${server} · ${name.join('__')} · ${title}`;
  }
  if (kind === 'other') return title === i.tool ? title : `${i.tool} · ${title}`;
  return format(props.texts[`step_${kind}`], title);
}

const stepApproval = (step: WorkStep) => (step.item.type === 'approval' ? step.item : step.approval);

function stepTag(step: WorkStep): string {
  const a = stepApproval(step);
  if (a) return props.texts[a.state === 'voided' ? 'tag_voided' : `tag_${decisionText[a.decision] ?? 'deny'}`];
  const status = step.item.type === 'tool' ? step.item.status : '';
  return status && status !== 'ok' ? props.texts[`tool_${status}`] ?? status : '';
}

function approvalOutcome(a: Extract<ChatItem, {type: 'approval'}>): string {
  if (a.state === 'voided') return format(props.texts.approval_voided, reason('voided', a.reason));
  return props.texts[`approval_${decisionText[a.decision] ?? 'deny'}`];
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

// the working line names the newest call still running
const runningStep = computed(() => {
  const last = rows.value.at(-1);
  if (last?.type !== 'work') return '';
  for (const step of [...last.steps].reverse()) {
    if (step.item.type === 'tool' && !step.item.status) return stepLabel(step);
  }
  return '';
});

// writing: what the doer may do comes with the state; the server checks every operation anyway
const may = computed(() => state.value.may);
const waitsOnDriver = computed(() => ['plan_ready', 'idle', 'stopped', 'failed'].includes(task.value.status));
const takesMessage = computed(() => waitsOnDriver.value || task.value.status === 'done'); // a message reopens a completed task
const draft = shallowRef('');
const mode = shallowRef('');
// an engine without a planning mode Anorak checked, such as an agent from the ACP list, can't plan
const plans = computed(() => window.config.engines.find((e) => e.name === task.value.engine)?.plans ?? true);
const sendMode = computed(() => mode.value || (plans.value ? asked.value : 'build'));
const editing = shallowRef(''); // the revision whose plan is being edited
const editOutdated = computed(() => Boolean(editing.value) && !items.value.some((i) => i.type === 'plan' && i.latest && i.revisionId === editing.value));
const planDraft = shallowRef('');
const stepsDraft = ref<PlanStep[]>([]); // the edited plan's steps, none for a single issue
const editedSteps = shallowRef<PlanStep[]>([]); // the steps of the revision being edited, to send stepsDraft only when changed
const stepsReady = computed(() => stepsDraft.value.length !== 1 && stepsDraft.value.every((s) => s.title.trim()));
const busy = shallowRef(''); // the action on its way, one at a time
const notice = shallowRef('');
watch([draft, editing], () => { notice.value = '' });

const errorTexts: Record<string, string> = {
  stale: 'err_stale', invalid_transition: 'err_stale', signed_out: 'err_signed_out', forbidden: 'err_forbidden',
  not_eligible: 'err_not_eligible', not_connected: 'err_not_connected', no_server: 'err_no_server', too_large: 'err_too_large', takeover_running: 'err_takeover_running',
  already_approved: 'err_stale', no_base: 'err_no_base', no_host: 'err_no_host', no_own_host: 'err_no_own_host', not_mapped: 'err_not_mapped', damaged: 'damaged',
  too_many: 'err_issue_too_many', invalid: 'err_issue_invalid', invalid_attachment: 'err_attachment', effort_unsupported: 'err_effort_unsupported',
  push_failed: 'err_upstream_push', upstream_refused: 'err_upstream', token_refused: 'err_upstream', upstream_failed: 'err_upstream',
  upstream_unreachable: 'err_upstream', closed: 'git_upstream_blocker_closed', no_sign_in: 'git_upstream_blocker_no_sign_in',
  no_branch: 'git_upstream_blocker_no_branch', no_upstream_base: 'git_upstream_blocker_no_upstream_base',
  nothing_to_send: 'git_upstream_blocker_nothing_to_send', not_ready: 'git_blocker_no_checkpoint', nothing_ahead: 'git_blocker_nothing_ahead',
  unknown: 'git_blocker_unknown', upstream: 'git_blocker_upstream', pull_exists: 'git_blocker_pull_exists',
  not_offered: 'epic_card_err_not_offered', steps_started: 'epic_card_err_steps_started',
};
// the Repos card's refusals, some of whose codes other commands use for other things
const reposErrorTexts: Record<string, string> = {
  ...errorTexts, name_needed: 'repos_err_name_needed', name_changed: 'repos_err_name_changed', exists: 'repos_err_exists',
  too_many: 'repos_err_too_many', added_repo_private: 'repos_err_private', refused: 'repos_err_refused', collision: 'repos_err_collision',
  project_mode: 'repos_blocked_project_mode', pipeline_task: 'repos_blocked_pipeline_task', not_available: 'repos_blocked_not_available',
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
type Upload = {key: number, name: string, uuid: string, state: 'uploading' | 'done' | 'failed'};
const uploads: Upload[] = reactive([]);
let uploadKeys = 0;
const uploading = computed(() => uploads.some((u) => u.state === 'uploading'));
const uploaded = computed(() => uploads.filter((u) => u.state === 'done').map((u) => u.uuid));
const fileInput = useTemplateRef<HTMLInputElement>('fileInput');

async function addFiles(files: File[]) {
  for (const file of files) {
    if (uploads.filter((u) => u.state !== 'failed').length >= props.attach.max_files) {
      notice.value = format(props.texts.attach_too_many, props.attach.max_files);
      return;
    }
    const upload: Upload = reactive({key: ++uploadKeys, name: file.name, uuid: '', state: 'uploading'});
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

function onComposerDrop(e: DragEvent) {
  if (props.attach.enabled && may.value.drive && composerOpen.value) addFiles(Array.from(e.dataTransfer?.files ?? []));
}

function onComposerPaste(e: ClipboardEvent) {
  const files = pastedFiles(e);
  if (!files.length || !props.attach.enabled || !may.value.drive || !composerOpen.value) return;
  e.preventDefault();
  addFiles(files);
}

const taskArtifactsUrl = computed(() => `${props.artifactsUrl}/${task.value.index}`);
const attachmentUrl = (id: string) => `${props.taskUrl}/attachments/${encodeURIComponent(id)}`;
const isImage = (name: string) => /\.(?:png|jpe?g|gif|webp|avif)$/i.test(name); // not svg, which a page can't show safely inline
// the driver's message wins over a running turn or a pending approval: sending stops the turn first
const interrupts = computed(() => working.value || task.value.status === 'needs_you');
const composerOpen = computed(() => takesMessage.value || interrupts.value);
const composerNote = computed(() => { // what sending does now
  if (queuedKeeps.value) return props.texts.ai_queued_keeps;
  if (interrupts.value) return props.texts[inLoop.value ? 'composer_interrupts' : task.value.status === 'needs_you' ? 'composer_answer_or_send' : 'composer_stops_turn'];
  if (task.value.status !== 'done') return '';
  return task.value.archived ? props.texts.composer_archived : props.texts.composer_done;
});
const canSend = computed(() => composerOpen.value && !uploading.value && Boolean(draft.value.trim() || uploaded.value.length));
const showsStop = computed(() => interrupts.value && may.value.manage && !draft.value.trim() && !uploads.length); // the send button stops the turn while there's nothing to send

async function send() {
  if (!canSend.value) return;
  if (!takesMessage.value) {
    let stopped = false;
    await act('stop', '/stop', {}, () => { stopped = true });
    if (!stopped) return;
  }
  const sent = uploaded.value;
  const reopens = task.value.status === 'done';
  act('send', '/messages', {text: draft.value.trim(), mode: sendMode.value, after_seq: head(), attachments: sent}, () => {
    if (reopens) notNowToMerged();
    draft.value = '';
    mode.value = '';
    uploads.splice(0, uploads.length, ...uploads.filter((u) => !sent.includes(u.uuid))); // files added meanwhile stay
  });
}

// sending while files upload sends once they're up
const sendAfterUploads = shallowRef(false);
function requestSend() {
  if (uploading.value && composerOpen.value) sendAfterUploads.value = true;
  else send();
}
watch(uploading, (now) => {
  if (now || !sendAfterUploads.value) return;
  sendAfterUploads.value = false;
  if (!uploads.some((u) => u.state === 'failed')) send(); // with a file failed, its driver decides: remove it or add it again
});
const comment = () => draft.value.trim() && act('comment', '/comments', {text: draft.value.trim()}, () => { draft.value = '' });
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
  nextTick(() => composerInput.value?.focus()); // the card goes, and focus with it
});
// an add_repo card's public name is changed by denying the card and telling the agent the name, which it asks with again
const editName = (requestId: string, name: string) => act('answer_deny', `/approvals/${encodeURIComponent(requestId)}`, {decision: 'deny'}, () => {
  const ask = format(props.texts.approval_edit_name_text, name);
  draft.value = draft.value.trim() ? `${draft.value.trimEnd()}\n${ask}` : ask; // never drops what the driver was writing
  nextTick(() => composerInput.value?.focus());
});
const stop = () => act('stop', '/stop', {});
const openPull = () => act('pull', '/pull', {});

// the Repos card's commands (docs/anorak/agents.md, "Added repos")
const setMergeOrder = (order: number[]) => act('merge_order', '/merge-order', {order}, undefined, reposErrorTexts);
const mergeAllRepos = () => act('merge_all', '/merge-all', git.value!.merge_all!.next!, undefined, reposErrorTexts);
const addRepo = (body: {repo: string, name?: string, expect?: string}) => act('add_repo', '/repos', body, undefined, reposErrorTexts);
const removeRepo = (repo: string) => act('remove_repo', '/repos/remove', {repo}, undefined, reposErrorTexts);
const restoreRepo = (repo: string) => act('restore_repo', '/repos/restore', {repo}, undefined, reposErrorTexts);
function askFix(text: string) {
  draft.value = draft.value.trim() ? `${draft.value.trimEnd()}\n${text}` : text;
  nextTick(() => composerInput.value?.focus());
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
  if (document.title.startsWith(was)) document.title = title + document.title.slice(was.length);
});

async function close() {
  if (await confirmModal({header: props.texts.close_header, content: props.texts.close_body, confirmButtonColor: 'red'})) act('close', '/close', {});
}
async function remove() {
  if (busy.value) return;
  const confirmed = await confirmDelete({header: props.texts.delete_header, body: props.texts.delete_body, branch: task.value.branch || undefined, branchLabel: props.texts.delete_branch});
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

function onComposerKey(e: KeyboardEvent) {
  if (!sendsOnEnter(e)) return;
  e.preventDefault();
  if (may.value.drive) {
    requestSend();
  } else {
    comment();
  }
}

const composerInput = useTemplateRef<HTMLTextAreaElement>('composerInput');
const pickedSeq = shallowRef(0); // the suggestions a reply was sent from, hidden until a later turn suggests some
const showSuggestions = computed(() => may.value.drive && waitsOnDriver.value && suggestions.value.length > 0 && !draft.value && pickedSeq.value !== suggestionsSeq.value);
function useSuggestion(reply: string) {
  if (busy.value || sendAfterUploads.value || pickedSeq.value === suggestionsSeq.value) return;
  pickedSeq.value = suggestionsSeq.value;
  draft.value = reply;
  requestSend();
}
function onSuggestionKey(e: KeyboardEvent) {
  if (!showSuggestions.value || reviewersMenu.value?.open || composer.value!.querySelector('.ui.dropdown.active') || document.querySelector('.ui.dimmer.active')) return;
  const i = suggestionKey(e, composerInput.value, suggestions.value.length);
  if (i < 0) return;
  e.preventDefault();
  useSuggestion(suggestions.value[i]);
}
function fitComposer() {
  const el = composerInput.value;
  if (!el) return;
  el.style.height = 'auto';
  el.style.height = `${Math.min(el.scrollHeight, window.innerHeight * 0.5)}px`;
}
watch(draft, () => nextTick(fitComposer));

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
const sizeObserver = new ResizeObserver((entries) => {
  for (const {target} of entries) document.documentElement.style.setProperty(sizeVars.get(target)!, `${(target as HTMLElement).offsetHeight}px`);
});
const storedWidth = shallowRef(clampSideWidth(Number(localUserSettings.getString(widthSetting, String(sideMin))), Infinity));
const expanded = shallowRef(false);
const sideWidth = computed(() => clampSideWidth(expanded.value ? expandedShare * bodyWidth.value : storedWidth.value, bodyWidth.value));
const sideStyle = computed(() => ({'--agent-side-width': expanded.value ? `${expandedShare * 100}%` : `${storedWidth.value}px`}));
const resizing = shallowRef(false);
let drag: {x: number, width: number, pointer: number} | null = null;
const saveSideWidth = () => localUserSettings.setString(widthSetting, String(storedWidth.value));
function setSideWidth(px: number) {
  if (px === sideWidth.value) return; // expanded stays until the width really changes
  expanded.value = false;
  storedWidth.value = px;
}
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
    expanded.value = !expanded.value;
    return;
  }
  const px = sideWidthKey(e, sideWidth.value, bodyWidth.value);
  if (px === null) return;
  e.preventDefault();
  setSideWidth(px);
  saveSideWidth();
}
function resetSideWidth() {
  expanded.value = false;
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
  box.style.bottom = box.contains(document.activeElement) && viewport.scale === 1 && covered > 0 ? `${covered}px` : '';
}

function dropComposer(e: FocusEvent) { // the keyboard closes with the focus, sometimes before the viewport says so
  if (!composer.value!.contains(e.relatedTarget as Node | null)) composer.value!.style.removeProperty('bottom');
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
  sizeVars.set(taskHead.value!, '--agent-task-head-height').set(taskHeading.value!, '--agent-task-heading-height');
  const footer = document.querySelector('.page-footer');
  if (footer) sizeVars.set(footer, '--agent-page-footer-height');
  for (const el of sizeVars.keys()) sizeObserver.observe(el);
  document.addEventListener('click', closeReviewers);
  document.addEventListener('keydown', closeReviewers);
  document.addEventListener('keydown', onSuggestionKey);
});
onBeforeUnmount(() => {
  clearInterval(upstreamTimer);
  if (touchScreen) {
    window.visualViewport!.removeEventListener('resize', liftComposer);
    window.visualViewport!.removeEventListener('scroll', liftComposer);
  }
  bodyObserver.disconnect();
  sizeObserver.disconnect();
  for (const name of sizeVars.values()) document.documentElement.style.removeProperty(name);
  document.removeEventListener('click', closeReviewers);
  document.removeEventListener('keydown', closeReviewers);
  document.removeEventListener('keydown', onSuggestionKey);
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
        <h2 class="agent-task-name tw-break-anywhere" :class="{'tw-flex-1': renaming}">
          <input
            v-if="renaming" ref="titleInput" v-model="titleDraft" class="agent-task-title-input tw-w-full" type="text" maxlength="80"
            :aria-label="texts.rename_label" @keydown="renameKey" @blur="endRename(true)"
          >
          <button v-else-if="may.rename" ref="titleButton" class="agent-task-title" type="button" :title="texts.rename" @click="startRename">
            {{ task.title }}<SvgIcon name="octicon-pencil" class="agent-task-title-pencil"/>
          </button>
          <template v-else>{{ task.title }}</template>
        </h2>
        <span class="agent-task-status" :class="status.color">{{ texts[`status_${status.key}`] }}</span>
      </div>
      <div class="agent-task-actions flex-text-block tw-flex-wrap">
        <button v-if="may.take_over && !working && task.status !== 'needs_you' && task.status !== 'done'" class="ui small basic button" type="button" :class="{loading: busy === 'takeover'}" @click="takeOver">{{ texts.take_over }}</button>
        <button v-if="may.manage && (working || task.status === 'needs_you')" class="ui small basic button" type="button" :class="{loading: busy === 'stop'}" @click="stop"><SvgIcon name="octicon-square-fill"/> {{ texts.stop }}</button>
        <button v-if="may.drive && (task.status === 'stopped' || task.status === 'failed')" class="ui small basic button" type="button" :class="{loading: busy === 'resume'}" @click="resume">{{ texts.resume }}</button>
        <button v-if="may.manage && !task.archived" class="ui small basic button" type="button" :class="{loading: busy === 'archive'}" @click="act('archive', '/archive', {})"><SvgIcon name="octicon-archive"/> {{ texts.archive }}</button>
        <button v-if="may.manage && task.status !== 'done'" class="ui small basic button" type="button" :class="{loading: busy === 'close'}" @click="close"><SvgIcon name="octicon-check"/> {{ texts.close }}</button>
        <button v-if="may.reopen" class="ui small basic button" type="button" :class="{loading: busy === 'reopen'}" @click="reopen"><SvgIcon name="octicon-issue-reopened"/> {{ texts.reopen }}</button>
        <button v-if="may.delete" class="ui small basic button agent-task-delete" type="button" :class="{loading: busy === 'delete'}" @click="remove"><SvgIcon name="octicon-trash"/> {{ texts.delete }}</button>
      </div>
      <div class="agent-task-meta">
        <a v-if="whereBox" class="agent-where" :href="whereBox.link" :data-tooltip-content="whereBox.pipeline || undefined">
          <span class="repo-tile" :class="`repo-c-${whereBox.color}`" aria-hidden="true"><SvgIcon :name="whereBox.icon as SvgName" :size="11"/></span>{{ whereBox.name }}
        </a>
        <span class="tw-font-mono tw-break-anywhere">{{ task.branch ? `${task.branch} ← ` : '' }}{{ task.base_branch }}</span>
        <template v-if="users[task.driver_id]">
          <span aria-hidden="true">·</span>
          <span>{{ format(texts.driving, userName(task.driver_id)) }}</span>
        </template>
        <span class="agent-pill" :title="texts.ai_badge_title">{{ badge }}</span>
      </div>
    </div>

    <div ref="taskBody" class="agent-task-body" :class="{'tw-select-none': resizing}" :style="sideStyle">
      <div id="agent-task-side" class="agent-task-side">
        <AgentTaskArtifacts v-if="state.artifacts?.length" :artifacts="state.artifacts" :all-url="`${artifactsUrl}?task=${task.index}`" :texts="texts"/>
        <AgentTaskEpic v-if="state.epic" :epic="state.epic" :busy="busy === 'epic'" :texts="texts" @pilot="setEpicPilot" @single="makeEpicSingle"/>
        <AgentTaskIssues
          :issues="taskIssues" :lines-stale="Boolean(state.issue_lines_stale)" :can-link="may.link_issues" :busy="busy === 'issues'" :repo-id="repoId"
          :driver-name="userName(task.driver_id)" :no-issue="task.no_issue ?? ''" :texts="texts"
          @link="linkIssue" @unlink="unlinkIssue" @closes="setIssueCloses"
        />
        <AgentTaskGit
          :git="git" :failed="gitFailed" :texts="texts" :task-url="taskUrl" :upstream="upstream"
          :sending="busy === 'upstream'" :opening="busy === 'pull'" :expanded="expanded"
          :home-id="repoId" :home-name="repoName" :task-index="task.index" :drives="may.drive" :busy="busy"
          @send="sendUpstream" @open-pull="openPull" @expand="expanded = !expanded"
          @order="setMergeOrder" @merge-all="mergeAllRepos" @add-repo="addRepo" @remove-repo="removeRepo" @restore-repo="restoreRepo" @ask-fix="askFix"
        />
        <AgentTaskPipelineRuns v-if="state.pipeline_runs" :runs="state.pipeline_runs" :texts="texts"/>
        <AgentTaskContext :turns="contexts" :texts="texts" :task-url="taskUrl" :issues="eventIssues" @show-event="showEvent"/>
        <AgentTaskRepoMCP
          v-if="state.repo_mcp" :mcp="state.repo_mcp" :allowed="task.mcp_allowed ?? ''"
          :drives="may.drive" :busy="busy === 'mcp'" :texts="texts" @allow="setRepoMCP" @revoke="setRepoMCP('')"
        />
      </div>
      <div
        class="agent-task-resize" :class="{active: resizing}" role="separator" tabindex="0" aria-orientation="vertical" aria-controls="agent-task-side"
        :aria-label="texts.side_resize" :aria-valuenow="sideWidth" :aria-valuemin="sideMin" :aria-valuemax="maxSideWidth(bodyWidth)"
        @pointerdown="startResize" @pointermove="moveResize" @pointerup="endResize" @pointercancel="endResize" @lostpointercapture="endResize"
        @keydown="resizeKey" @dblclick="resetSideWidth"
      />
      <div class="agent-task-main">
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
                <summary>{{ workSummary(item) }}<span v-if="item.counts.failed" class="tw-text-red"> · {{ format(texts.work_failed, item.counts.failed) }}</span></summary>
                <div class="agent-steps">
                  <template v-for="step in item.steps" :key="step.key">
                    <div v-if="step.item.type === 'checkpoint'" class="agent-step-line tw-font-mono">
                      {{ format(texts[step.item.adopted ? 'checkpoint_adopted' : 'checkpoint'], shortSha(step.item.sha)) }}
                      <span v-if="checkpointChecks.has(step.item.sha)" class="flex-text-inline" :title="checkpointChecks.get(step.item.sha)!.state">
                        · {{ checkpointChecks.get(step.item.sha)!.label }}
                        <SvgIcon :name="checkpointChecks.get(step.item.sha)!.icon" :class="checkpointChecks.get(step.item.sha)!.color" :size="12"/>
                        <span class="tw-sr-only">{{ checkpointChecks.get(step.item.sha)!.state }}</span>
                      </span>
                    </div>
                    <details v-else class="agent-step" :data-step="step.item.type">
                      <summary class="flex-text-block">
                        <SvgIcon v-if="stepStatus(step)" :name="statusIcons[stepStatus(step)].icon" :class="statusIcons[stepStatus(step)].color" :size="14"/>
                        <span v-if="stepStatus(step)" class="tw-sr-only">{{ texts[`tool_${stepStatus(step)}`] }}</span>
                        <span class="agent-step-label" :title="stepTitle(step)">{{ stepLabel(step) }}</span>
                        <span v-if="stepTag(step)" class="agent-step-tag">{{ stepTag(step) }}</span>
                      </summary>
                      <template v-if="step.item.type === 'thinking' || step.item.type === 'streaming'">
                        <div class="tw-whitespace-pre-wrap">{{ step.item.text }}</div>
                      </template>
                      <template v-else>
                        <div v-if="stepApproval(step)" class="tw-mt-1">
                          <code class="tw-break-anywhere">{{ stepApproval(step)!.summary }}</code> · {{ approvalOutcome(stepApproval(step)!) }}
                        </div>
                        <template v-if="step.item.type === 'tool'">
                          <pre v-if="step.item.input" class="agent-pre">{{ step.item.input }}</pre>
                          <pre v-if="step.item.output" class="agent-pre">{{ step.item.output }}</pre>
                          <a v-if="toolMemoryChangeUrl(step.item)" :href="toolMemoryChangeUrl(step.item)">{{ texts.memory_see_change }}</a>
                          <div v-if="step.item.omitted">{{ format(texts.tool_omitted, step.item.omitted) }}</div>
                        </template>
                      </template>
                    </details>
                    <AgentTaskMemoryCard v-if="step.item.type === 'tool' && step.item.memory" :card="step.item.memory" :repo="repoName" :texts="texts"/>
                  </template>
                </div>
              </details>
              <!-- a memory save shows also while its work is folded -->
              <div v-if="!runOpen(item) && memorySteps(item).length" class="agent-work">
                <AgentTaskMemoryCard v-for="card in memorySteps(item)" :key="card.key" :card="card.memory" :repo="repoName" :texts="texts"/>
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
                </div>
                <div v-if="item.text" class="agent-bubble tw-whitespace-pre-wrap">{{ item.text }}</div>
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
                </div>
                <!-- eslint-disable-next-line vue/no-v-html -- rendered and sanitized by the server as a comment, see agents_tasks.go -->
                <div v-if="item.type === 'agent' && html[item.id]" class="markup agent-reply" v-html="html[item.id]"/>
                <div v-else class="agent-reply tw-whitespace-pre-wrap">{{ item.text }}</div>
              </div>
            </div>

            <div v-else-if="item.type === 'plan'" :id="`agent-${item.key}`" class="agent-plan" :class="{'agent-plan-old': !item.latest, 'agent-found': item.key === foundKey}">
              <div class="agent-msg-who"><strong>{{ texts.plan }}</strong> <span class="tw-text-text-light">{{ format(texts.plan_revision, item.number) }}</span></div>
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
          <div v-if="working" class="agent-working tw-text-text-light"><span class="ui active mini inline loader"/> {{ runningStep ? format(texts.working_on, runningStep) : texts[task.status === 'queued' ? 'queued' : 'working'] }}</div>
        </div>
        <div ref="chatEnd" class="agent-chat-end"/>

        <div ref="composer" class="agent-composer" @focusin="liftComposer" @focusout="dropComposer">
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
          <div v-if="may.drive || may.comment" class="agent-composer-box" @dragover.prevent @drop.prevent="onComposerDrop">
            <div v-if="notice" class="agent-composer-notice flex-text-block" role="alert">
              <span class="tw-flex-1">{{ notice }}</span>
              <button class="ui mini basic icon button" type="button" :aria-label="texts.dismiss" @click="notice = ''"><SvgIcon name="octicon-x"/></button>
            </div>
            <div v-if="uploads.length" class="agent-uploads">
              <span v-for="u in uploads" :key="u.key" class="agent-upload" :class="{'agent-upload-failed': u.state === 'failed'}">
                <SvgIcon :name="u.state === 'uploading' ? 'octicon-sync' : 'octicon-paperclip'" :size="14" :class="{'rotate-clockwise': u.state === 'uploading'}"/>
                <span class="gt-ellipsis">{{ u.name }}</span>
                <button class="agent-upload-remove" type="button" :aria-label="format(texts.attach_remove, u.name)" :disabled="busy === 'send'" @click="removeUpload(u)"><SvgIcon name="octicon-x" :size="12"/></button>
              </span>
            </div>
            <textarea
              ref="composerInput" v-model="draft" rows="1" class="agent-composer-input"
              :placeholder="may.drive ? texts.message_placeholder : texts.comment_placeholder"
              :aria-label="may.drive ? texts.message_placeholder : texts.comment_placeholder"
              :disabled="may.drive && !composerOpen" @keydown="onComposerKey" @input="fitComposer" @paste="onComposerPaste"
            />
            <div v-if="may.drive && composerNote" class="agent-composer-note">{{ composerNote }}</div>
            <div class="agent-composer-controls">
              <template v-if="may.drive">
                <template v-if="attach.enabled">
                  <button class="agent-composer-icon" type="button" :aria-label="texts.attach" :title="texts.attach" :disabled="!composerOpen" @click="fileInput?.click()"><SvgIcon name="octicon-paperclip"/></button>
                  <input ref="fileInput" type="file" multiple hidden :accept="attach.accept" @change="onFilesChosen">
                </template>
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
                <span class="tw-flex-1"/>
                <button v-if="showsStop" class="agent-send" type="button" :class="{loading: busy === 'stop'}" :disabled="Boolean(busy)" :aria-label="texts.stop" :title="texts.stop" @click="stop"><SvgIcon name="octicon-square-fill"/></button>
                <button v-else class="agent-send" type="button" :class="{loading: busy === 'send' || sendAfterUploads}" :disabled="!canSend && !uploading" :aria-label="uploading ? texts.attach_uploading : texts.send" :title="uploading ? texts.attach_uploading : texts.send" @click="requestSend"><SvgIcon name="octicon-arrow-up"/></button>
              </template>
              <template v-else>
                <span class="tw-flex-1 tw-text-text-light tw-text-12">{{ texts.comment_hint }}</span>
                <button class="ui small button" type="button" :class="{loading: busy === 'comment'}" :disabled="!draft.trim()" @click="comment">{{ texts.comment }}</button>
              </template>
            </div>
          </div>
          <p class="agent-composer-foot tw-text-text-light">
            <SvgIcon name="octicon-lock" :size="12"/> {{ texts.visibility }}<template v-if="(may.drive || may.comment) && !touchScreen"> · {{ texts.send_hint }}</template>
            <template v-if="meter"> · <span class="agent-meter" :title="meterTitle">{{ meter }}</span></template>
          </p>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.agent-task-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.agent-task-main,
.agent-task-side { /* a readable column, centred, as the side panel is when it stacks under or over it */
  width: 100%;
  max-width: 820px;
  min-width: 0;
  margin-inline: auto;
}

.agent-task-resize {
  display: none;
}

@media (min-width: 1024px) {
  .agent-task-body {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 16px clamp(300px, var(--agent-side-width, 300px), calc(100% - 420px - 16px)); /* the bounds of side-width.ts */
    align-items: start;
    column-gap: 0; /* the handle is the gutter */
  }

  .agent-task-main { /* beside the side panel the conversation takes the whole middle of the page */
    grid-area: 1 / 1;
    max-width: none;
  }

  .agent-task-side { /* the whole column stays in view, so nothing in it scrolls under the rest */
    grid-area: 1 / 3;
    max-width: none;
    margin-inline: 0;
    position: sticky;
    top: var(--agent-task-pinned-bottom, 12px); /* under the title where it stays on screen */
    max-height: calc(100dvh - var(--agent-task-pinned-bottom, 12px) - var(--page-space-bottom) - var(--agent-page-footer-height, 48px));
    overflow-y: auto;
  }

  .agent-task-resize {
    display: block;
    grid-area: 1 / 2;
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

.agent-found { /* the event a search hit opened the task at */
  border-radius: var(--border-radius-medium);
  background: color-mix(in srgb, var(--color-purple) 12%, transparent);
  box-shadow: 0 0 0 1px color-mix(in srgb, var(--color-purple) 45%, transparent), 0 0 0 7px color-mix(in srgb, var(--color-purple) 12%, transparent);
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
.agent-note > summary,
.agent-step > summary {
  cursor: pointer;
}

.agent-steps {
  display: flex;
  flex-direction: column;
  gap: 2px;
  margin: 4px 0 4px 4px;
  padding-left: 12px;
  border-left: 2px solid var(--color-secondary);
}

.agent-step > summary {
  list-style: none;
}

.agent-step > summary::-webkit-details-marker {
  display: none;
}

.agent-step-label {
  min-width: 0;
  overflow-wrap: anywhere;
}

.agent-step-tag {
  padding: 0 6px;
  border: 1px solid var(--color-secondary);
  border-radius: 999px;
  font-size: 11px;
  white-space: nowrap;
}

.agent-step-line {
  font-size: 12px;
}

.agent-pre {
  max-height: 320px;
  margin: 8px 0 0;
  padding: 8px;
  overflow: auto;
  border-radius: var(--border-radius);
  background: var(--color-console-bg);
  color: var(--color-console-fg);
  white-space: pre-wrap;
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

/* the composer floats over the conversation at the bottom of the window, as in every AI chat */
.agent-composer {
  position: sticky;
  bottom: 0;
  z-index: 5;
  margin-top: 16px;
  padding: 16px 0 8px;
  background: linear-gradient(to bottom, transparent, var(--color-body) 16px);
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
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 12px 14px 10px;
  border: 1px solid var(--color-secondary);
  border-radius: 16px;
  background: var(--color-box-body);
  box-shadow: 0 4px 16px var(--color-shadow);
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
  .agent-work > summary,
  .agent-step > summary {
    padding-block: 6px;
  }

  .agent-pick {
    height: 32px;
  }
}
</style>
