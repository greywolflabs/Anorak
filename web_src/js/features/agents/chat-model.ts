// A task's conversation as the chat shows it, built from its durable events (docs/anorak/agents.md, "Events") and the
// live deltas that stream text until the durable event that follows replaces them.

export type AgentEvent = {
  seq?: number,
  id?: string,
  kind: string,
  time: string,
  attempt?: string,
  turn?: string,
  actor: {type: string, user_id?: number},
  stream?: string,
  offset?: number,
  after?: number,
  data?: any,
};

export type AttachmentRef = {id: string, name: string, size: number};
// a turn's agent: the copy its turn.started or review.requested names it by; a turn from before agents, or a pipeline
// node's, names only its model
export type TurnAgent = {id?: number, name?: string, engine: string, model?: string, effort?: string, server?: string}; // server: the model server it ran on
export type ReviewFinding = {severity: string, file?: string, line?: number, text: string};

// PermissionCard is what an ask_permission card shows (docs/anorak/agents.md, "The `ask_permission` card").
export type PermissionCard = {
  group: string, group_name: string, sentence: string, known?: boolean, undo: string, touches?: string[], reason: string,
  request: {method: string, path: string, body?: unknown, body_cut?: boolean},
};

// PlanStep is one step of a plan that is to be an epic: its issue's title and what it does
export type PlanStep = {title: string, text?: string};

// MemoryCard is which note a memory save went to, as its card says: the repo's shared note, which an x.memory.shared
// event names the call of, or the person's own note of the repo
export type MemoryCard = {note: 'repo' | 'mine', added: string[], removed: string[], commit: string};

// SubAgentCall is what the call that starts a sub-agent says of it, and what its result claims (docs/anorak/agents.md, "Sub-agents")
export type SubAgentCall = {
  name: string, type: string, engine: string, // name: empty when the turn's size limit left it out
  asked: string, askedState: 'given' | 'not_given' | 'omitted',
  steps: number, durationMs: number, // the engine's own report, 0 when it gave none
  launched: boolean, // its result was only its launch in the background, on an engine that doesn't say when it ends
};

export type ChatItem =
  {type: 'user', key: string, time: string, id: string, userId: number, text: string, mode: string, attachments: AttachmentRef[]} |
  {type: 'comment', key: string, time: string, id: string, userId: number, text: string} |
  {type: 'agent', key: string, time: string, id: string, text: string, agent?: TurnAgent, reviewer?: TurnAgent} |
  {type: 'thinking', key: string, time: string, text: string} |
  {type: 'tool', key: string, time: string, end: string, callId: string, tool: string, title: string, input: string, status: string, output: string, omitted: number, memory?: MemoryCard,
    turn: string, under?: string, sub?: SubAgentCall, over?: boolean} | // under: the key of the sub-agent's call it was made under; over: its turn or attempt ended without its result
  {type: 'plan', key: string, id: string, revisionId: string, number: number, text: string, steps: PlanStep[], latest: boolean, approvedBy: number, approvedAt: string, branch: string} |
  {type: 'approval', key: string, time: string, end: string, requestId: string, callId: string, tool: string, summary: string, options: string[], state: 'pending' | 'answered' | 'voided', decision: string, reason: string, permission: PermissionCard | null, edit: string, turn: string, under?: string} |
  {type: 'checkpoint', key: string, time: string, sha: string, branch: string, adopted: boolean} |
  {type: 'review', key: string, time: string, reviewer?: TurnAgent, verdict: string, summary: string, findings: ReviewFinding[]} |
  {type: 'system', key: string, time: string, kind: string, userId: number, data: any} |
  {type: 'artifact', key: string, time: string, docId: number, revisionId: number, number: number, path: string, title: string, mediaType: string, size: number, latest: boolean, gone: boolean, deletedBy: number} |
  {type: 'pipeline_draft', key: string, time: string, repo: string, branch: string, head: string, files: string[], note: string, latest: boolean} |
  {type: 'fleet_draft', key: string, time: string, branch: string, head: string, files: {path: string, op: string}[], counts: string[], note: string, latest: boolean} |
  {type: 'app', key: string, time: string, run: string, ports: number[], source: string, ended: '' | 'stopped' | 'crashed'} |
  {type: 'streaming', key: string, kind: 'message' | 'thinking', text: string, agent?: TurnAgent, reviewer?: TurnAgent};
type ToolItem = Extract<ChatItem, {type: 'tool'}>;
type ApprovalItem = Extract<ChatItem, {type: 'approval'}>;
export type ArtifactItem = Extract<ChatItem, {type: 'artifact'}>;
export type PipelineDraftItem = Extract<ChatItem, {type: 'pipeline_draft'}>;
export type FleetDraftItem = Extract<ChatItem, {type: 'fleet_draft'}>;
export type AppItem = Extract<ChatItem, {type: 'app'}>;

// the kinds of docs/anorak/agents.md that show as a line of their own; bookkeeping and context.loaded (#85) show none
const systemKinds = new Set(['turn.failed', 'lease.lost', 'workspace.saved', 'task.stopped', 'task.resumed', 'task.takeover', 'task.closed', 'task.reopened', 'pr.opened', 'task.settings', 'memory.reviewed', 'review.requested', 'review.skipped', 'review.fixes', 'review.disputed', 'review.stalled', 'upstream.sent', 'ci_pull.merged', 'history.summarized',
  'repo.added', 'repo.removed', 'merge.ordered', 'repo_pr.opened', 'repo_pr.merged', 'merge_all.started', 'merge_all.stopped', 'merge_all.finished', 'pull.fix_landed', 'pull.fix_held', 'publish.ended']);
