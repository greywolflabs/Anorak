import {computed, ref} from 'vue';
import {POST} from '../modules/fetch.ts';
import {changesetKey, format, loadChangeset, saveChangeset, type Changeset, type FileDraft} from './PipelineNodeEditor.utils.ts';
import type {DraftReview} from './pipelineDraft.ts';

// a row's file as the server keeps it; the page reads it with the text it started from and its list meta
export type UnsavedFile = {path: string; op: FileDraft['op']; from?: string; content: string; blob?: string; count?: number};
export type LiveFile = UnsavedFile & {original: string; node?: FileDraft['node']; server?: FileDraft['server']};
export type LiveRow = {path: string; version: number; base: string; files: LiveFile[]};
// a row past the page's budget: its files' paths only
export type UnsavedMeta = {path: string; version: number; base: string; files: {path: string; op: string; from?: string}[]; size: number; updated_unix: number};
export type OldDraft = {branch: string; head: string; base: string; changes: {path: string; from?: string; op: string; changes: number}[]; problem?: string; pull?: number};
export type AskWaiting = {number: number; url: string; head: string; files: string[]; review?: DraftReview | null};
// LiveData is the save bar of a page on production for a person whose Save puts changes live, and their unsaved changes
export type LiveData = {
  repo: string; branch: string; unsaved_link: string; undo_link: string; history_link: string; settings_link: string;
  head: string; version?: number; saved_unix?: number; saved_by?: string; saved_by_you?: boolean;
  can_save: boolean; why?: string; can_ask: boolean; linked: number; try_link?: string; draft_branch: string; files_link: string;
  rows: LiveRow[]; more?: UnsavedMeta[] | null; old_drafts: OldDraft[]; asks: AskWaiting[];
};

// Conflict is a row another tab, device or agent changed: current is its stored copy, null once it was saved or discarded
export type Conflict = {row: string; files: string[]; current: {version: number; files: UnsavedFile[]} | null};
// Overlap is a file two rows change (an agent's row can hold several files): the page shows the first row's
export type Overlap = {file: string; rows: string[]};

let liveData: LiveData | null | undefined;
// readLiveData is the page's live data, once
export function readLiveData(): LiveData | null {
  if (liveData === undefined) {
    const raw = document.querySelector('#pb-live-data')?.getAttribute('data-live');
    const d = raw ? JSON.parse(raw) as LiveData : null;
    liveData = d && {...d, rows: d.rows ?? [], more: d.more ?? [], old_drafts: d.old_drafts ?? [], asks: d.asks ?? []};
  }
  return liveData!;
}

// canon is a row file as it is sent and compared: a file without a count counts one change
const canon = (f: UnsavedFile): UnsavedFile => ({path: f.path, op: f.op, from: f.from || undefined, content: f.op === 'delete' ? '' : f.content, blob: f.blob || undefined, count: f.count || Number(f.op === 'update')}); // making, renaming or deleting a file counts on its own
export const unsavedOf = (path: string, f: FileDraft): UnsavedFile => canon({path, op: f.op, from: f.from, content: f.content, blob: f.blob, count: f.count});
// serverText is what the server holds for a row, as rowText says it
export function serverText(files: UnsavedFile[] | null | undefined) {
  const byPath = new Map((files ?? []).map((f) => [f.path, f]));
  return byPath.size ? JSON.stringify(byPath.keys().toArray().sort().map((p) => canon(byPath.get(p)!))) : '';
}
export const draftOf = (f: LiveFile): FileDraft => ({op: f.op, from: f.from, content: f.content, original: f.original, blob: f.blob ?? '', count: f.count || Number(f.op === 'update'), node: f.node, server: f.server});

// changesetOfRows is the page's changeset from the rows it opened, which row holds each file, and the files two rows hold
export function changesetOfRows(rows: LiveRow[]): {files: Changeset; owner: Record<string, string>; overlaps: Overlap[]} {
  const files: Changeset = {};
  const owner: Record<string, string> = {};
  const overlaps: Overlap[] = [];
  for (const row of rows) {
    for (const f of row.files) {
      for (const p of [f.path, f.from].filter(Boolean) as string[]) {
        const other = owner[p];
        if (other && other !== row.path) {
          const o = overlaps.find((x) => x.file === p);
          if (o) o.rows.push(row.path);
          else overlaps.push({file: p, rows: [other, row.path]});
        }
      }
      if (owner[f.path] && owner[f.path] !== row.path) continue; // the first row's shows until the person picks
      owner[f.path] = row.path;
      if (f.from) owner[f.from] ??= row.path;
      files[f.path] = draftOf(f);
    }
  }
  return {files, owner, overlaps};
}

