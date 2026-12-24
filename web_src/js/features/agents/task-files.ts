import {shallowRef, watch} from 'vue';
import {GET} from '../../modules/fetch.ts';
import {localUserSettings} from '../../modules/user-settings.ts';
import {pathEscapeSegments} from '../../utils/url.ts';
import {filterRepoFilesWeighted} from '../repo-findfile.ts';
import type {DiffFile, GitBranch, GitFiles, TaskDiff} from './task-git.ts';
import type {SvgName} from '../../svg.ts';

// The task page's Files tab: the tree of the commit `/git`
// names in `files`, read a folder at a time from `<task>/git/files`, with the marks of the diff Changes loaded.

export type FileNode = {
  entryName: string,
  entryMode: 'blob' | 'exec' | 'tree' | 'commit' | 'symlink' | 'unknown',
  entryIcon: string,
  entryIconOpen?: string,
  fullPath: string,
  submoduleUrl?: string,
  changed?: number, // a project's: unix seconds of its last change
  children?: FileNode[],
  more?: number,
};
export type TaskFolder = {sha: string, path: string, fileTreeNodes: FileNode[] | null, more: number, incomplete?: boolean, renderedIconPool?: Record<string, string>};
export type TaskFileList = {sha: string, files: string[], links?: string[], more: number};
export type FileNames = {files: string[], links: Set<string>}; // every file of a commit, and which of them are links

export const folderPage = 1000; // the server's entries of a folder an answer gives
export const maxOpen = 200; // the folders an answer opens

// a folder as read so far: its entries in the server's order, and where its next page starts
export type CachedFolder = {nodes: FileNode[], next: number, more: number};
export type FolderCache = ReadonlyMap<string, CachedFolder>;

const collator = new Intl.Collator('en', {numeric: true}); // as base.NaturalSortCompare
const isDirMode = (mode: string) => mode === 'tree' || mode === 'commit'; // git.Entries.CustomSort puts submodules with folders
export function compareEntries(a: {name: string, dir: boolean}, b: {name: string, dir: boolean}): number {
  if (a.dir !== b.dir) return a.dir ? -1 : 1;
  return collator.compare(a.name, b.name);
}
const nodeKey = (n: FileNode) => ({name: n.entryName, dir: isDirMode(n.entryMode)});

const parentOf = (path: string) => path.slice(0, Math.max(0, path.lastIndexOf('/')));
const baseOf = (path: string) => path.slice(path.lastIndexOf('/') + 1);

// foldersOf is every folder a path is in, the top first
export function foldersOf(path: string): string[] {
  const out: string[] = [];
  for (let i = path.indexOf('/'); i >= 0; i = path.indexOf('/', i + 1)) out.push(path.slice(0, i));
  return out;
}

export type Marks = {byPath: ReadonlyMap<string, DiffFile>, deleted: DiffFile[], changedFolders: ReadonlySet<string>, cut: boolean};
export const noMarks: Marks = {byPath: new Map(), deleted: [], changedFolders: new Set(), cut: false};

// fileMarks are the diff's marks for the tree at sha, none when the diff is of another head. A same-files chat's
// latest save marks the project's files by path also once others saved after it, with no deleted rows: a path it
// deleted may be back.
export function fileMarks(diff: TaskDiff | null, sha: string, sameFiles = false): Marks {
  if (!diff || !sha) return noMarks;
  const here = diff.head_sha === sha;
  if (!here && !sameFiles) return noMarks;
  const byPath = new Map<string, DiffFile>();
  const deleted: DiffFile[] = [];
  const changedFolders = new Set<string>();
  for (const f of diff.files) {
    if (f.status === 'deleted' && !here) continue;
    if (f.status === 'deleted') deleted.push(f);
    else byPath.set(f.path, f);
    for (const d of foldersOf(f.path)) changedFolders.add(d);
  }
  return {byPath, deleted, changedFolders, cut: diff.more > 0};
}

