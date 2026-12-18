import type {ModelGroup} from '../features/agents/model-choices.ts';

// A pipeline file's draft, shared by its pages until it's proposed.
export type Draft = {
  original: string; // the file as the draft started from it, '' for a new file
  content: string;
  count: number; // edits since it started
  blob: string; // the file's blob when it started, '' for a new file; a page that sees another one has a stale draft
};

// FileDraft is one file of a branch's changeset by its path: a new file, a change to one on the branch, one renamed
// from another path, or one deleted.
export type FileDraft = Draft & {op: 'create' | 'update' | 'rename' | 'delete'; from?: string; node?: NodeMeta; server?: ServerMeta};
export type FileEntry = {op: FileDraft['op']; from?: string; content: string; original?: string; blob?: string; node?: NodeMeta; server?: ServerMeta};
// NodeMeta is a node file draft as the server read it: its kind, title and whether it validates
export type NodeMeta = {kind?: string; title: string; valid: boolean};
// ServerMeta is an MCP server file draft as the server read it: its description, or why it doesn't parse
export type ServerMeta = {description?: string; problem?: string};
export type Changeset = Record<string, FileDraft>; // by path

export const changesetKey = (repo: string, branch: string) => `pb-drafts:${repo}:${branch}`;

// isNodeFilePath says whether p is a node file: directly in nodes/, named like a job.
export const isNodeFilePath = (p: string) => /^nodes\/[A-Za-z_][A-Za-z0-9_-]*\.ya?ml$/.test(p);
// isMCPServerPath says whether p is an MCP server file: mcp/<server>.yaml.
export const isMCPServerPath = (p: string) => /^mcp\/[a-z0-9][a-z0-9-]*\.yaml$/.test(p);
// isPipelinePath says whether a path the changeset holds is a pipeline file, neither a node nor a server file.
export const isPipelinePath = (p: string) => !isNodeFilePath(p) && !isMCPServerPath(p);

export function loadChangeset(key: string): Changeset {
  try {
    const raw = sessionStorage.getItem(key);
    const files = raw ? (JSON.parse(raw) as {files?: Changeset}).files : null;
    return files && typeof files === 'object' ? files : {};
  } catch {
    return {};
  }
}

// saveChangeset stores the changeset, or drops it once it's empty; false means the browser can't store it.
export function saveChangeset(key: string, files: Changeset): boolean {
  try {
    if (Object.keys(files).length) {
      sessionStorage.setItem(key, JSON.stringify({files}));
    } else {
      sessionStorage.removeItem(key);
    }
    return true;
  } catch {
    return false;
  }
}

// withFile is the changeset with path's draft in it, or without it once it's null or reads as the file again.
export function withFile(files: Changeset, path: string, d: FileDraft | null): Changeset {
  const next = {...files};
  if (d && (d.op !== 'update' || d.content !== d.original)) next[path] = d;
  else delete next[path];
  return next;
}

// changeCount counts a changeset's unsaved changes: each file's edits, and making, renaming or deleting a file as one.
export const changeCount = (files: Changeset) => Object.values(files).reduce((n, f) => n + f.count + (f.op === 'update' ? 0 : 1), 0);

// withEntries is the changeset after a file operation's answer: null removes a file, an entry keeps the edit count of the
// draft it replaces, one more when its content changed.
export function withEntries(files: Changeset, entries: Record<string, FileEntry | null>): Changeset {
  let next = files;
  let moved = Object.entries(entries).reduce((n, [p, e]) => n + (e === null && files[p] ? files[p].count : 0), 0); // a re-keyed file's edits
  for (const [p, e] of Object.entries(entries)) {
    const old = files[p];
    let count = old ? old.count + (old.content === e?.content ? 0 : 1) : Number(e?.op === 'update');
    if (!old && e) [count, moved] = [count + moved, 0];
    const node = e?.node ?? (old?.content === e?.content ? old?.node : undefined); // meta read from other content is stale
    const server = e?.server ?? (old?.content === e?.content ? old?.server : undefined);
    next = withFile(next, p, e && {op: e.op, from: e.from, content: e.content, original: e.original ?? old?.original ?? '', blob: e.blob ?? old?.blob ?? '', count, node, server});
  }
  return next;
}

