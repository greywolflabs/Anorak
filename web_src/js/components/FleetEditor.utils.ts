import {lineDiff, type Changeset, type DiffRow, type FileDraft} from './PipelineNodeEditor.utils.ts';

export type FleetFinding = {file: string; line?: number; node: string; field: string; message: string};
export type FleetForm = {
  labels: string[] | null; from: string; packages: string[] | null; run: string[] | null; containerfile: string;
  cpu: string; memory: string; lifetime: string; repos: string[] | null; refs: string[] | null; events: string[] | null;
  secrets: string[] | null; cache: string[] | null;
};
// FleetView is a fleet file as the server parsed it: fleet.yaml's counts, or a template's form, with its problems
export type FleetView = {content: string; problems: FleetFinding[] | null; counts?: Record<string, number> | null; form?: FleetForm | null};
export type FleetFile = FleetView & {path: string; blob: string; folder: boolean};

export const fleetFile = 'runners/fleet.yaml';
export const maxPerTemplate = 32;
export const maxTotal = 64;
const templateRE = /^runners\/templates\/([a-z][a-z0-9-]{0,30})\.yaml$/;
const nameRE = /^[a-z][a-z0-9-]{0,30}$/;

// the drafts' own key: a fleet repository is a CI repository, whose pipeline drafts use pb-drafts
export const fleetDraftKey = (repo: string, branch: string) => `fleet-drafts:${repo}:${branch}`;
export const templatePath = (name: string) => `runners/templates/${name}.yaml`;
export const templateName = (path: string) => templateRE.exec(path)?.[1] ?? '';
export const validName = (name: string) => nameRE.test(name);
const labelRE = /^[a-z][a-z0-9.-]{0,30}$/; // runnerfleet's labels: dots too, as in ubuntu-24.04
export const validLabel = (label: string) => labelRE.test(label);
// templateNameFor names a new template after a label, whose dots a name can't have
export const templateNameFor = (label: string) => label.replace(/[^a-z0-9-]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 31).replace(/-+$/, '');

export const countTotal = (counts: Record<string, number>) => Object.values(counts).reduce((n, c) => n + c, 0);

// canCount says whether name may take n runners: 0 to 32 each, 64 in all
export function canCount(counts: Record<string, number>, name: string, n: number): boolean {
  if (n < 0 || n > maxPerTemplate) return false;
  return countTotal({...counts, [name]: n}) <= maxTotal;
}

// countOrder is the templates in fleet.yaml's order, as its top-level keys are written
export function countOrder(content: string): string[] {
  const names: string[] = [];
  for (const line of content.split('\n')) {
    const m = /^([a-z][a-z0-9-]*)\s*:/.exec(line);
    if (m && !names.includes(m[1])) names.push(m[1]);
  }
  return names;
}

// cardOrder is fleet.yaml's order, then the templates it doesn't name by name
export function cardOrder(templates: string[], fleetContent: string): string[] {
  const order = countOrder(fleetContent).filter((n) => templates.includes(n));
  return [...order, ...templates.filter((n) => !order.includes(n)).sort()];
}

// changedFiles is the drafts' paths, fleet.yaml first
export function changedFiles(drafts: Changeset): string[] {
  return Object.keys(drafts).sort((a, b) => Number(b === fleetFile) - Number(a === fleetFile) || (a < b ? -1 : a > b ? 1 : 0));
}

// tryLink opens the Status tab's Try dialog on a proposal's branch and its first changed template that it keeps
export function tryLink(statusLink: string, branch: string, drafts: Changeset): string {
  const template = changedFiles(drafts).map((p) => drafts[p].op === 'delete' ? '' : templateName(p)).find(Boolean);
  const q = new URLSearchParams({try: branch});
  if (template) q.set('template', template);
  return `${statusLink}?${q}`;
}

// withDraft is the drafts after path took content: create for a file the branch doesn't have, update else; null drops
// it, and so does content equal to the branch's
export function withDraft(drafts: Changeset, path: string, content: string | null, head: FleetFile | undefined): Changeset {
  const next = {...drafts};
  const old = drafts[path];
  if (content === null) {
    if (head) next[path] = {op: 'delete', original: head.content, content: '', count: (old?.count ?? 0) + 1, blob: head.blob};
    else delete next[path];
    return next;
  }
  if (content === head?.content) {
    delete next[path];
    return next;
  }
  next[path] = {op: head ? 'update' : 'create', original: head?.content ?? '', content, count: (old?.count ?? 0) + 1, blob: head?.blob ?? ''};
  return next;
}