// rowFiles is each row's files: a file stays in the row that held it, or held the file it was renamed from; any other
// gets a row of its own, named by its path
export function rowFiles(files: Changeset, owner: Record<string, string>): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  for (const [p, f] of Object.entries(files)) {
    const row = owner[p] ?? (f.from ? owner[f.from] : undefined) ?? p;
    (out[row] ??= []).push(p);
  }
  return out;
}

// rowText is what a row would hold, as a string to compare with what the server has: '' for no row
export const rowText = (files: Changeset, paths: string[] | undefined) => (paths?.length ? JSON.stringify([...paths].sort().map((p) => unsavedOf(p, files[p]))) : '');

// useLiveSync keeps a page's changeset on the server, one request at a time per row: every change writes the rows it
// touches over the version last read, nothing local is dropped until a write took it, and a row changed elsewhere waits
// for the person's choice. files is read when each request goes, so the newest edits are the ones sent.
export function useLiveSync(live: LiveData, files: () => Changeset, opened: {owner: Record<string, string>; overlaps: Overlap[]}) {
  const owner = {...opened.owner};
  const versions: Record<string, number> = {};
  const bases: Record<string, string> = {};
  const sent: Record<string, string> = {}; // what the server holds, as rowText
  for (const r of live.rows) {
    versions[r.path] = r.version;
    bases[r.path] = r.base;
    sent[r.path] = serverText(r.files);
  }
  const busy = new Map<string, Promise<void>>();
  const failed = ref<Record<string, string>>({}); // row → why its last write failed
  const conflicts = ref<Conflict[]>([]);
  const overlaps = ref<Overlap[]>(opened.overlaps);
  const inflight = ref(0);
  const held = (row: string) => conflicts.value.some((c) => c.row === row) || overlaps.value.some((o) => o.rows.includes(row));
  let onWritten: (row: string, paths: string[]) => void = () => {};

  function wanted(): Record<string, string[]> {
    const want = rowFiles(files(), owner);
    for (const [row, paths] of Object.entries(want)) for (const p of paths) owner[p] = row;
    return want;
  }
  // schedule writes every row whose files differ from what the server holds
  function schedule() {
    const want = wanted();
    for (const row of new Set([...Object.keys(want), ...Object.keys(sent)])) {
      if (rowText(files(), want[row]) !== (sent[row] ?? '')) kick(row);
    }
  }
  function kick(row: string) {
    if (busy.has(row) || held(row)) return;
    busy.set(row, (async () => {
      try {
        await write(row);
      } finally {
        busy.delete(row);
        if (!failed.value[row] && !held(row) && rowText(files(), wanted()[row]) !== (sent[row] ?? '')) kick(row);
      }
    })());
  }
  async function write(row: string) {
    const paths = wanted()[row];
    const text = rowText(files(), paths);
    if (text === (sent[row] ?? '')) return;
    inflight.value++;
    try {
      const fs = files();
      const resp = text ?
        await POST(`${live.unsaved_link}/file`, {data: {path: row, version: versions[row] ?? 0, base: bases[row] ?? live.head, files: paths.map((p) => unsavedOf(p, fs[p]))}}) :
        await POST(`${live.unsaved_link}/discard`, {data: {path: row, version: versions[row] ?? 0}});
      const json = await resp.json();
      if (resp.ok) {
        if (text) {
          versions[row] = json.version;
          bases[row] = json.base;
        } else {
          delete versions[row];
          delete bases[row];
        }
        sent[row] = text;
        const {[row]: _, ...rest} = failed.value;
        failed.value = rest;
        onWritten(row, paths ?? []);
      } else if (resp.status === 409 && json.changed && text && serverText(json.current?.files) === text) {
        versions[row] = json.current.version; // it holds this already, say a write whose answer was lost
        bases[row] = json.current.base ?? bases[row];
        sent[row] = text;
        onWritten(row, paths ?? []);
      } else if (resp.status === 409 && json.changed) {
        conflicts.value = [...conflicts.value.filter((c) => c.row !== row), {row, files: paths ?? [], current: json.current}];
      } else {
        failed.value = {...failed.value, [row]: json.errorMessage ?? resp.statusText};
      }
    } catch (err) {
      failed.value = {...failed.value, [row]: String(err)};
    } finally {
      inflight.value--;
    }
  }
  const settledNow = () => !Object.keys(failed.value).length && !conflicts.value.length && !overlaps.value.length &&
    Object.entries(wanted()).every(([row, paths]) => rowText(files(), paths) === (sent[row] ?? '')) &&
    Object.keys(sent).every((row) => wanted()[row] || !sent[row]);
  // drain waits for every write in flight; true when everything the page has is on the server
  async function drain(): Promise<boolean> {
    while (busy.size) await Promise.all(busy.values());
    return settledNow();
  }
  function retry(row?: string) {
    failed.value = row ? Object.fromEntries(Object.entries(failed.value).filter(([r]) => r !== row)) : {};
    schedule();
  }
  // keepMine writes the page's copy of a conflicting row over the stored one
  function keepMine(row: string) {
    const c = conflicts.value.find((x) => x.row === row);
    if (!c) return;
    versions[row] = c.current?.version ?? 0;
    sent[row] = serverText(c.current?.files);
    conflicts.value = conflicts.value.filter((x) => x.row !== row);
    kick(row);
  }
  // adopt takes the stored copy of a conflicting row as the server's, without writing: the page then reloads to show it
  function adopt(row: string) {
    const c = conflicts.value.find((x) => x.row === row);
    if (!c) return;
    if (c.current) versions[row] = c.current.version;
    else delete versions[row];
    sent[row] = rowText(files(), wanted()[row]);
    conflicts.value = conflicts.value.filter((x) => x.row !== row);
  }
  // conflict holds row until the person picks: a Save or Try found it changed somewhere else
  function conflict(row: string, current: Conflict['current']) {
    conflicts.value = [...conflicts.value.filter((c) => c.row !== row), {row, files: wanted()[row] ?? [], current}];
  }
  // release lets every held row go out as the page has it, for Discard: the stored copies are written over
  function release() {
    for (const c of conflicts.value) {
      if (c.current) versions[c.row] = c.current.version;
      else delete versions[c.row];
      sent[c.row] = serverText(c.current?.files);
    }
    conflicts.value = [];
    overlaps.value = [];
  }
  // pick keeps row's change to file and drops the other rows' changes to it (a rename from it too), leaving their
  // other files; it answers the page's files after, and the other rows are written without it once the page has them
  function pick(file: string, row: string, current: Changeset): Changeset {
    const next = {...current};
    for (const [p, f] of Object.entries(current)) {
      if ((p === file || f.from === file) && (owner[p] ?? p) !== row) delete next[p];
    }
    owner[file] = row;
    overlaps.value = overlaps.value.filter((o) => o.file !== file);
    const f = live.rows.find((r) => r.path === row)?.files.find((x) => x.path === file || x.from === file);
    if (f) {
      next[f.path] ??= draftOf(f); // the page's copy when it was row's already: edits made while it waited stay
      owner[f.path] = row;
    }
    return next;
  }
  // rebase moves a row onto production's newer head, once its files' blobs were taken from there
  function rebase(row: string, head: string) {
    bases[row] = head;
  }
  // stored says whether the server has a copy of row
  const stored = (row: string) => Boolean(sent[row]);
  const rowPaths = (row: string) => wanted()[row] ?? [];
  const rowOf = (file: string) => owner[file] ?? file;
  const picks = () => Object.keys(sent).filter((row) => sent[row]).map((row) => ({path: row, version: versions[row]}));
  const pending = computed(() => inflight.value > 0);
  return {
    schedule, drain, retry, keepMine, adopt, conflict, release, pick, rebase, rowOf, rowPaths, stored, picks, failed, conflicts, overlaps, pending, settledNow,
    written: (fn: typeof onWritten) => onWritten = fn,
  };
}
export type LiveSync = ReturnType<typeof useLiveSync>;