// what ends every attempt's live text: the lease ended, or a new attempt began
const endsAllDeltas = new Set(['turn.failed', 'lease.lost', 'task.stopped', 'task.takeover', 'task.closed', 'attempt.started']);

// what ends the running turn or attempt, as EndsLease in modules/anorak/agent/status.go
const endsLease = new Set(['turn.completed', 'turn.failed', 'lease.lost', 'task.stopped', 'task.takeover', 'task.closed']);

// isOmitted tells the marker left in place of a text the turn's size limit dropped, as IsOmitted in modules/anorak/agent/redact.go
export const isOmitted = (text: string) => text.startsWith('[anorak: omitted ');

// the runner's memory tool, as either engine names it
export const isMemoryTool = (tool: unknown) => typeof tool === 'string' && /^(mcp__anorak__)?memory$/.test(tool);

// the runner's suggest_replies, as either engine names it
const isSuggestReplies = (tool: unknown) => typeof tool === 'string' && /^(mcp__anorak__)?suggest_replies$/.test(tool);

// callKey names a call inside its turn, since an engine may use a call_id again in another
const callKey = (turn: string, callId: string | undefined) => (callId ? `${turn}\n${callId}` : '');

type DeltaText = {kind: string, stream: string, callId: string, text: string, offset: number};

export class ChatModel {
  events: AgentEvent[] = []; // durable, in seq order, each once
  private deltas = new Map<string, DeltaText>(); // by stream, kind and call
  private built: ChatItem[] = []; // the durable events' items, rebuilt only when events come
  private builtFor = 0;
  private attemptTools = new Map<string, ToolItem>(); // the built items' calls, by attempt and call_id
  private latest: {agent?: TurnAgent, reviewer?: TurnAgent} = {}; // the latest turn's, which live text is of

  get head(): number {
    return this.events.length ? this.events.at(-1)!.seq! : 0;
  }

  // addEvents takes durable events in seq order, each above the head once; it reports whether any was new
  addEvents(events: AgentEvent[]): boolean {
    let added = false;
    for (const e of events) {
      if (!e.seq || e.seq <= this.head) continue;
      this.events.push(e);
      this.dropDeltas(e);
      added = true;
    }
    return added;
  }

  // addDelta streams a live text, dropping one older than the durable events there are, or one already seen
  addDelta(e: AgentEvent): boolean {
    if ((e.after ?? 0) < this.head || !e.stream) return false;
    const kind = e.kind.slice('delta.'.length);
    const callId = e.data?.call_id ?? '';
    const key = `${e.stream}\n${kind}\n${callId}`;
    const d = this.deltas.get(key);
    if (d && (e.offset ?? 0) <= d.offset) return false;
    this.deltas.set(key, {kind, stream: e.stream, callId, text: (d?.text ?? '') + (e.data?.text ?? ''), offset: e.offset ?? 0});
    return true;
  }

  // dropDeltas forgets the live text a durable event replaces: an attempt's message or thinking, a call's output, all
  // of an attempt's once its turn completes, and everyone's once a lease ends
  private dropDeltas(e: AgentEvent) {
    if (endsAllDeltas.has(e.kind)) {
      this.deltas.clear();
      return;
    }
    for (const [key, d] of this.deltas) {
      if (!key.startsWith(`${e.attempt}\n`)) continue;
      if (e.kind === 'turn.completed' ||
        (e.kind === 'message.agent' && d.kind === 'message') ||
        (e.kind === 'agent.thinking' && d.kind === 'thinking') ||
        (e.kind === 'tool.result' && d.kind === 'tool_output' && d.callId === e.data?.call_id)) {
        this.deltas.delete(key);
      }
    }
  }

  items(): ChatItem[] {
    if (this.builtFor !== this.events.length) {
      this.built = this.build();
      this.builtFor = this.events.length;
    }
    const outputs = new Map<ChatItem, string>();
    const streaming: ChatItem[] = [];
    for (const [key, d] of this.deltas) {
      const tool = d.kind === 'tool_output' ? this.attemptTools.get(callKey(d.stream, d.callId)) : undefined;
      if (tool) outputs.set(tool, d.text);
      else if (d.kind === 'message' || d.kind === 'thinking') streaming.push({type: 'streaming', key: `d${key}`, kind: d.kind, text: d.text, ...this.latest});
    }
    const items = outputs.size ? this.built.map((i) => (i.type === 'tool' && !i.status && outputs.has(i) ? {...i, output: outputs.get(i)!} : i)) : [...this.built];
    items.push(...streaming);
    return items;
  }