// settled is the changeset after a proposal of snap: the files proposed as they still are leave, later edits stay.
export function settled(files: Changeset, snap: Changeset): Changeset {
  return Object.fromEntries(Object.entries(files).filter(([p, f]) => !snap[p] || snap[p].content !== f.content || snap[p].op !== f.op || snap[p].from !== f.from));
}

const cmp = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0); // byte order, as the server sorts

// newFileEntries lists a changeset's new and renamed pipeline files as the file list shows them, root first then by folder and
// path, each saying whether it brings its folder's header: the first such file of a folder the list doesn't have.
export function newFileEntries(files: Changeset, listed: (folder: string) => boolean) {
  const seen = new Set<string>();
  return Object.keys(files).filter((p) => (files[p].op === 'create' || files[p].op === 'rename') && isPipelinePath(p)).map((path) => {
    const i = path.lastIndexOf('/');
    return {path, folder: i < 0 ? '' : path.slice(0, i), base: path.slice(i + 1), from: files[path].from ?? ''};
  }).sort((a, b) => cmp(a.folder, b.folder) || cmp(a.path, b.path)).map((e) => {
    const header = e.folder !== '' && !seen.has(e.folder) && !listed(e.folder);
    seen.add(e.folder);
    return {...e, header};
  });
}

export const nodeKinds = ['agent', 'prompt', 'tool'];

export type PaletteEntry = {kind: string; name: string; description: string; off?: string; base?: string; uses?: string; title?: string};

// paletteNodes merges + Add node's node files at the commit with the changeset's: deleted and renamed-away ones go,
// new and changed ones take the kind the server read from their draft, and ones that don't validate go, in kind order
// and then by name.
export function paletteNodes(committed: PaletteEntry[], files: Changeset, describe: (path: string, base: string) => string): PaletteEntry[] {
  const byPath = new Map(committed.map((e) => [e.uses!.slice(2), e]));
  for (const [p, f] of Object.entries(files)) {
    if (f.op === 'delete') byPath.delete(p);
    if (f.from) byPath.delete(f.from);
  }
  for (const [p, f] of Object.entries(files)) {
    if (f.op === 'delete' || !isNodeFilePath(p)) continue;
    if (!f.node?.valid || !f.node.kind) {
      byPath.delete(p);
      continue;
    }
    const base = f.node.kind;
    const name = p.slice('nodes/'.length).replace(/\.ya?ml$/, '');
    byPath.set(p, {...byPath.get(p), kind: 'custom', base, name, uses: `./${p}`, description: describe(p, base)});
  }
  return byPath.values().toArray().sort((a, b) => nodeKinds.indexOf(a.base!) - nodeKinds.indexOf(b.base!) || cmp(a.name, b.name));
}

export type NodeRow = {path: string; kind?: string; broken?: boolean};

// nodeSummary is the line under Your nodes for the node files read at the commit (total of them in nodes/) with the
// changeset on top, as the server writes it: counts by kind, broken ones, and how many of how many are read.
export function nodeSummary(committed: NodeRow[], total: number, files: Changeset, t: Record<string, string>): string {
  const rows = new Map(committed.map((r) => [r.path, r]));
  let count = total;
  for (const [p, f] of Object.entries(files)) {
    if (f.from && isNodeFilePath(f.from)) {
      rows.delete(f.from);
      count--;
    }
    if (!isNodeFilePath(p)) continue;
    if (f.op === 'delete') {
      rows.delete(p);
      count--;
      continue;
    }
    if (f.op === 'create' || f.op === 'rename') count++;
    rows.set(p, {path: p, kind: f.node?.kind, broken: !f.node?.valid});
  }
  const parts: string[] = [];
  const counts = nodeKinds.map((k) => [k, rows.values().filter((r) => !r.broken && r.kind === k).toArray().length] as const).filter(([, n]) => n > 0);
  if (counts.length) parts.push(format(t.node_counts, counts.map(([k, n]) => format(t[`node_count_${k}_${n === 1 ? '1' : 'n'}`], n)).join(' · ')));
  const broken = rows.values().filter((r) => r.broken).toArray().length;
  if (broken) parts.push(format(t.node_broken, broken));
  if (rows.size < count) parts.push(format(t.node_first, rows.size, count));
  return parts.join(' · ');
}

