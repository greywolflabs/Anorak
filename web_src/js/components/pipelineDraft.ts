import {computed, reactive, ref, type Ref} from 'vue';
import {POST} from '../modules/fetch.ts';
import {
  applied, changeCount, changesetKey, lineDiff, loadChangeset, saveChangeset, settled, withFile, type Changeset, type DiffRow, type FileDraft,
} from './PipelineNodeEditor.utils.ts';

// DraftBar is a draft saver's bar on production or their draft: their draft branch, its head ('' with none), and production
export type DraftBar = {
  save_link: string; discard_link: string; update_link: string; branch: string; head?: string; on: 'production' | 'draft' | 'others'; saved_unix?: number;
  changes: string[]; count: number; draft_link: string; production_link: string; pull?: {number: number; url: string} | null;
  promoted_unix: number; promoted_by?: string; promoted_by_you?: boolean;
  version?: number; history_link?: string; // production's version, as History numbers it
  promote_link: string; can_promote?: boolean; // without can_promote, Promote asks people who can
  owner?: number; owner_name?: string; // on others: the draft's owner, who asks to promote it
  task?: {agent: string; title: string; link: string}; // an agent task's draft
  take_back_link?: string; review?: DraftReview | null; // the draft's open pull request while it waits to go live
  production_moved?: boolean; // production took changes since the draft left it
  try_link?: string; // Try draft, when the person may run the draft in some code repo
};
export type DraftSource = {
  repo: string; branch?: string; file: string; content: string; blob: string; propose_link?: string; draft_only?: boolean;
  fork?: string; fork_new?: boolean; // the viewer can't write the repo, so Propose goes through this fork of theirs
  draft?: DraftBar;
  switch_link?: string; // production's page editing into the draft: the draft's page, opened once an edit lands
};
// DraftReview is where the draft's open pull request stands: names are who's still asked, or who asked for changes
export type DraftReview = {state: 'waiting' | 'changes' | 'blocked' | 'approved'; names: string[]; why?: string; auto?: boolean};
export type ReviewCandidate = {id: number; name: string; team?: boolean; avatar?: string};
export type ProposalTrigger = {repo: string; trigger: string; via?: string; kind: string; ref: string};
export type ProposalFinding = {file: string; node: string; field: string; message: string};
export type ProposalFile = {
  path: string; op: string; from?: string; rows: DiffRow[] | null; triggers: ProposalTrigger[]; triggers_more: number; changed: string[];
  used_by?: {file: string; node: string}[]; // a node or server file's users, whose triggers are triggers; node is '' for a node file
  starts_on?: StartsOnChange; // a repository's own pipeline that has a start rule, before or after the promote
};
// StartsOnChange is what a promote changes in what starts a pipeline: event names added, removed and changed, and the rule after it
export type StartsOnChange = {added: string[]; removed: string[]; changed: string[]; summary: string; next_push?: string; runs_here?: 'on' | 'off'};
// ProposalPull is the open pull request the page's branch heads, which can take the changes as one more commit
export type ProposalPull = {number: number; title: string; url: string; can_push: boolean; why?: string};
// ProposalFork is the viewer's fork the pull request comes from, made by Propose when it doesn't exist
export type ProposalFork = {repo: string; exists: boolean};
export type Proposal = {
  snap: Changeset; branch: string; base: string; title: string; files: ProposalFile[]; oks: number;
  pull: ProposalPull | null; fork: ProposalFork | null;
  draftBranch: string; draftLink: string; // the person only saves their own drafts here: the one new branch, and its page once made
  mode: 'add' | 'new' | ''; // add puts the changes on the branch of pull; '' once adding was refused, until the person picks
  fromDraft: boolean; // the person's saved draft goes out as it is
  promote: boolean; head: string; // Promote puts the saved draft at head live; the title is then the optional note
  review: {approvals: number; candidates: ReviewCandidate[]} | null; asked: ReviewCandidate[]; // production asks for approvals first
  ask: boolean; // the person may not promote: the dialog asks people who can
  error: string; fields: Record<string, string>; sending: boolean;
};
export type Opened = {number: number; url: string; added?: boolean; fork?: string};