  private build(): ChatItem[] {
    const items: ChatItem[] = [];
    this.attemptTools.clear();
    const tools = new Map<string, ToolItem>();
    const turnTools = new Map<string, ToolItem>(); // by turn and call_id
    const subs = new Map<string, ToolItem>(); // the calls that started a sub-agent, by turn and call_id
    const open = new Set<ToolItem>(); // the sub-agents' calls and steps without a result
    let over = false; // no turn runs, so what a sub-agent's call or step waits for doesn't come
    const plans = new Map<string, Extract<ChatItem, {type: 'plan'}>>();
    const approvals = new Map<string, ApprovalItem>();
    let latestPlan: Extract<ChatItem, {type: 'plan'}> | undefined;
    const reviewers = new Map<string, TurnAgent>(); // review turns, by turn
    const agents = new Map<string, TurnAgent>(); // every turn's, by turn
    const ownTurns = new Set<string>(); // the task's own plan and build turns, which move to the next agent when their server stops answering
    const serverFailures = new Map<string, ChatItem>(); // each turn's failure on its model server, by turn
    this.latest = {};
    const requestedEfforts = new Map<string, string>();
    const linked = new Map<number, boolean>(); // each linked issue's closes
    const artifacts = new Map<number, ArtifactItem[]>(); // each artifact's publishes, by doc
    const drafts = new Map<string, PipelineDraftItem>(); // each pipeline repository's latest draft card
    const apps = new Map<string, AppItem>(); // each app run's card, by run
    let fleetDraft: FleetDraftItem | undefined; // the task's latest fleet draft card
    let summarized: any; // the latest history.summarized's data
    const sharedLines = new Map<string, Extract<ChatItem, {type: 'system'}>>(); // x.memory.shared lines, by the call they name
    const reviewedLines = new Map<string, Extract<ChatItem, {type: 'system'}>>(); // memory.reviewed lines, by event
    for (const e of this.events) {
      const key = `e${e.seq}`, d = e.data ?? {}, userId = e.actor.user_id ?? 0, turn = e.turn ?? '';
      if (e.kind === 'attempt.started' || e.kind === 'turn.started') over = false;
      if (endsLease.has(e.kind)) {
        over = true;
        for (const tool of open) {
          if (!tool.over) Object.assign(tool, {over, end: e.time}); // still open, for a result that comes late
        }
      }
      switch (e.kind) {
        case 'turn.started':
          if (e.turn && d.identity?.effort_requested) requestedEfforts.set(e.turn, d.identity.effort_requested);
          if (e.turn && d.identity) agents.set(e.turn, turnAgent(d.identity));
          if (e.turn && (d.mode === 'plan' || d.mode === 'build') && !d.fix) ownTurns.add(e.turn);
          if (d.identity?.fallback) {
            const failed = serverFailures.get(d.identity.fallback.from_turn ?? '');
            if (failed) items.splice(items.indexOf(failed), 1); // the move's banner tells it
            items.push({type: 'system', key, time: e.time, kind: 'turn.fallback', userId, data: {...d.identity.fallback, to: agents.get(e.turn ?? '')}});
          }
          if (e.turn && d.mode === 'review' && !reviewers.has(e.turn)) reviewers.set(e.turn, agents.get(e.turn) ?? {engine: ''}); // a resumed review has no request of its own
          this.latest = {agent: agents.get(e.turn ?? ''), reviewer: reviewers.get(e.turn ?? '')};
          break;
        case 'turn.completed': {
          const revised = plans.get(d.plan_revision ?? '');
          if (revised && d.steps?.length) revised.steps = d.steps; // set_steps came after the revision went out
          const requested = requestedEfforts.get(e.turn ?? '');
          const reported = d.claims?.effort_reported;
          if (requested && reported && requested !== reported) {
            items.push({type: 'system', key, time: e.time, kind: 'effort_changed', userId, data: {requested, reported}});
          }
          break;
        }
        case 'task.created':
          items.push({type: 'user', key, time: e.time, id: e.id ?? '', userId, text: d.text ?? '', mode: d.mode ?? 'plan', attachments: d.attachments ?? []});
          if (d.allow_all) items.push({type: 'system', key: `${key}a`, time: e.time, kind: 'allow_all', userId, data: d});
          for (const l of d.issues ?? []) linked.set(l.issue_id, Boolean(l.closes));
          break;
        case 'issue.linked': { // the page empties the data of a link to an issue the reader can't read
          if (!d.issue_id) break;
          const closes = Boolean(d.closes), was = linked.get(d.issue_id);
          linked.set(d.issue_id, closes);
          const change = was === undefined || was === closes ? 'linked' : closes ? 'closes_on' : 'closes_off';
          if (e.actor.type === 'system') break; // an epic's own, which its epic.created line tells
          items.push({type: 'system', key, time: e.time, kind: e.kind, userId, data: {...d, change}});
          break;
        }
        case 'issue.created':
          if (!d.issue_id) break;
          linked.set(d.issue_id, Boolean(d.closes));
          items.push({type: 'system', key, time: e.time, kind: e.kind, userId, data: d});
          break;
        case 'epic.created':
        case 'epic.unmade':
        case 'autopilot.stopped':
          if (!d.epic) break;
          items.push({type: 'system', key, time: e.time, kind: e.kind, userId, data: d});
          break;
        case 'issue.unlinked':
          if (!d.issue_id) break;
          linked.delete(d.issue_id);
          items.push({type: 'system', key, time: e.time, kind: e.kind, userId, data: d});
          break;
        case 'message.user':
          items.push({type: 'user', key, time: e.time, id: e.id ?? '', userId, text: d.text ?? '', mode: d.mode ?? '', attachments: d.attachments ?? []});
          break;
        case 'comment':
          items.push({type: 'comment', key, time: e.time, id: e.id ?? '', userId, text: d.text ?? ''});
          break;
        case 'message.agent':
          items.push({type: 'agent', key, time: e.time, id: e.id ?? '', text: d.text ?? '', agent: agents.get(e.turn ?? ''), reviewer: reviewers.get(e.turn ?? '')});
          break;
        case 'review.completed':
          items.push({type: 'review', key, time: e.time, reviewer: reviewers.get(e.turn ?? ''), verdict: d.verdict ?? '', summary: d.summary ?? '', findings: d.findings ?? []});
          break;
        case 'agent.thinking':
          items.push({type: 'thinking', key, time: e.time, text: d.text ?? ''});
          break;
        case 'tool.call': {
          if (isSuggestReplies(d.tool)) break; // its replies show by the composer, not as a tool
          const tool: ToolItem = {type: 'tool', key, time: e.time, end: '', callId: d.call_id ?? '', tool: d.tool ?? '', title: d.title ?? '',
            input: d.input === undefined ? '' : JSON.stringify(d.input, null, 2), status: '', output: '', omitted: 0, turn, under: subs.get(callKey(turn, d.parent))?.key};
          if (d.sub_agent && tool.callId && !subs.has(callKey(turn, tool.callId))) { // a call_id used again in a turn is only a step, as in the server's list
            tool.sub = subAgentCall(d, agents.get(turn)?.engine ?? '');
            subs.set(callKey(turn, tool.callId), tool);
          }
          if (tool.sub || tool.under) {
            if (over) Object.assign(tool, {over, end: e.time});
            open.add(tool);
          }
          tools.set(tool.callId, tool);
          turnTools.set(callKey(turn, tool.callId), tool);
          this.attemptTools.set(callKey(e.attempt ?? '', tool.callId), tool);
          items.push(tool);
          break;
        }
        case 'tool.result': {
          // as the server's list: it ends the turn's sub-agent with its call_id, and answers the open step with it under the
          // sub-agent that started first, nearly always the same call
          const sub = subs.get(callKey(turn, d.call_id)), starter = (t: ToolItem) => Number(t.under!.slice(1));
          const [step] = open.values().filter((t) => t.under && t.turn === turn && t.callId === d.call_id).toArray().sort((a, b) => starter(a) - starter(b));
          const ended = new Set([sub && !sub.status ? sub : undefined, step].filter((t) => t !== undefined));
          const own = turnTools.get(callKey(turn, d.call_id));
          if (!ended.size && own) ended.add(own);
          for (const tool of ended) {
            Object.assign(tool, {end: e.time, status: d.status ?? '', output: d.output ?? '', omitted: d.omitted_bytes ?? 0, ...(tool.over && {over: false})});
            open.delete(tool);
            if (tool === sub && d.sub_agent) Object.assign(sub.sub!, {steps: d.sub_agent.steps ?? 0, durationMs: d.sub_agent.duration_ms ?? 0, launched: d.sub_agent.launched_only === true});
          }
          break;
        }
        case 'plan.revised': {
          const plan = {type: 'plan' as const, key, id: e.id ?? '', revisionId: d.revision_id ?? '', number: d.number ?? 0,
            text: d.text ?? '', steps: d.steps ?? [], latest: false, approvedBy: 0, approvedAt: '', branch: ''};
          if (e.actor.type === 'agent') dropRepeat(items, plan.text);
          plans.set(plan.revisionId, plan);
          latestPlan = plan;
          items.push(plan);
          break;
        }
        case 'plan.approved': {
          const plan = plans.get(d.revision_id);
          if (plan) Object.assign(plan, {approvedBy: userId, approvedAt: e.time, branch: d.branch ?? ''});
          break;
        }
        case 'approval.requested': {
          const approval = {type: 'approval' as const, key, time: e.time, end: '', requestId: d.request_id ?? '', callId: d.call_id ?? '', tool: d.tool ?? '', summary: d.summary ?? '',
            options: d.options ?? [], state: 'pending' as const, decision: '', reason: '', permission: d.permission ?? null, edit: d.edit ?? '', turn, under: subs.get(callKey(turn, d.parent))?.key};
          approvals.set(approval.requestId, approval);
          items.push(approval);
          break;
        }
        case 'approval.answered':
          Object.assign(approvals.get(d.request_id) ?? {}, {state: 'answered', decision: d.decision ?? '', end: e.time});
          break;
        case 'approval.voided': { // a runner's withdrawal can follow the driver's answer, which stays
          const a = approvals.get(d.request_id);
          if (a && a.state !== 'answered') Object.assign(a, {state: 'voided', reason: d.reason ?? '', end: e.time});
          break;
        }
        case 'artifact.published': { // the page marks those of an artifact deleted since gone
          const a: ArtifactItem = {type: 'artifact', key, time: e.time, docId: d.doc_id ?? 0, revisionId: d.revision_id ?? 0, number: d.number ?? 0, path: d.path ?? '',
            title: d.title ?? '', mediaType: d.media_type ?? '', size: d.size ?? 0, latest: false, gone: Boolean(d.gone), deletedBy: 0};
          artifacts.set(a.docId, [...artifacts.get(a.docId) ?? [], a]);
          items.push(a);
          break;
        }
        case 'pipeline_draft.ready': { // a later card of the same pipeline repository's draft takes over its buttons
          const p: PipelineDraftItem = {type: 'pipeline_draft', key, time: e.time, repo: d.repo ?? '', branch: d.branch ?? '', head: d.head ?? '', files: d.files ?? [], note: d.note ?? '', latest: false};
          drafts.set(p.repo, p);
          items.push(p);
          break;
        }
        case 'fleet_draft.ready': { // a later card of the task's fleet draft takes over its buttons
          fleetDraft = {type: 'fleet_draft', key, time: e.time, branch: d.branch ?? '', head: d.head ?? '', files: d.files ?? [], counts: d.counts ?? [], note: d.note ?? '', latest: false};
          items.push(fleetDraft);
          break;
        }
        case 'x.preview.started': { // the card, where the other preview kinds stay lines
          const a: AppItem = {type: 'app', key, time: e.time, run: d.run ?? '', ports: d.ports ?? [], source: d.source ?? '', ended: ''};
          apps.set(a.run, a);
          items.push(a);
          break;
        }
        case 'x.preview.ports': // none for the moment (a dev server restarting) is the Preview tab's to say
          if (d.ports?.length) items.push({type: 'system', key, time: e.time, kind: e.kind, userId, data: d});
          break;
        case 'x.preview.stopped':
        case 'x.preview.crashed': {
          const a = apps.get(d.run);
          if (a) a.ended = e.kind === 'x.preview.crashed' ? 'crashed' : 'stopped';
          items.push({type: 'system', key, time: e.time, kind: e.kind, userId, data: d});
          break;
        }
        case 'artifact.deleted':
          for (const a of artifacts.get(d.doc_id) ?? []) Object.assign(a, {gone: true, deletedBy: userId});
          break;
        case 'history.summarized': // folds is whether it took in the previous summary, which a new one does from its start
          items.push({type: 'system', key, time: e.time, kind: e.kind, userId, data: {...d, folds: Boolean(summarized) && (d.from_seq ?? 0) <= summarized.to_seq}});
          summarized = d;
          break;
        case 'checkpoint':
          items.push({type: 'checkpoint', key, time: e.time, sha: d.sha ?? '', branch: d.branch ?? '', adopted: Boolean(d.adopted)});
          break;
        case 'memory.reviewed':
        case 'x.memory.shared': { // a shared note's change joins the card of its call, or the review's line, wherever it lands
          const line = {type: 'system' as const, key, time: e.time, kind: e.kind, userId, data: d};
          if (e.kind === 'memory.reviewed') reviewedLines.set(e.id ?? '', line);
          else if (d.call) sharedLines.set(d.call, line);
          items.push(line);
          break;
        }
        default:
          if (e.kind === 'review.requested' && e.turn) reviewers.set(e.turn, d.reviewer ?? {engine: ''});
          if ((e.kind === 'task.settings' || e.kind === 'task.resumed') && e.actor.type === 'system') break; // a turn moving to the next agent, which its turn.started's line tells
          if (e.kind === 'turn.failed' && d.reason === 'model_server_unreachable' && e.turn && agents.get(e.turn)?.server) {
            const item: ChatItem = {type: 'system', key, time: e.time, kind: e.kind, userId, data: {...d, server: agents.get(e.turn)!.server, none_left: ownTurns.has(e.turn)}};
            serverFailures.set(e.turn, item);
            items.push(item);
            break;
          }
          if (e.kind === 'x.project.adding') break; // says only that an Add began
          if (systemKinds.has(e.kind) || e.kind.startsWith('x.') || (e.kind === 'task.renamed' && e.actor.type === 'user')) { // an automatic title stays silent
            items.push({type: 'system', key, time: e.time, kind: e.kind, userId, data: e.kind === 'turn.failed' ? {...d, turn: e.turn} : d});
          }
          if (e.kind === 'task.takeover' && d.allow_all) items.push({type: 'system', key: `${key}a`, time: e.time, kind: 'allow_all', userId, data: d});
      }
    }
    for (const [call, line] of sharedLines) {
      const card: MemoryCard = {note: 'repo', added: line.data.added ?? [], removed: line.data.removed ?? [], commit: line.data.commit ?? ''};
      const tool = tools.get(call), reviewed = reviewedLines.get(call);
      if (tool) tool.memory = card;
      else if (reviewed) reviewed.data = {...reviewed.data, shared: card};
      else continue; // its own line, as a call the chat doesn't show
      items.splice(items.indexOf(line), 1);
    }
    for (const tool of tools.values()) { // a save to the person's own note, which only a host that knows shared notes makes
      if (tool.memory || !isMemoryTool(tool.tool) || tool.status !== 'ok') continue;
      let input: any;
      try {
        input = JSON.parse(tool.input);
      } catch {
        continue;
      }
      if (input?.note !== 'mine' || !['add', 'replace', 'remove'].includes(input.action)) continue;
      tool.memory = {note: 'mine', added: input.action !== 'remove' && input.content ? [input.content] : [], removed: input.action === 'remove' && input.old_text ? [input.old_text] : [], commit: ''};
    }
    if (latestPlan) latestPlan.latest = true;
    for (const list of artifacts.values()) list.at(-1)!.latest = true;
    for (const p of drafts.values()) p.latest = true;
    if (fleetDraft) fleetDraft.latest = true;
    return items;
  }
}