// applied is the draft after a successful edit: one more change, or none once the file reads as it started.
export function applied<T extends Draft>(draft: T, content: string, ops: number): T {
  return {...draft, content, count: content === draft.original ? 0 : draft.count + ops};
}

// timeoutMinutes reads the Timeout field ("30 min", "30") as timeout-minutes; '' clears it, null is not a number.
export function timeoutMinutes(s: string): string | null {
  const t = s.trim();
  if (!t) return '';
  const m = /^(\d+)\s*(?:min|m)?$/i.exec(t);
  return m ? String(Number(m[1])) : null;
}

// insertAt puts text into a field's value at the cursor.
export function insertAt(value: string, start: number, end: number, text: string): string {
  return value.slice(0, start) + text + value.slice(end);
}

const outputLine = /^([A-Za-z_][A-Za-z0-9_-]*)\s*:\s*(\S.*)$/; // as pipeline.OutputLines

// outputRows reads an outputs input, one "name: type" per line; ok is false when a line isn't one, so it stays text.
export function outputRows(text: string): {rows: [string, string][]; ok: boolean} {
  const rows: [string, string][] = [];
  for (const raw of text.split('\n')) {
    const line = raw.trim();
    if (!line) continue;
    const m = outputLine.exec(line);
    if (!m) return {rows: [], ok: false};
    rows.push([m[1], m[2].trim()]);
  }
  return {rows, ok: true};
}

export const outputsText = (rows: [string, string][]) => rows.filter(([name]) => name).map(([name, type]) => `${name}: ${type}`).join('\n');

// listItems reads a comma-separated input, as the tools and approvers inputs are written.
export const listItems = (s: string) => s.split(',').map((x) => x.trim()).filter(Boolean);

// durationLabel shows "24h" as "24 h" and "20m" as "20 min"; anything else as written.
export function durationLabel(s: string): string {
  const m = /^(\d+)(h|m|s)$/.exec(s.trim());
  if (!m) return s;
  return `${m[1]} ${m[2] === 'm' ? 'min' : m[2]}`;
}

// durationValue reads a typed duration back: "24 h" → "24h", "20 min" → "20m".
export const durationValue = (s: string) => s.trim().replace(/\s*min$/i, 'm').replace(/\s+/g, '');

export const budgetPresets: [string, string][] = [['10', '5m'], ['30', '20m'], ['60', '45m'], ['100', '1h']];

// budgetOptions are the presets, plus the node's pair when it's none of them.
export function budgetOptions(turns: string, timeout: string): [string, string][] {
  return budgetPresets.some(([n, d]) => n === turns && d === timeout) ? budgetPresets : [...budgetPresets, [turns, timeout]];
}

// usedValues are the ${{ }} values a text reads, each once.
export const usedValues = (text: string) => [...new Set(Array.from(text.matchAll(/\$\{\{\s*(.+?)\s*\}\}/g), (m) => m[1]))];

// fieldLabel shows a tool field's name as a label: "run_id" → "Run id".
export const fieldLabel = (name: string) => (name.charAt(0).toUpperCase() + name.slice(1)).replaceAll('_', ' ');

// format fills a locale string's %s, %d and %[n]s with args, as Go's fmt does for the strings the page uses.
// SecretName is an Actions secret's name "Signs in with" suggests, and whose secret it is: the code repo's or its owner's
export type SecretName = {name: string; from: string};

export function format(s: string, ...args: (string | number)[]): string {
  let next = 0;
  return s.replace(/%\[(\d+)\][sd]|%[sd]/g, (_, n) => String(args[n ? Number(n) - 1 : next++] ?? ''));
}

export type DiffRow = {kind: 'c' | 'a' | 'r' | 'gap' | 'nonl'; text: string};

const noNewline = '\0'; // marks a last line without its newline, so adding or removing the newline changes that line

function diffLines(s: string): string[] {
  if (s === '') return [];
  if (s.endsWith('\n')) return s.slice(0, -1).split('\n');
  const lines = s.split('\n');
  lines[lines.length - 1] += noNewline;
  return lines;
}