// an added commit reloads the page, which then still says so
const addedKey = (key: string) => `pb-added:${key}`;
function takeAdded(key: string): Opened | null {
  try {
    const v = sessionStorage.getItem(addedKey(key));
    sessionStorage.removeItem(addedKey(key));
    return v ? JSON.parse(v) : null;
  } catch {
    return null;
  }
}
function keepAdded(key: string, o: Opened) {
  try {
    sessionStorage.setItem(addedKey(key), JSON.stringify(o));
  } catch {} // the page then just doesn't say it after the reload
}

let leaving = false;
let guarded = false;
const changesets = new Map<string, ReturnType<typeof newChangeset>>();
// leavePage goes to url, or reloads, without the unsaved-changes warning: the page saved or dropped them, or keeps them
export function leavePage(url?: string) {
  leaving = true;
  if (url) window.location.assign(url);
  else window.location.reload();
}
// guardUnload warns before the tab closes or leaves the builder with unsaved changes; the builder's own pages share
// them, so going to one of those doesn't warn
function guardUnload() {
  if (guarded) return;
  guarded = true;
  let inSite = false;
  document.addEventListener('click', (e) => {
    const a = (e.target as Element | null)?.closest?.('a[href]') as HTMLAnchorElement | null;
    const root = window.location.pathname.replace(/(\/pipelines)(\/.*)?$/, '$1');
    inSite = a?.origin === window.location.origin && root.endsWith('/pipelines') && (a.pathname === root || a.pathname.startsWith(`${root}/`));
  }, {capture: true});
  window.addEventListener('beforeunload', (e) => {
    const quiet = leaving || inSite;
    inSite = false;
    setTimeout(() => leaving = false, 0); // after every handler has asked: a page that stays warns again
    if (!quiet && Array.from(changesets.values()).some((c) => c.total.value > 0)) e.preventDefault();
  });
}

// useChangeset is a branch's unsaved changes: every pipeline file's draft, stored per repo and branch so the branch's
// pages share them, changed by requests that run one after another. Every app on the page gets the same one.
export function useChangeset(repo: string, branch: string) {
  const key = changesetKey(repo, branch);
  if (!changesets.has(key)) changesets.set(key, newChangeset(key));
  return changesets.get(key)!;
}

function newChangeset(key: string) {
  guardUnload();
  const files = ref<Changeset>(loadChangeset(key));
  let switchTo = ''; // production's page editing into the draft opens the draft's page once a change lands
  const storable = ref(true);
  const busy = ref(0);
  const copyOf = ref<string | null>(null); // a page's Make a copy asks the file list's dialog to open on this file
  let chain = Promise.resolve();
  let generation = 0; // a discard starts a new one, dropping queued requests and late answers

  // queue runs a request once the ones before it have answered; live says whether a discard dropped it meanwhile
  function queue(task: (live: () => boolean) => Promise<void>): Promise<void> {
    busy.value++;
    const mine = generation;
    const before = chain;
    chain = (async () => {
      try {
        await before;
        if (mine === generation) await task(() => mine === generation);
      } finally {
        busy.value--;
      }
    })();
    return chain;
  }
  async function drain() {
    while (busy.value > 0) await chain;
  }
  function set(next: Changeset) {
    files.value = next;
    storable.value = saveChangeset(key, next);
    if (switchTo && Object.keys(next).length) switchWhenDrained();
  }
  // once nothing is in flight, so no editor warns; a page another action opens goes first
  async function switchWhenDrained() {
    await drain();
    if (!leaving) leavePage(switchTo);
  }
  function switchOnEdit(link: string) {
    switchTo = link;
  }
  function put(path: string, d: FileDraft | null) {
    set(withFile(files.value, path, d));
  }
  function discard() {
    generation++;
    set({});
  }
  const total = computed(() => changeCount(files.value));
  const fileCount = computed(() => Object.keys(files.value).length);
  return {files, storable, busy, copyOf, queue, drain, set, put, discard, switchOnEdit, total, fileCount};
}