// leafFolders are the deepest of the open folders, which the server opens with every folder on their way
export function leafFolders(open: Iterable<string>, limit = maxOpen): string[] {
  const all = [...open].sort();
  return all.filter((p) => all.every((q) => !q.startsWith(`${p}/`))).slice(0, limit);
}

function union(old: FileNode[], add: FileNode[]): FileNode[] {
  const byPath = new Map(old.map((n) => [n.fullPath, n]));
  for (const n of add) byPath.set(n.fullPath, n.children || !byPath.get(n.fullPath)?.children ? n : {...n, children: byPath.get(n.fullPath)!.children, more: byPath.get(n.fullPath)!.more});
  return byPath.values().toArray().sort((a, b) => compareEntries(nodeKey(a), nodeKey(b)));
}

// mergeFolder puts an answer for path read from skip into the cache, with every opened folder it carries
export function mergeFolder(cache: FolderCache, path: string, skip: number, nodes: FileNode[], more: number): Map<string, CachedFolder> {
  const out = new Map(cache);
  const put = (dir: string, from: number, list: FileNode[], left: number) => {
    const had = from > 0 ? out.get(dir) : undefined; // a next page adds to what the folder had
    out.set(dir, {nodes: union(had?.nodes ?? [], list), next: from + folderPage, more: left});
    for (const n of list) {
      if (n.children) put(n.fullPath, 0, n.children, n.more ?? 0);
    }
  };
  put(path, skip, nodes, more);
  return out;
}

export type TreeRow = {
  kind: 'dir' | 'file' | 'more' | 'loading',
  path: string, // a more or loading row: its folder's
  name: string,
  depth: number,
  node?: FileNode,
  mark?: DiffFile,
  changed?: boolean, // a folder holding a change: the blue dot
  gone?: boolean, // deleted in the task, put back at its old place
  more?: number,
};

type Entry = {name: string, path: string, dir: boolean, folder: boolean, node?: FileNode, gone?: boolean, mark?: DiffFile}; // dir: sorts with folders, as a submodule does

// treeRows are the rows the open folders show, deleted files and folders put back at their places
export function treeRows(cache: FolderCache, open: ReadonlySet<string>, marks: Marks): TreeRow[] {
  const gone = new Map<string, Entry[]>(); // folder → its deleted files and the folders only they keep
  const addGone = (e: Entry) => {
    const dir = parentOf(e.path);
    const list = gone.get(dir) ?? [];
    if (list.every((x) => x.path !== e.path)) list.push(e);
    gone.set(dir, list);
  };
  for (const f of marks.deleted) {
    addGone({name: baseOf(f.path), path: f.path, dir: false, folder: false, gone: true, mark: f});
    for (const d of foldersOf(f.path)) addGone({name: baseOf(d), path: d, dir: true, folder: true, gone: true});
  }
  const rows: TreeRow[] = [];
  const walk = (dir: string, depth: number) => {
    const folder = cache.get(dir);
    const real: Entry[] = (folder?.nodes ?? []).map((n) => ({name: n.entryName, path: n.fullPath, dir: isDirMode(n.entryMode), folder: n.entryMode === 'tree', node: n}));
    const taken = new Set(real.map((e) => e.path));
    const entries = [...real, ...(gone.get(dir) ?? []).filter((e) => !taken.has(e.path))].sort(compareEntries);
    for (const e of entries) {
      if (e.folder) {
        const isOpen = open.has(e.path);
        rows.push({kind: 'dir', path: e.path, name: e.name, depth, node: e.node, changed: marks.changedFolders.has(e.path), gone: e.gone});
        if (!isOpen) continue;
        if (e.node?.entryMode === 'tree' && !cache.has(e.path)) rows.push({kind: 'loading', path: e.path, name: '', depth: depth + 1});
        else walk(e.path, depth + 1);
      } else {
        rows.push({kind: 'file', path: e.path, name: e.name, depth, node: e.node, mark: e.mark ?? marks.byPath.get(e.path), gone: e.gone});
      }
    }
    if (folder?.more) rows.push({kind: 'more', path: dir, name: '', depth, more: folder.more});
  };
  walk('', 0);
  return rows;
}

