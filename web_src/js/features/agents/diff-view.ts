import type {DiffFile} from './task-git.ts';

// The task page's Changes card reads each file as rows the server renders (escaped and coloured, as Gitea's diff page),
// and lays them out one column or side by side.

export type DiffGap = {last_left: number, last_right: number, left: number, right: number, left_size: number, right_size: number, expand: 'up' | 'down' | 'updown' | 'single'};
export type DiffRow = {kind: 'hunk' | 'add' | 'del' | 'ctx', old?: number, new?: number, html: string, gap?: DiffGap};
export type DiffRows = {path: string, head_sha: string, rows: DiffRow[], truncated?: boolean, binary?: boolean};

// gapLines is how many unchanged lines a gap hides: a tail gap (no hunk under it) ends at the file's last line
export function gapLines(g: DiffGap): number {
  return g.left_size || g.right_size ? g.right - g.last_right - 1 : g.right - g.last_right;
}

// SplitRow is one line of the side-by-side view: the old line left, the new line right, or a hunk across both.
export type SplitRow = {hunk?: DiffRow, left?: DiffRow, right?: DiffRow};

// splitRows pairs a run of deleted lines with the run of added lines right after it, line by line, the shorter side left
// blank; a context line sits on both sides, and a hunk ends any run.
export function splitRows(rows: DiffRow[]): SplitRow[] {
  const out: SplitRow[] = [];
  let dels: DiffRow[] = [], adds: DiffRow[] = [];
  const flush = () => {
    for (let i = 0; i < Math.max(dels.length, adds.length); i++) out.push({left: dels[i], right: adds[i]});
    dels = [];
    adds = [];
  };
  for (const row of rows) {
    if (row.kind === 'del') {
      if (adds.length) flush(); // added lines then deleted ones aren't a pair
      dels.push(row);
    } else if (row.kind === 'add') {
      adds.push(row);
    } else {
      flush();
      out.push(row.kind === 'hunk' ? {hunk: row} : {left: row, right: row});
    }
  }
  flush();
  return out;
}

// TreeRow is a line of the folders view: a folder, which folds, or a file under it.
export type TreeRow = {kind: 'dir', path: string, name: string, depth: number, files: number} | {kind: 'file', file: DiffFile, name: string, depth: number};

type Dir = {dirs: Map<string, Dir>, files: DiffFile[]};

// treeRows are the files as folders, folders first and by name, a folder holding only one folder joined with it
// (services/anorak), and nothing under a folder in folded.
export function treeRows(files: DiffFile[], folded: ReadonlySet<string>): TreeRow[] {
  const root: Dir = {dirs: new Map(), files: []};
  for (const file of files) {
    const parts = file.path.split('/');
    let dir = root;
    for (const part of parts.slice(0, -1)) {
      if (!dir.dirs.has(part)) dir.dirs.set(part, {dirs: new Map(), files: []});
      dir = dir.dirs.get(part)!;
    }
    dir.files.push(file);
  }
  const count = (dir: Dir): number => dir.files.length + dir.dirs.values().reduce((n, d) => n + count(d), 0);
  const out: TreeRow[] = [];
  const walk = (dir: Dir, prefix: string, depth: number) => {
    for (const name of dir.dirs.keys().toArray().sort()) {
      let sub = dir.dirs.get(name)!, joined = name;
      while (!sub.files.length && sub.dirs.size === 1) {
        const [[only, next]] = sub.dirs;
        joined += `/${only}`;
        sub = next;
      }
      const path = prefix + joined;
      out.push({kind: 'dir', path, name: joined, depth, files: count(sub)});
      if (!folded.has(path)) walk(sub, `${path}/`, depth + 1);
    }
    for (const file of [...dir.files].sort((a, b) => a.path.localeCompare(b.path))) {
      out.push({kind: 'file', file, name: file.path.slice(prefix.length), depth});
    }
  };
  walk(root, '', 0);
  return out;
}

// LoadQueue runs at most limit loads at once, each key once until it settles; clear drops the ones not started.
export class LoadQueue {
  private waiting: string[] = [];
  private running = new Set<string>();
  private limit: number;
  private load: (key: string) => Promise<void>;

  constructor(limit: number, load: (key: string) => Promise<void>) {
    this.limit = limit;
    this.load = load;
  }

  add(key: string) {
    if (this.running.has(key) || this.waiting.includes(key)) return;
    this.waiting.push(key);
    this.next();
  }

  clear() {
    this.waiting = [];
  }

  private async run(key: string) {
    try {
      await this.load(key);
    } catch {} // the caller records its own failure
    this.running.delete(key);
    this.next();
  }

  private next() {
    while (this.running.size < this.limit && this.waiting.length) {
      const key = this.waiting.shift()!;
      this.running.add(key);
      this.run(key);
    }
  }
}