// myers is the shortest edit script from a to b as c (same), r (removed from a) and a (added from b), or null past max
// edits, so a large rewrite never shows as a misleading diff.
function myers(a: string[], b: string[], max: number): ('c' | 'a' | 'r')[] | null {
  const n = a.length, m = b.length, off = max + 1;
  const v = new Int32Array(2 * max + 3);
  const trace: Int32Array[] = [];
  for (let d = 0; d <= max; d++) {
    trace.push(v.slice());
    for (let k = -d; k <= d; k += 2) {
      let x = k === -d || (k !== d && v[off + k - 1] < v[off + k + 1]) ? v[off + k + 1] : v[off + k - 1] + 1;
      let y = x - k;
      while (x < n && y < m && a[x] === b[y]) {
        x++;
        y++;
      }
      v[off + k] = x;
      if (x >= n && y >= m) return backtrack(trace, n, m, d, off);
    }
  }
  return null;
}

function backtrack(trace: Int32Array[], n: number, m: number, end: number, off: number): ('c' | 'a' | 'r')[] {
  const ops: ('c' | 'a' | 'r')[] = [];
  let x = n, y = m;
  for (let d = end; d > 0; d--) {
    const v = trace[d];
    const k = x - y;
    const prevK = k === -d || (k !== d && v[off + k - 1] < v[off + k + 1]) ? k + 1 : k - 1;
    const prevX = v[off + prevK], prevY = prevX - prevK;
    while (x > prevX && y > prevY) {
      ops.push('c');
      x--;
      y--;
    }
    ops.push(x === prevX ? 'a' : 'r');
    x = prevX;
    y = prevY;
  }
  while (x > 0 && y > 0) {
    ops.push('c');
    x--;
    y--;
  }
  return ops.reverse();
}

// lineDiff is the change from a to b as unified-diff rows with context lines around each change and a gap row between
// hunks; null when it takes more than max edits.
export function lineDiff(a: string, b: string, context = 3, max = 2000): DiffRow[] | null {
  const al = diffLines(a), bl = diffLines(b);
  const ops = myers(al, bl, max);
  if (!ops) return null;
  const all: DiffRow[] = [];
  let i = 0, j = 0, run: DiffRow[] = [];
  const flush = () => { // removed lines before added ones within a change, as git shows them
    all.push(...run.filter((r) => r.kind === 'r'), ...run.filter((r) => r.kind === 'a'));
    run = [];
  };
  for (const op of ops) {
    if (op === 'c') {
      flush();
      all.push({kind: 'c', text: al[i++]});
      j++;
    } else {
      run.push({kind: op, text: op === 'a' ? bl[j++] : al[i++]});
    }
  }
  flush();
  const near = new Array(all.length).fill(false);
  for (const [idx, row] of all.entries()) {
    if (row.kind === 'c') continue;
    for (let k = Math.max(0, idx - context); k <= Math.min(all.length - 1, idx + context); k++) near[k] = true;
  }
  const rows: DiffRow[] = [];
  let last = -1;
  for (const [idx, row] of all.entries()) {
    if (!near[idx]) continue;
    if (last >= 0 && idx > last + 1) rows.push({kind: 'gap', text: '⋯'});
    last = idx;
    const bare = row.text.endsWith(noNewline);
    rows.push({kind: row.kind, text: bare ? row.text.slice(0, -1) : row.text});
    if (bare && row.kind !== 'c') rows.push({kind: 'nonl', text: ''});
  }
  return rows;
}