function subAgentCall(d: any, engine: string): SubAgentCall {
  const name = d.sub_agent.name ?? '', asked = d.input?.prompt;
  return {name: isOmitted(name) ? '' : name, type: d.sub_agent.type ?? '', engine, steps: 0, durationMs: 0, launched: false,
    ...(typeof asked === 'string' ? isOmitted(asked) ? {asked: '', askedState: 'omitted'} : {asked, askedState: 'given'} : {asked: '', askedState: 'not_given'})};
}

function turnAgent(identity: any): TurnAgent {
  const a = identity.agent;
  const server = identity.model_server ? {server: identity.model_server} : {};
  if (a?.name) return {id: a.id ?? 0, name: a.name, engine: a.engine ?? '', model: a.model ?? '', effort: a.effort ?? '', ...server};
  return {engine: identity.engine ?? '', model: identity.model_requested ?? '', effort: identity.effort_requested ?? '', ...server};
}

// agentName names a message's agent by its copy, "<name> (deleted)" once the task says it's gone; a turn without a copy by
// its model
// failedLine says in words why a turn failed, from the page's texts, for the reasons that have words; empty for the rest.
export function failedLine(texts: Record<string, string>, d: {reason?: string, blocker?: string, detail?: string}): string {
  if (d.reason === 'engine_failed' && d.detail) return texts.failed_engine_detail.replace('%[1]s', () => d.detail!);
  const line = texts[`failed_${d.reason}`];
  if (!line || d.reason !== 'workspace_blocked') return line ?? '';
  return line.replace('%[1]s', () => texts[`blocked_${d.blocker}`] ?? texts.blocked_unknown);
}