// missingFolders are the open folders whose folder above is read and lists them, but which aren't read themselves
export function missingFolders(cache: FolderCache, open: ReadonlySet<string>): string[] {
  return [...open].filter((p) => !cache.has(p) && cache.get(parentOf(p))?.nodes.some((n) => n.fullPath === p && n.entryMode === 'tree')).sort();
}

export type FilterPart = {text: string, match: boolean, dir: boolean};
export type FilterRow = {path: string, parts: FilterPart[], mark?: DiffFile, gone?: boolean};

// filterRows are the files whose path matches query as Go to file matches it, deleted ones too, best first, each
// path in pieces: matched or not, in the folder or the name
export function filterRows(names: readonly string[], marks: Marks, query: string): FilterRow[] {
  const deleted = new Map(marks.deleted.map((f) => [f.path, f]));
  const known = new Set(names);
  const all = [...names, ...deleted.keys().filter((p) => !known.has(p))];
  return filterRepoFilesWeighted(all, query).map(({matchResult}) => {
    const path = matchResult.join('');
    const dirEnd = path.lastIndexOf('/') + 1;
    const parts: FilterPart[] = [];
    let at = 0;
    for (const [i, piece] of matchResult.entries()) {
      const cut = Math.min(Math.max(dirEnd - at, 0), piece.length); // a piece may cross the folder's end
      if (cut) parts.push({text: piece.slice(0, cut), match: i % 2 === 1, dir: true});
      if (cut < piece.length) parts.push({text: piece.slice(cut), match: i % 2 === 1, dir: false});
      at += piece.length;
    }
    const gone = deleted.has(path) && !known.has(path); // a real file again shows as the real one, as in the tree
    return {path, parts, mark: gone ? deleted.get(path) : marks.byPath.get(path), gone};
  });
}

export type AsOf = {kind: 'start', name: string} | {kind: 'state', state: string} | {kind: 'working' | 'pushed', at?: string};

// asOfLine is what the line under the filter says the tree is
export function asOfLine(files: GitFiles, branch: GitBranch | null, working: boolean): AsOf {
  if (files.of === 'base') return {kind: 'start', name: files.name};
  if (branch && branch.state !== 'ok') return {kind: 'state', state: branch.state};
  return {kind: working ? 'working' : 'pushed', at: files.pushed_at};
}

export type FilesView = {sha: string, cache: FolderCache, failed: boolean};
type ReaderOptions = {
  url: string, // the task's page, whose git/files routes answer
  folderUrl?: string, // else <url>/git/files: a project page's own read, its state in its query
  listUrl?: string, // else <url>/git/files/list
  onView: (view: FilesView) => void,
  onStale: () => void, // the commit moved: the git answer that follows names the new one
  addIcons?: (pool: Record<string, string>) => void,
  get?: (url: string) => Promise<Response>,
};

// withQuery adds q to a url that may have a query already
export const withQuery = (url: string, q: URLSearchParams) => `${url}${url.includes('?') ? '&' : '?'}${q}`;

// fileLink is the page of path under a tree's page whose address may end in a query, as a project's Files page does
export function fileLink(base: string, path: string): string {
  const at = base.indexOf('?');
  const [page, query] = at < 0 ? [base, ''] : [base.slice(0, at), base.slice(at)];
  return `${page.replace(/\/$/, '')}/${pathEscapeSegments(path)}${query}`;
}

class Stale extends Error {}
class Superseded extends Error {}

// FilesReader reads the tree of one commit at a time: a read for a newer commit or a later show supersedes every
// answer still on its way, so the shown tree is always one commit's
export class FilesReader {
  private opts: ReaderOptions;
  private gen = 0;
  private view: FilesView = {sha: '', cache: new Map(), failed: false};
  private names: {sha: string, list: FileNames, done: boolean} | null = null;
  private namesRead: Promise<FileNames> | null = null;
  private target = ''; // the commit the read on its way is for
  private running: Promise<void> | null = null;
  dirty = false; // a read was refused as stale, so the next git answer reads again, even naming the same commit