// A form field: a registry input, a workflow_call input, a step's with: entry or a node file's runs.with entry, with its value.
export type NodeInput = {
  name: string; description?: string; type: string; required?: boolean; default?: string; choices?: string[]; literal?: boolean; dynamic?: string;
  value: string; set?: boolean; raw?: boolean; from_action?: boolean; tool_field?: boolean; extra?: boolean;
};
export type CondRow = {node: string; output?: string; op: string; value?: string};
export type NodeValue = {expr: string; node?: string; output?: string; direct?: boolean};
export type NodeTool = {name: string; title: string; implemented: boolean};
// NodeMCP is the CI commit's MCP servers, and where a server's tools are listed (its name appended) or why the viewer can't
export type NodeMCP = {servers: {name: string; description?: string; problem?: string}[]; tools_link?: string; off?: string};
// MCPTool is a server's tool as the server lists it for the editor: server.tool, its fields read from its input schema
export type MCPTool = {
  name: string; title?: string; description?: string; write?: boolean; problem?: string; outputs?: string[];
  fields: {name: string; description?: string; type: string; required?: boolean; choices?: string[]}[];
};
// MCPConnectHint is a server signing in with each person's own connection that the viewer hasn't connected
// (services/anorak/mcp_discovery.go)
export type MCPConnectHint = {server: string; url: string; broken?: boolean; ci_repo_id?: number; code_repo_id?: number};
export type MCPList = {loading?: boolean; tools?: MCPTool[]; error?: string; connect?: MCPConnectHint};

// mcpConnectForm is what Connect posts for a hint: the address, and the server file whose app a code repo completes.
export function mcpConnectForm(h: MCPConnectHint): Record<string, string> {
  const form: Record<string, string> = {url: h.url, name: h.server};
  if (h.ci_repo_id) Object.assign(form, {ci_repo_id: String(h.ci_repo_id), server: h.server, code_repo_id: String(h.code_repo_id)});
  return form;
}

// mcpToolLabel is an MCP tool as the pickers name it after its server: its title, else its name with spaces.
export const mcpToolLabel = (name: string, title?: string) => title || name.slice(name.indexOf('.') + 1).replaceAll('_', ' ');
export type NodeModels = Record<string, {models: {id: string; name: string; efforts: string[]; default?: boolean}[]; efforts: string[]; groups?: ModelGroup[]}>;
export type EditOps = Record<string, unknown>[];
// EditFn queues ops built when they reach the queue's front; field is where a refusal shows
export type EditFn = (build: EditOps | (() => EditOps), field?: string, structural?: boolean, need?: string, changes?: number) => Promise<void>;

// nodeInputs reads a kind's own inputs by name, not a tool's fields or the keys neither lists.
export function nodeInputs(inputs: () => NodeInput[]) {
  const inp = (name: string) => inputs().find((i) => i.name === name && !i.tool_field && !i.extra);
  const val = (name: string) => inp(name)?.value ?? '';
  const valOr = (name: string) => val(name) || inp(name)?.default || '';
  const raw = (...names: string[]) => names.some((n) => inp(n)?.raw);
  return {inp, val, valOr, raw};
}
export const removeOp = (name: string) => ({op: 'remove_field', field: `with.${name}`});
// toolSwitchOps picks another tool for a tool node and drops the old tool's fields: an Anorak tool's own fields, or for an
// MCP tool, whose fields the page may not know, every with: key but the node's own inputs
export function toolSwitchOps(inputs: NodeInput[], oldTool: string, tool: string): EditOps {
  const mcp = oldTool.includes('.');
  const old = inputs.filter((i) => i.set && (i.tool_field || (mcp && i.extra)));
  return [...old.map((i) => removeOp(i.name)), {op: 'set_field', field: 'with.tool', value: tool}];
}
// choiceOps sets a select's value, or removes the input at its default, so a file only says what differs
export function choiceOps(i: NodeInput | undefined, name: string, value: string): EditOps {
  if (value !== (i?.default ?? '')) return [{op: 'set_field', field: `with.${name}`, value}];
  return i?.set ? [removeOp(name)] : [];
}

// stepSelectionAfter is which step stays picked once a change to a job's steps applied: the picked step follows a move,
// a copy gets picked, and a removed one hands over to the step that took its place. count is the steps after the change.
export function stepSelectionAfter(kind: 'move' | 'duplicate' | 'remove', selected: number, count: number, index: number, to = 0): number {
  switch (kind) {
    case 'duplicate': return index + 1;
    case 'remove': return Math.max(0, Math.min(selected > index ? selected - 1 : selected, count - 1));
    case 'move':
      if (selected === index) return to;
      if (index < selected && to >= selected) return selected - 1;
      if (index > selected && to <= selected) return selected + 1;
      return selected;
  }
}