export function agentName(a: TurnAgent, deleted: ReadonlySet<number>, deletedText: string, modelName: (a: TurnAgent) => string): string {
  if (!a.name) return modelName(a);
  return a.id && deleted.has(a.id) ? deletedText.replace('%[1]s', () => a.name!) : a.name;
}

// WorkStep is a step of a run; steps, only on the call that started a sub-agent, are the ones made under it; askedBy, on
// a step with an approval a sub-agent asked for, is that sub-agent's
export type WorkStep = {key: string, item: ChatItem, approval?: ApprovalItem, steps?: WorkStep[], askedBy?: WorkStep};
export type WorkCounts = {read: number, edit: number, command: number, other: number, checkpoint: number, sub_agent: number, failed: number};
export type WorkRun = {type: 'work', key: string, steps: WorkStep[], start: string, end: string, counts: WorkCounts};
export type ChatRow = ChatItem | WorkRun;

// allSteps lists steps and, after each sub-agent's, the ones made under it
export const allSteps = (steps: WorkStep[]): WorkStep[] => steps.flatMap((s) => (s.steps ? [s, ...allSteps(s.steps)] : [s]));

// runOfStep is the row that shows the item with key: itself, or the work run it is a step of; -1 when none does
export const runOfStep = (rows: ChatRow[], key: string) => rows.findIndex((r) => r.key === key || (r.type === 'work' && allSteps(r.steps).some((s) => s.key === key)));