// staleDrafts lists the drafts whose file changed on the branch since they started
export function staleDrafts(drafts: Changeset, heads: Record<string, FleetFile>): string[] {
  return Object.entries(drafts).filter(([p, d]) => d.blob !== (heads[p]?.blob ?? '')).map(([p]) => p);
}

const gib = (memory: string): string => {
  const m = /^([0-9]+)([MmGg])$/.exec(memory.trim());
  if (!m) return memory;
  return m[2].toLowerCase() === 'g' ? `${m[1]} GiB` : `${m[1]} MiB`;
};

export type SummaryTexts = {packages_one: string; packages: string; cpu_one: string; cpus: string; restricted: string};

// summary is a card's two lines: the image, then resources, lifetime and whether it's restricted
export function summary(f: FleetForm, t: SummaryTexts): [string, string] {
  const pkgs = f.packages?.length ?? 0;
  let image = f.containerfile || f.from;
  if (!f.containerfile && pkgs) image += ` + ${(pkgs === 1 ? t.packages_one : t.packages).replace('%d', () => String(pkgs))}`;
  const cpu = f.cpu || '2';
  const parts = [cpu === '1' ? t.cpu_one : t.cpus.replace('%s', () => cpu), gib(f.memory || '3G'), f.lifetime || 'per-job'];
  if (f.repos?.length) parts.push(t.restricted);
  return [image, parts.join(' · ')];
}

export type FileDiff = {path: string; op: FileDraft['op']; rows: DiffRow[] | null};

export const fileDiffs = (drafts: Changeset): FileDiff[] => changedFiles(drafts).map((path) => {
  const d = drafts[path];
  return {path, op: d.op, rows: lineDiff(d.original, d.op === 'delete' ? '' : d.content)};
});

// fieldFindings is a template's problems by the form field they belong to; the rest come under ''
export function fieldFindings(problems: FleetFinding[] | null | undefined): Record<string, FleetFinding[]> {
  const out: Record<string, FleetFinding[]> = {};
  for (const p of problems ?? []) (out[p.field] ??= []).push(p);
  return out;
}

export type LocalFields = {from: string; run: string; cpu: string; memory: string; yaml: string};

// mergeLocal takes a server answer into the form's text fields: a field still as last synced takes the answer, one the
// person typed into since keeps their text, so an edit answered while they type in another field doesn't wipe it
export function mergeLocal(local: LocalFields, synced: LocalFields, next: LocalFields): LocalFields {
  const out = {...local};
  for (const k of Object.keys(next) as (keyof LocalFields)[]) {
    if (local[k] === synced[k]) out[k] = next[k];
  }
  return out;
}

// Prefill is what a pipeline page's "Create a runner template" link opens the editor with: the label no runner has, and
// all of its job's labels
export type Prefill = {label: string; labels: string[]};
export type PrefillPlan =
  {kind: 'open'; template: string; add: string[]} | {kind: 'new' | 'taken'; name: string; labels: string[]} | {kind: 'split'; templates: string[]};

export function readPrefill(search: string): Prefill | null {
  const q = new URLSearchParams(search);
  const label = (q.get('label') ?? '').trim().toLowerCase();
  const labels = (q.get('labels') ?? '').split(',').map((l) => l.trim().toLowerCase()).filter(Boolean);
  if (!validLabel(label) || !labels.every(validLabel)) return null;
  return {label, labels: [...new Set([label, ...labels])]};
}

// planPrefill picks what a prefill does, as labels are unique in the fleet: open the one template that has some of the
// labels and add the others, else start a new template named after the label, or nothing when the labels are spread
// over templates, as a job needs one runner with all of them
export function planPrefill(p: Prefill, labelsOf: Record<string, string[] | null>): PrefillPlan {
  const owners = Object.keys(labelsOf).filter((name) => (labelsOf[name] ?? []).some((l) => p.labels.includes(l.toLowerCase()))).sort();
  if (owners.length > 1) return {kind: 'split', templates: owners};
  if (owners.length === 1) {
    const has = (labelsOf[owners[0]] ?? []).map((l) => l.toLowerCase());
    return {kind: 'open', template: owners[0], add: p.labels.filter((l) => !has.includes(l))};
  }
  const name = templateNameFor(p.label);
  return {kind: name in labelsOf ? 'taken' : 'new', name, labels: p.labels};
}