  constructor(opts: ReaderOptions) {
    this.opts = opts;
  }

  get shown(): FilesView {
    return this.view;
  }

  private async read<T>(gen: number, url: string): Promise<T> {
    const resp = await (this.opts.get ?? GET)(url);
    if (gen !== this.gen) throw new Superseded();
    if (resp.status === 409) {
      let refusal: {error?: string} = {};
      try {
        refusal = await resp.json();
      } catch {} // no body: not stale
      if (refusal.error === 'stale') throw new Stale();
    }
    if (!resp.ok) throw new Error(`files: ${resp.status}`);
    const body = await resp.json();
    if (gen !== this.gen) throw new Superseded();
    return body;
  }

  private async folder(gen: number, sha: string, path: string, skip: number, open: string[] = []): Promise<(cache: FolderCache) => Map<string, CachedFolder>> {
    const q = new URLSearchParams({sha, path, skip: String(skip)});
    for (const o of open) q.append('open', o);
    const body = await this.read<TaskFolder>(gen, withQuery(this.opts.folderUrl ?? `${this.opts.url}/git/files`, q));
    if (body.renderedIconPool) this.opts.addIcons?.(body.renderedIconPool);
    return (cache) => mergeFolder(cache, path, skip, body.fileTreeNodes ?? [], body.more); // into the cache as it is when the answer lands
  }

  private settle(err: unknown) {
    if (err instanceof Superseded) return;
    if (err instanceof Stale) {
      this.dirty = true;
      this.opts.onStale();
      return;
    }
    this.view = {...this.view, failed: true};
    this.opts.onView(this.view);
  }

  // show reads the tree at sha with the open folders open and as many pages of each folder as the shown tree had,
  // then shows it in one go, so a refresh keeps the tree's length and where it was scrolled; a read of the same
  // commit already on its way answers for it, so git answers coming faster than a slow read don't keep restarting it
  show(sha: string, open: ReadonlySet<string>): Promise<void> {
    if (this.running && this.target === sha && !this.dirty) return this.running;
    this.target = sha;
    this.running = this.showNow(sha, open);
    return this.running;
  }

  private async showNow(sha: string, open: ReadonlySet<string>) {
    const gen = ++this.gen;
    this.dirty = false;
    if (this.names?.sha !== sha) {
      this.names = null;
      this.namesRead = null;
    }
    const before = this.view.cache;
    try {
      let cache = (await this.folder(gen, sha, '', 0, leafFolders(open)))(new Map());
      for (let missing = missingFolders(cache, open); missing.length; missing = missingFolders(cache, open)) {
        for (const p of missing) cache = (await this.folder(gen, sha, p, 0))(cache);
      }
      for (const [path, had] of before) { // the pages read before, past the first
        for (let got = cache.get(path); got?.more && got.next < had.next; got = cache.get(path)) cache = (await this.folder(gen, sha, path, got.next))(cache);
      }
      this.view = {sha, cache, failed: false};
      this.opts.onView(this.view);
    } catch (err) {
      this.settle(err);
    } finally {
      if (gen === this.gen) this.running = null;
    }
  }

  // open reads a folder of the shown tree that isn't read yet, and more its next page
  async open(path: string, more = false) {
    const {sha, cache} = this.view;
    const gen = this.gen;
    const next = cache.get(path)?.next ?? 0;
    if (!sha || (!more && cache.has(path))) return;
    try {
      const merge = await this.folder(gen, sha, path, more ? next : 0);
      if (this.view.sha !== sha) return;
      this.view = {...this.view, cache: merge(this.view.cache)};
      this.opts.onView(this.view);
    } catch (err) {
      this.settle(err);
    }
  }