// OlderCopy is an edit this browser kept, on branch, of a file the page already shows other changes to
export type OlderCopy = {path: string; branch: string; file: FileDraft};
type StoredDraft = FileDraft & {kept?: string}; // kept: the path Keep both put it at, which takes it once the server has it

// migrateStored moves edits this browser kept for the repository before Save went live into the changeset: the
// production branch's and the old draft's. Each file leaves the browser's copy once the server took it (forget). A copy
// that differs from what the page shows of the file (the server's newer changes, or another branch's copy moved in)
// stays in the browser as older, until the person keeps both or drops it (dropOlder); one the same, or a delete, goes.
export function migrateStored(repo: string, branches: string[], files: Changeset) {
  const next = {...files};
  const from: Record<string, string[]> = {}; // every branch holding a copy of the path
  const older: OlderCopy[] = [];
  const same: [string, string][] = [];
  for (const b of branches) {
    for (const [p, f] of Object.entries(loadChangeset(changesetKey(repo, b))) as [string, StoredDraft][]) {
      from[p] = [...from[p] ?? [], b];
      const shown = next[p];
      const kept = f.kept ? files[f.kept] : undefined; // Keep both's new file, its answer lost to a reload
      if (kept?.op === 'create' && kept.content === f.content) same.push([p, b]);
      else if (!shown) next[p] = f;
      else if (f.op === 'delete' || (f.op === shown.op && f.content === shown.content)) same.push([p, b]); // nothing to keep beside it
      else older.push({path: p, branch: b, file: f});
    }
  }
  const held = (p: string, b: string) => older.some((o) => o.path === p && o.branch === b);
  function drop(path: string, b: string) {
    const key = changesetKey(repo, b);
    const stored = loadChangeset(key);
    delete stored[path];
    saveChangeset(key, stored);
    from[path] = (from[path] ?? []).filter((x) => x !== b);
  }
  // forget drops the browser's copies of path, so none comes back once the server's is gone; older ones wait for a pick
  function forget(path: string) {
    for (const b of from[path] ?? []) {
      if (!held(path, b)) drop(path, b);
    }
  }
  function dropOlder(o: OlderCopy) {
    const i = older.findIndex((x) => x.path === o.path && x.branch === o.branch);
    if (i >= 0) older.splice(i, 1);
    drop(o.path, o.branch);
  }
  function keptAs(o: OlderCopy, path: string) {
    const key = changesetKey(repo, o.branch);
    const stored = loadChangeset(key) as Record<string, StoredDraft>;
    if (!stored[o.path]) return;
    stored[o.path] = {...stored[o.path], kept: path};
    saveChangeset(key, stored);
  }
  for (const [p, b] of same) drop(p, b);
  return {files: next, forget, older: [...older], dropOlder, keptAs};
}