// usePipelineDraft is a page's draft of its own file within the branch's changeset, and the changeset's proposal as
// one snapshot. onReset runs when the page's file goes back to the branch's version.
export function usePipelineDraft(src: DraftSource, editable: boolean, onReset: () => void = () => {}) {
  const cs = useChangeset(src.repo, src.branch ?? '');
  if (src.switch_link && editable) cs.switchOnEdit(src.switch_link);
  const bar = src.draft ? reactive({...src.draft}) : null; // the draft saver's bar, which a proposal updates
  const fresh = (): FileDraft => ({op: 'update', original: src.content, content: src.content, count: 0, blob: src.blob});
  const draft = computed(() => cs.files.value[src.file] ?? fresh()) as Readonly<Ref<FileDraft>>;
  const stale = ref(false);
  const staleFile = ref(src.file);
  const staleText = ref('');

  function queue(task: (live: () => boolean) => Promise<void>): Promise<void> {
    return editable ? cs.queue(task) : Promise.resolve();
  }

  // commit takes an answered edit's content as the page's draft, counting changes unsaved changes
  function commit(content: string, changes: number) {
    cs.put(src.file, applied(draft.value, content, changes));
  }

  // restore takes the page's stored draft, if any; one that started from another blob is stale
  function restore(): FileDraft | null {
    const stored = editable ? cs.files.value[src.file] ?? null : null;
    if (stored) stale.value = stored.op === 'rename' ? src.blob !== '' : stored.blob !== src.blob; // a rename's blob is its old path's
    return stored;
  }

  // overlay is the changeset's other files, for requests that read them
  const overlay = () => Object.fromEntries(Object.entries(cs.files.value).filter(([p]) => p !== src.file).map(([p, f]) => [p, {op: f.op, from: f.from, content: f.content}]));

  const checking = ref(false);
  const proposal = ref<Proposal | null>(null);
  const findings = ref<ProposalFinding[]>([]);
  const proposeError = ref('');
  const opened = ref<Opened | null>(takeAdded(changesetKey(src.repo, src.branch ?? '')));
  const saving = ref(false);
  const draftExists = ref(''); // a save from production found a draft made meanwhile: its page
  const frozen = computed(() => checking.value || saving.value || proposal.value !== null); // the changes being sent can't change
  // a file the changes delete, or rename to another path, takes no edits on its page
  const renamedTo = computed(() => Object.keys(cs.files.value).find((p) => cs.files.value[p].from === src.file) ?? '');
  const locked = computed(() => draft.value.op === 'delete' || renamedTo.value !== '');

  function reset() {
    cs.discard();
    stale.value = false;
    findings.value = [];
    proposeError.value = '';
    onReset();
  }

  // reload drops the stale file's changes and opens the page as the branch has it
  function reload() {
    cs.put(staleFile.value, null);
    leavePage();
  }

  function markStale(json: Record<string, any>) {
    staleFile.value = json.file || src.file;
    staleText.value = staleFile.value === src.file ? '' : json.errorMessage;
    stale.value = true;
  }

  const sent = (snap: Changeset) => Object.entries(snap).map(([path, f]) => ({path, op: f.op, from: f.from, content: f.content, blob: f.blob}));

  // check checks the changeset as it is once every queued edit has applied; true when the dialog may open. blocked is
  // the page's reason it can't be proposed now, read again after the wait.
  async function check(blocked: () => string): Promise<boolean> {
    if (frozen.value || blocked() || !src.propose_link) return false;
    checking.value = true;
    proposeError.value = '';
    try {
      await cs.drain(); // a field committed by this click applies first
      if (cs.total.value === 0 || stale.value || blocked()) return false;
      const snap = {...cs.files.value};
      const resp = await POST(src.propose_link, {data: {branch: src.branch, files: sent(snap), check: true}});
      const json = await resp.json();
      if (resp.status === 409 && json.stale) {
        markStale(json);
        return false;
      }
      findings.value = json.errors ?? [];
      if (!resp.ok) {
        if (!json.errors) proposeError.value = json.errorMessage ?? resp.statusText;
        return false;
      }
      const files = (json.files as Omit<ProposalFile, 'rows'>[]).map((f) => {
        const s = snap[f.path];
        return {...f, rows: lineDiff(s.original, s.op === 'delete' ? '' : s.content)};
      });
      const pull: ProposalPull | null = json.pull ?? null;
      proposal.value = {
        snap, branch: json.branch, base: src.branch ?? '', title: json.title, files, oks: json.others_oks, pull, fork: json.fork ?? null,
        draftBranch: json.draft_branch ?? '', draftLink: json.draft_link ?? '', mode: pull?.can_push ? 'add' : 'new', fromDraft: false,
        promote: false, head: '', review: null, asked: [], ask: false, error: '', fields: {}, sending: false,
      };
      return true;
    } catch (err) {
      proposeError.value = String(err);
      return false;
    } finally {
      checking.value = false;
    }
  }

  // save writes the changes to the person's draft, one commit, and opens the page on the saved draft; with stay it keeps
  // the page, for Save and try, and reports whether it saved
  async function save(stay = false): Promise<boolean> {
    if (frozen.value || !bar) return false;
    saving.value = true;
    proposeError.value = '';
    draftExists.value = '';
    try {
      await cs.drain();
      if (cs.total.value === 0 || stale.value) return false;
      const snap = {...cs.files.value};
      const resp = await POST(bar.save_link, {data: {branch: src.branch, files: sent(snap)}});
      const json = await resp.json();
      if (resp.status === 409 && json.stale && json.file) {
        markStale(json);
      } else if (resp.status === 409 && json.draft_exists) {
        draftExists.value = bar.draft_link;
      } else if (!resp.ok) {
        proposeError.value = json.errorMessage ?? resp.statusText;
      } else {
        cs.set(settled(cs.files.value, snap));
        findings.value = [];
        if (stay) {
          bar.head = json.head;
          return true;
        }
        leavePage(bar.on === 'draft' ? undefined : bar.draft_link);
      }
    } catch (err) {
      proposeError.value = String(err);
    } finally {
      saving.value = false;
    }
    return false;
  }

  // discardDraft deletes the person's draft and shows production
  async function discardDraft(): Promise<boolean> {
    if (!bar?.head) return false;
    proposeError.value = '';
    try {
      const resp = await POST(bar.discard_link, {data: {branch: bar.branch, head: bar.head}});
      const json = await resp.json();
      if (resp.status === 409 && json.stale) {
        leavePage(); // the draft moved: show it as it is now
        return true;
      } else if (!resp.ok) {
        proposeError.value = json.errorMessage ?? resp.statusText;
        return true;
      }
      cs.discard();
      leavePage(bar.production_link);
      return true;
    } catch (err) {
      proposeError.value = String(err);
      return true;
    }
  }

  // updateDraft brings production's changes into the draft and reloads it; it answers the files to pick a version of
  // when both changed them in ways that don't combine
  async function updateDraft(choices: Record<string, string> = {}): Promise<string[]> {
    if (!bar?.head || cs.total.value > 0) return [];
    proposeError.value = '';
    saving.value = true;
    try {
      const resp = await POST(bar.update_link, {data: {branch: bar.branch, head: bar.head, choices}});
      const json = await resp.json();
      if (resp.status === 409 && json.conflicts) return json.conflicts;
      if (resp.ok || resp.status === 409 && json.stale) {
        leavePage(); // updated, or moved meanwhile: show it as it is now
      } else {
        proposeError.value = json.errorMessage ?? resp.statusText;
      }
    } catch (err) {
      proposeError.value = String(err);
    } finally {
      saving.value = false;
    }
    return [];
  }

  const suggested = ref(''); // Promote's suggested title, the note's placeholder
  // checkDraft checks the saved draft, or the asked-about one on others, for Promote; true when the dialog may open
  async function checkDraft(): Promise<boolean> {
    if (frozen.value || !bar?.head) return false;
    checking.value = true;
    proposeError.value = '';
    try {
      const resp = await POST(bar.promote_link, {data: {check: true, branch: bar.branch}});
      const json = await resp.json();
      findings.value = json.errors ?? [];
      if (!resp.ok) {
        if (!json.errors) proposeError.value = json.errorMessage ?? resp.statusText;
        return false;
      }
      const files = (json.files as (Omit<ProposalFile, 'rows'> & {original?: string; content?: string})[]).map(({original, content, ...f}) => ({
        ...f, rows: lineDiff(original ?? '', f.op === 'delete' ? '' : content ?? ''),
      }));
      proposal.value = {
        snap: {}, branch: json.branch, base: json.base ?? '', title: '', files, oks: json.others_oks, pull: null, fork: null,
        draftBranch: json.draft_branch ?? '', draftLink: '', mode: 'new', fromDraft: true, promote: true, head: json.head ?? '',
        review: json.review ?? null, asked: [], ask: Boolean(json.ask), error: '', fields: {}, sending: false,
      };
      suggested.value = json.title;
      return true;
    } catch (err) {
      proposeError.value = String(err);
      return false;
    } finally {
      checking.value = false;
    }
  }
  // promote merges the saved draft into production and shows production; true when the dialog is done with
  async function promote(): Promise<boolean> {
    const p = proposal.value!;
    p.sending = true;
    p.error = '';
    p.fields = {};
    try {
      const ask = {reviewers: p.asked.filter((c) => !c.team).map((c) => c.id), teams: p.asked.filter((c) => c.team).map((c) => c.id)};
      const resp = await POST(bar!.promote_link, {data: {head: p.head, note: p.title, branch: bar!.branch, ...ask}});
      const json = await resp.json();
      if (resp.ok) {
        findings.value = [];
        leavePage(json.waiting ? undefined : bar!.production_link); // waiting: the draft's bar says for whom
        return true;
      } else if (resp.status === 409 && json.stale) {
        leavePage(); // the draft moved: show it as it is now
        return true;
      } else if (resp.status === 409 && json.behind) {
        bar!.production_moved = true; // the bar's Update draft
        proposeError.value = json.errorMessage;
        return true;
      } else if (json.errors) {
        findings.value = json.errors;
        return true;
      } else if (json.field) {
        p.fields = {[json.field === 'ask' ? 'ask' : 'title']: json.errorMessage};
      } else {
        if (json.blocked && json.pull) bar!.pull = json.pull;
        p.error = json.errorMessage ?? resp.statusText;
      }
    } catch (err) {
      p.error = String(err);
    } finally {
      p.sending = false;
    }
    return false;
  }

  // send opens the pull request, or adds the commit to the branch's; true when the dialog is done with. An added commit
  // is remembered for the reload the page then needs, its branch having moved.
  async function send(): Promise<boolean> {
    const p = proposal.value!;
    const add = p.mode === 'add';
    opened.value = null; // only this proposal's outcome stands
    p.sending = true;
    p.error = '';
    p.fields = {};
    try {
      const target = p.fromDraft ? {draft: true} : add ? {add_to_pull: p.pull!.number, files: sent(p.snap)} : {new_branch: p.branch, files: sent(p.snap)};
      const resp = await POST(src.propose_link!, {data: {branch: src.branch, title: p.title, ...target}});
      const json = await resp.json();
      if (resp.status === 409 && json.stale) {
        markStale(json);
        return true;
      } else if (!resp.ok && json.errors) {
        findings.value = json.errors;
        return true;
      } else if (!resp.ok && json.field === 'pull') {
        p.pull = {...p.pull!, can_push: false, why: json.errorMessage};
        p.mode = '';
      } else if (!resp.ok && json.field && json.field !== 'content') {
        p.fields = {[json.field]: json.errorMessage};
      } else if (!resp.ok) {
        p.error = json.errorMessage ?? resp.statusText;
      } else if (p.fromDraft) {
        findings.value = [];
        bar!.pull = {number: json.number, url: json.url};
        return true;
      } else {
        const mine = cs.files.value[src.file];
        cs.set(settled(cs.files.value, p.snap));
        if (mine && !cs.files.value[src.file]) onReset();
        findings.value = [];
        opened.value = {number: json.number, url: json.url, added: json.added, fork: json.fork};
        if (json.added) keepAdded(changesetKey(src.repo, src.branch ?? ''), opened.value);
        return true;
      }
    } catch (err) {
      p.error = String(err);
    } finally {
      p.sending = false;
    }
    return false;
  }

  // takeBack closes the draft's pull request; the draft stays
  async function takeBack() {
    if (!bar?.take_back_link) return;
    proposeError.value = '';
    try {
      const resp = await POST(bar.take_back_link, {data: {branch: bar.branch}});
      if (resp.ok || resp.status === 404) {
        leavePage();
      } else {
        proposeError.value = (await resp.json()).errorMessage ?? resp.statusText;
      }
    } catch (err) {
      proposeError.value = String(err);
    }
  }

  return {
    cs, draft, stale, staleFile, staleText, storable: cs.storable, busy: cs.busy, queue, drain: cs.drain, commit, restore, overlay, reset, reload,
    checking, proposal, findings, proposeError, opened, frozen, renamedTo, locked, check, send,
    bar, saving, draftExists, save, discardDraft, checkDraft, updateDraft, promote, suggested, takeBack,
    repo: src.repo, fork: src.fork ?? '', forkNew: Boolean(src.fork_new),
  };
}

export type PipelineDraft = ReturnType<typeof usePipelineDraft>;