  // fileNames are every file's path of the shown tree, read once for the filter
  fileNames(): Promise<FileNames> {
    const sha = this.view.sha;
    if (this.names?.sha === sha && this.names.done) return Promise.resolve(this.names.list);
    if (this.namesRead && this.names?.sha === sha) return this.namesRead;
    const gen = this.gen;
    this.names = {sha, list: {files: [], links: new Set()}, done: false};
    const names = this.names;
    this.namesRead = (async () => {
      try {
        for (let skip = 0; ;) {
          const page = await this.read<TaskFileList>(gen, withQuery(this.opts.listUrl ?? `${this.opts.url}/git/files/list`, new URLSearchParams({sha, skip: String(skip)})));
          names.list.files.push(...page.files);
          for (const l of page.links ?? []) names.list.links.add(l);
          if (!page.more) break;
          skip += page.files.length;
        }
      } catch (err) {
        if (this.names === names) {
          this.names = null;
          this.namesRead = null;
        }
        if (!(err instanceof Superseded)) this.settle(err);
        throw err;
      }
      names.done = true;
      return names.list;
    })();
    return this.namesRead;
  }
}

// One file of the commit Files shows, as `<task>/git/files/rows` answers it.
export type TaskFile = {
  sha: string, path: string, kind: 'text' | 'image' | 'binary' | 'too_large' | 'lfs' | 'link', size: number,
  lines?: number, rows?: string[], truncated?: boolean, target?: string, raw_url: string,
};
export type FileAnswer = {file: TaskFile} | {refused: 'stale' | 'not_found' | 'failed'};

// FileReader reads the open file: a read for another commit or file supersedes the one on its way, whose answer is
// dropped (null)
export class FileReader {
  private gen = 0;
  private rowsUrl: string;
  private get: (url: string) => Promise<Response>;

  // rowsUrl is a project page's own file read, else the task's <url>/git/files/rows
  constructor(url: string, get: (url: string) => Promise<Response> = GET, rowsUrl = `${url}/git/files/rows`) {
    this.rowsUrl = rowsUrl;
    this.get = get;
  }

  async read(sha: string, path: string): Promise<FileAnswer | null> {
    const gen = ++this.gen;
    let answer: FileAnswer;
    try {
      const resp = await this.get(withQuery(this.rowsUrl, new URLSearchParams({sha, path})));
      if (resp.ok) {
        answer = {file: await resp.json()};
      } else {
        let refusal: {error?: string} = {};
        try {
          refusal = await resp.json();
        } catch {} // no body: a failure
        answer = {refused: refusal.error === 'stale' || refusal.error === 'not_found' ? refusal.error : 'failed'};
      }
    } catch {
      answer = {refused: 'failed'};
    }
    return gen === this.gen ? answer : null;
  }

  drop() { // a closed file's answer on its way is no longer wanted
    this.gen++;
  }
}

// The lines an open file's task added, asked only when they
// mark something: an added file is all new, which its mark says
export const marksLines = (mark: DiffFile | null): mark is DiffFile => Boolean(mark && mark.status !== 'added' && mark.status !== 'deleted' &&
  !mark.binary && !mark.submodule && mark.additions > 0);
export type ChangedLines = {sha: string, path: string, ignoreSpace: boolean, lines: ReadonlySet<number>};

// Changes' Hide whitespace toggle, kept per browser, which the bars follow as its counts do
export const diffIgnoreSpace = shallowRef(localUserSettings.getBoolean('agents-diff-whitespace'));
watch(diffIgnoreSpace, (v) => localUserSettings.setBoolean('agents-diff-whitespace', v));

// ChangedReader reads them as `<task>/git/diff/changed` answers, a newer read dropping the one on its way (null)
export class ChangedReader {
  private gen = 0;
  private url: string;
  private get: (url: string) => Promise<Response>;

  constructor(url: string, get: (url: string) => Promise<Response> = GET) {
    this.url = url;
    this.get = get;
  }