// copyPath is the nth name tried for a second copy of p beside it: build.yaml becomes build-browser-copy.yaml, then -2
export function copyPath(p: string, n: number): string {
  const ext = /\.ya?ml$/.exec(p)?.[0] ?? '';
  return `${p.slice(0, p.length - ext.length)}-browser-copy${n > 1 ? `-${n}` : ''}${ext}`;
}

export type HeadMoved = {head: string; files: {path: string; content: string; blob?: string; gone?: boolean; folder?: boolean}[]};

// resolveMoved applies a pick for each file production changed under a Save: mine is rewritten on production's new head,
// the live one drops mine. It answers the files, the paths whose rows change, and whether anything was dropped.
export function resolveMoved(files: Changeset, m: HeadMoved, picks: Record<string, 'mine' | 'live'>) {
  const next = {...files};
  const touched: string[] = [];
  let dropped = false;
  for (const mf of m.files) {
    const p = next[mf.path] ? mf.path : Object.keys(next).find((k) => next[k].from === mf.path);
    if (!p) continue;
    touched.push(p);
    const f = next[p];
    if (picks[mf.path] === 'live' || (mf.gone && f.op === 'delete')) {
      delete next[p];
      dropped = true;
    } else if (mf.gone) {
      next[p] = {...f, op: 'create', from: undefined, blob: '', original: ''};
    } else if (mf.path === p) {
      if (f.op === 'rename' && f.from) { // the new name is taken now: mine replaces that file, and the old name still goes
        const src = m.files.find((x) => x.path === f.from);
        if (!src?.gone) {
          next[f.from] = {op: 'delete', content: '', original: src?.content ?? f.original, blob: src?.blob ?? f.blob, count: 1};
          touched.push(f.from);
        }
      }
      next[p] = {...f, op: f.op === 'delete' ? 'delete' : 'update', from: undefined, blob: mf.blob ?? '', original: mf.content};
    } else {
      next[p] = {...f, blob: mf.blob ?? ''}; // a rename whose source moved: still from there
    }
  }
  return {files: next, touched, dropped};
}

// toastKey keeps what a Save, Undo or take-back says across the reload that shows its outcome
const toastKey = (repo: string) => `pb-live-toast:${repo}`;
export type NextPushRepo = {repo: string; branch: string};
export type LiveToast = {
  kind: 'saved' | 'undo_waiting' | 'note'; version?: number; previous?: number; commit?: string; url?: string; text?: string;
  next_push?: string; next_push_in?: NextPushRepo[]; // the pipeline repository's own branch, and linking code repositories'
};
// byBranch groups code repositories by the branch whose next push runs the pipeline, so the toast says each branch once
export function byBranch(list: NextPushRepo[]): {branch: string; repos: string[]}[] {
  const groups = new Map<string, string[]>();
  for (const r of list) groups.set(r.branch, [...groups.get(r.branch) ?? [], r.repo]);
  return Array.from(groups, ([branch, repos]) => ({branch, repos}));
}
// listed names the first five, then how many more
export function listed(names: string[], andMore: string): string {
  const shown = names.slice(0, 5).join(', ');
  return names.length > 5 ? format(andMore, shown, names.length - 5) : shown;
}
export function keepToast(repo: string, t: LiveToast) {
  try {
    sessionStorage.setItem(toastKey(repo), JSON.stringify(t));
  } catch {} // the page then just doesn't say it after the reload
}
export function takeToast(repo: string): LiveToast | null {
  try {
    const v = sessionStorage.getItem(toastKey(repo));
    sessionStorage.removeItem(toastKey(repo));
    return v ? JSON.parse(v) : null;
  } catch {
    return null;
  }
}