// stepCount is how many calls were made under a sub-agent, also by those it started, else the engine's count when it
// sent none of them, as the Agents card counts
export const stepCount = (step: WorkStep): number => allSteps(step.steps ?? []).filter((s) => s.item.type === 'tool').length || (step.item.type === 'tool' && step.item.sub?.steps) || 0;

// memorySteps are the memory saves among steps, with the note each went to
export const memorySteps = (steps: WorkStep[]) => allSteps(steps).flatMap((s) => (s.item.type === 'tool' && s.item.memory ? [{key: s.key, memory: s.item.memory}] : []));

const byKey = (a: WorkStep, b: WorkStep) => Number(a.key.slice(1)) - Number(b.key.slice(1)); // tool calls', in journal order
// latestStep is the newest call made under a sub-agent that the Agents card names too: no memory call, none without its title
export const latestStep = (step: WorkStep): WorkStep | undefined => allSteps(step.steps ?? []).filter((s) => s.item.type === 'tool' && !isMemoryTool(s.item.tool) && s.item.title.trim() && !isOmitted(s.item.title)).sort(byKey).at(-1);

const isRunning = (s: WorkStep) => s.item.type === 'tool' && !s.item.status && !s.item.over;
export const runningSubAgents = (rows: ChatRow[]): WorkStep[] => rows.flatMap((r) => (r.type === 'work' ? allSteps(r.steps).filter((s) => s.steps && isRunning(s)) : []));

// runningCall is the newest call still running: of the last run, or under a sub-agent that runs beside later work
export function runningCall(rows: ChatRow[]): WorkStep | undefined {
  const last = rows.at(-1);
  const steps = [...(last?.type === 'work' ? last.steps : []), ...runningSubAgents(rows).flatMap((s) => [s, ...s.steps!])].filter(isRunning);
  return steps.sort(byKey).at(-1);
}

// the agent's work, which folds between the replies: thinking, tool calls, approvals already answered and checkpoints
function isWork(i: ChatItem): boolean {
  return i.type === 'thinking' || i.type === 'tool' || i.type === 'checkpoint' ||
    (i.type === 'streaming' && i.kind === 'thinking') || (i.type === 'approval' && i.state !== 'pending');
}

// approvalCalls pairs each approval with the call it asks about, in its turn: of the calls with its call_id, those made
// under the sub-agent it names, else all; the last before it, else the first after it, as an engine can ask before its
// call shows
export function approvalCalls(items: ChatItem[]): Map<ApprovalItem, ToolItem> {
  const calls = new Map<string, {tool: ToolItem, at: number}[]>(); // by turn and call_id
  for (const [at, tool] of items.entries()) {
    if (tool.type !== 'tool' || !tool.callId) continue;
    const key = callKey(tool.turn, tool.callId);
    calls.set(key, [...calls.get(key) ?? [], {tool, at}]);
  }
  const paired = new Map<ApprovalItem, ToolItem>();
  for (const [at, i] of items.entries()) {
    if (i.type !== 'approval') continue;
    const all = calls.get(callKey(i.turn, i.callId)) ?? [], named = all.filter((c) => i.under && c.tool.under === i.under);
    const own = named.length ? named : all, call = own.findLast((c) => c.at < at) ?? own[0];
    if (call) paired.set(i, call.tool);
  }
  return paired;
}