  async read(sha: string, path: string, ignoreSpace: boolean): Promise<ChangedLines | 'stale' | 'failed' | null> {
    const gen = ++this.gen;
    let answer: ChangedLines | 'stale' | 'failed' = 'failed';
    try {
      const resp = await this.get(`${this.url}/git/diff/changed?${new URLSearchParams({sha, path, ...(ignoreSpace && {whitespace: 'ignore'})})}`);
      const body = await resp.json();
      if (resp.ok) {
        const lines = new Set<number>();
        for (const [first, last] of body.lines as Array<[number, number]>) {
          for (let n = first; n <= last; n++) lines.add(n);
        }
        answer = {sha: body.head_sha, path: body.path, ignoreSpace, lines};
      } else if (body.error === 'stale') {
        answer = 'stale';
      }
    } catch {} // no answer or no body: a failure
    return gen === this.gen ? answer : null;
  }

  drop() {
    this.gen++;
  }
}

// the code view's page of the tree the shown commit is of: the branch while the branch's head is the commit, the start
// branch before a task branch (unless it's the upstream's copy), else the commit itself
export function codeViewBase(repoLink: string, files: GitFiles, branch: GitBranch | null): string {
  if (files.url) return files.url; // a project's own Files page of the state
  if (files.of === 'branch' && branch?.state === 'ok' && branch.head_sha === files.sha) return branch.url;
  if (files.of === 'base' && !files.upstream) return `${repoLink}/src/branch/${pathEscapeSegments(files.name)}`;
  return `${repoLink}/src/commit/${files.sha}`;
}

const statusIcons: Record<string, {icon: SvgName, color: string}> = {
  added: {icon: 'octicon-diff-added', color: 'tw-text-green'},
  deleted: {icon: 'octicon-diff-removed', color: 'tw-text-red'},
  renamed: {icon: 'octicon-diff-renamed', color: 'tw-text-yellow'},
  copied: {icon: 'octicon-diff-renamed', color: 'tw-text-yellow'},
};
const modifiedIcon: {icon: SvgName, color: string} = {icon: 'octicon-diff-modified', color: 'tw-text-blue'};
export const statusIcon = (f: DiffFile) => statusIcons[f.status] ?? modifiedIcon;

// Edit on a file: the web editor on the task's branch, which
// `/git` offers only to who may commit there; none for a file the editor can't take (a deleted one, a submodule, a
// link, or a file known not to be text), and off while a turn is queued or running, since the agent's next push has to
// be a fast-forward of the branch.
export type FileEdit = {url: string, off: boolean};
export function fileEdit(editUrl: string | undefined, path: string, working: boolean, editable = true): FileEdit | null {
  if (!editUrl || !editable) return null;
  return {url: `${editUrl}${pathEscapeSegments(path)}`, off: working};
}

// editsMode says whether the web editor takes an entry of this mode, a file and not a link or submodule; unknown, as a
// filter match the tree hasn't read, is up to `unknown` (the editor says why it can't edit one)
export const editsMode = (mode: string | undefined, unknown = false) => (mode ? mode === 'blob' || mode === 'exec' : unknown);

// modeIn is a path's entry mode as the tree read its folder, if it did
export const modeIn = (cache: FolderCache, path: string) => cache.get(parentOf(path))?.nodes.find((n) => n.fullPath === path)?.entryMode;

// a filter match's folder may be unread, so the file-name list's links stand in for the tree
export const foundMode = (cache: FolderCache, links: ReadonlySet<string>, path: string) => modeIn(cache, path) ?? (links.has(path) ? 'symlink' : undefined);

// the web editor would open a link as its target's text, and a commit there may not keep it a link
export const changeEdits = (f: DiffFile) => f.status !== 'deleted' && !f.binary && !f.submodule && !f.link;

// withLine is the reply box with text under what is there, never dropping it, as Ask about this file and the other
// buttons that fill it put it
export const withLine = (draft: string, text: string) => (draft.trim() ? `${draft.trimEnd()}\n${text}` : text);