// askedBy is the key of the call that started the sub-agent an approval was asked for: the one the approval names, else
// the one its call was made under; none for the main agent's, or a sub-agent the page doesn't have
export const askedBy = (a: ApprovalItem, paired: ReadonlyMap<ApprovalItem, ToolItem>): string | undefined => a.under ?? paired.get(a)?.under;

// chatRows folds each run of work into one row, keyed after the row before it so it keeps its key as it grows; an
// answered approval shows on its tool call, whichever came first; an artifact published, a pipeline draft made ready,
// or an app started during a run shows after it. A sub-agent's steps go under its call, wherever that is, and neither start
// nor end a run
export function chatRows(items: ChatItem[]): ChatRow[] {
  const paired = approvalCalls(items);
  const decided = new Map<ToolItem, ApprovalItem>();
  for (const [a, tool] of paired) {
    if (a.state !== 'pending') decided.set(tool, a); // in journal order, so a call asked about again keeps the latest
  }
  const answered = new Set(decided.values());
  const subAgents = new Map<string, WorkStep>(); // by key
  const rows: ChatRow[] = [];
  let run: WorkRun | undefined;
  let before = '';
  let published: (ArtifactItem | PipelineDraftItem | FleetDraftItem | AppItem)[] = [];
  for (const item of items) {
    if (run && (item.type === 'artifact' || item.type === 'pipeline_draft' || item.type === 'fleet_draft' || item.type === 'app')) {
      published.push(item);
      continue;
    }
    if (!isWork(item)) {
      run = undefined;
      rows.push(...published, item);
      published = [];
      before = item.key;
      continue;
    }
    if (item.type === 'approval' && answered.has(item)) continue;
    const step: WorkStep = {key: item.key, item, approval: item.type === 'tool' ? decided.get(item) : undefined};
    const approval = item.type === 'approval' ? item : step.approval, asker = approval && askedBy(approval, paired);
    if (asker) step.askedBy = subAgents.get(asker);
    if (item.type === 'tool' && item.sub) {
      step.steps = [];
      subAgents.set(item.key, step);
    }
    const starter = (item.type === 'tool' || item.type === 'approval') && item.under ? subAgents.get(item.under) : undefined;
    if (starter) {
      starter.steps!.push(step);
      continue;
    }
    if (!run) {
      run = {type: 'work', key: `w${before}`, steps: [], start: '', end: '', counts: {read: 0, edit: 0, command: 0, other: 0, checkpoint: 0, sub_agent: 0, failed: 0}};
      rows.push(run);
    }
    run.steps.push(step);
  }
  rows.push(...published);
  for (const row of rows) {
    if (row.type === 'work') sumUp(row);
  }
  return rows;
}

// firstShownRow is the row the chat starts at: the start of the shown-th last turn the page opened with, or of an
// earlier one holding a pending approval or a plan waiting to be approved; later turns always show
export function firstShownRow(rows: ChatRow[], loadedHead: number, shown: number): number {
  const starts = turnStarts(rows, loadedHead);
  if (starts.length <= shown) return 0;
  const first = starts.at(-shown)!;
  const waiting = rows.findIndex((r) => (r.type === 'approval' && r.state === 'pending') || (r.type === 'plan' && r.latest && !r.approvedBy));
  return waiting !== -1 && waiting < first ? starts.findLast((i) => i <= waiting) ?? 0 : first;
}

// turnsShown is how many of those turns show, at least shown, so that once a waiting item is answered they stay, and
// the next batch starts before them
export function turnsShown(rows: ChatRow[], loadedHead: number, shown: number): number {
  const first = firstShownRow(rows, loadedHead, shown);
  return Math.max(shown, turnStarts(rows, loadedHead).filter((i) => i >= first).length);
}

function turnStarts(rows: ChatRow[], loadedHead: number): number[] {
  return rows.flatMap((r, i) => (r.type === 'user' && Number(r.key.slice(1)) <= loadedHead ? [i] : []));
}

function sumUp(run: WorkRun) {
  const times: string[] = [], own = new Set(run.steps);
  for (const step of allSteps(run.steps)) {
    const {item, approval} = step;
    if (item.type === 'tool') {
      const kind = toolKind(item.tool);
      if (item.sub) run.counts.sub_agent++; // its steps count in its row
      else if (own.has(step)) run.counts[kind === 'search' || kind === 'fetch' ? 'read' : kind === 'write' ? 'edit' : kind === 'mcp' ? 'other' : kind]++;
      if (item.status && item.status !== 'ok' && (item.sub || own.has(step))) run.counts.failed++;
      times.push(item.time, item.end, approval?.time ?? '', approval?.end ?? '');
    } else if (item.type === 'checkpoint') {
      run.counts.checkpoint++;
      times.push(item.time);
    } else if (item.type === 'approval') {
      times.push(item.time, item.end);
    } else if (item.type === 'thinking') {
      times.push(item.time);
    }
  }
  const known = times.filter(Boolean).sort(); // RFC 3339 UTC, so they sort as text
  run.start = known[0] ?? '';
  run.end = known.at(-1) ?? '';
}

export type ToolKind = 'read' | 'search' | 'fetch' | 'edit' | 'write' | 'command' | 'mcp' | 'other';

// toolKind is what a call does, by the tool's name as either engine gives it (codex/session.go's call())
export function toolKind(tool: string): ToolKind {
  const name = tool.toLowerCase();
  if (['read', 'notebookread', 'ls'].includes(name)) return 'read';
  if (['grep', 'glob', 'websearch'].includes(name)) return 'search';
  if (name === 'webfetch') return 'fetch';
  if (['edit', 'multiedit', 'notebookedit'].includes(name)) return 'edit';
  if (name === 'write') return 'write';
  if (name === 'bash') return 'command';
  if (name.startsWith('mcp__')) return 'mcp';
  return 'other';
}

// shortPath drops the host's folder of the task from the paths in a title: worktrees/<repo>/<folder>/ (docs/anorak/agents.md, "Folders")
export function shortPath(title: string): string {
  return title.replace(/(^|[\s,'"=(])(?:[A-Za-z]:)?[\\/](?:[^\s,'"]*?[\\/])?worktrees[\\/][^\\/\s]+[\\/][^\\/\s]+[\\/]/g, '$1');
}

// a planning turn without a plan tool gives its final answer as the plan too
function dropRepeat(items: ChatItem[], text: string) {
  for (let i = items.length - 1; i >= 0 && items[i].type !== 'user'; i--) {
    const item = items[i];
    if (item.type === 'agent' && item.text.trim() === text.trim()) items.splice(i, 1);
  }
}

// suggestedReplies are the replies the latest turn suggested with suggest_replies, once it completed and until the
// driver answers or the task stops or changes hands: at most three distinct texts of up to 120 characters, with the
// seq of the call that suggested them, 0 for none
// ciPullMergedReply is what the task suggests once its pull request in a CI repo merged, as CIPullMergedReply in Go
export const ciPullMergedReply = "It's live: carry on";

// mergeReply, when given, is what a same-files chat suggests after the project changed the lines its save had changed
export function suggestedReplies(events: AgentEvent[], mergeReply = ''): {seq: number, replies: string[]} {
  const none = {seq: 0, replies: [] as string[]};
  let completed = false;
  for (let i = events.length - 1; i >= 0; i--) {
    const e = events[i];
    if (e.kind === 'turn.completed') completed = true;
    if (['message.user', 'task.created', 'plan.approved', 'attempt.started', 'task.closed', 'task.stopped', 'task.takeover'].includes(e.kind)) return none;
    if (e.kind === 'ci_pull.merged') return {seq: e.seq!, replies: [ciPullMergedReply]}; // as soon as it merged, no turn needed
    if (e.kind === 'x.project.unsaved' && e.data?.reason === 'clash' && completed && mergeReply) return {seq: e.seq!, replies: [mergeReply]};
    if (e.kind === 'tool.call' && isSuggestReplies(e.data?.tool)) {
      const replies = e.data?.input?.replies;
      if (!completed || !Array.isArray(replies)) return none;
      const texts = replies.filter((r: unknown): r is string => typeof r === 'string' && r.trim() !== '').map((r) => Array.from(r.trim()).slice(0, 120).join('')); // whole characters, as suggest_replies limits them
      return {seq: e.seq!, replies: [...new Set(texts)].slice(0, 3)};
    }
  }
  return none;
}

// inReviewLoop reports whether the latest turn is a review or fix turn, which the driver's message may interrupt
export function inReviewLoop(events: AgentEvent[]): boolean {
  for (let i = events.length - 1; i >= 0; i--) {
    if (events[i].kind === 'turn.started') return events[i].data?.mode === 'review' || Boolean(events[i].data?.fix);
  }
  return false;
}

// reviewFindings is the latest review's findings as text the driver can send back, or its summary without findings
export function reviewFindings(events: AgentEvent[]): string {
  for (let i = events.length - 1; i >= 0; i--) {
    const e = events[i];
    if (e.kind !== 'review.completed') continue;
    const findings: ReviewFinding[] = e.data?.findings ?? [];
    if (!findings.length) return e.data?.summary ?? '';
    return findings.map((f, n) => `${n + 1}.${f.severity ? ` [${f.severity}]` : ''}${f.file ? ` ${f.file}${f.line ? `:${f.line}` : ''}` : ''} ${f.text}`).join('\n');
  }
  return '';
}

// askedMode is the mode the driver's latest turn asked for, which the composer keeps; approving a plan asks to build it
export function askedMode(events: AgentEvent[]): string {
  for (let i = events.length - 1; i >= 0; i--) {
    const e = events[i];
    if (e.kind === 'plan.approved') return 'build';
    if (e.kind === 'message.user' || e.kind === 'task.created') return e.data?.mode ?? 'plan';
  }
  return 'plan';
}

// statusView is how a task's status shows, as routers/web/shared/anorak/task_rows.go shows it: Planning for a queued or
// running task still in the plan phase, Archived for a done one put away
export function statusView(status: string, phase: string, archived = false): {key: string, color: string} {
  switch (status) {
    case 'done':
      return {key: archived ? 'archived' : status, color: 'grey'};
    case 'queued': case 'running':
      return {key: phase === 'plan' ? 'planning' : status, color: 'purple'};
    case 'needs_you':
      return {key: status, color: 'yellow'};
    case 'plan_ready':
      return {key: status, color: 'green'};
    case 'idle':
      return {key: status, color: 'blue'};
    case 'failed':
      return {key: status, color: 'red'};
  }
  return {key: status, color: 'grey'};
}
