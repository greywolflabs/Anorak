// The Add runners form's pure parts: what it sends, and how it words what the server answers

export type Fields = {labels: string[]; from: string; cpu: string; memory: string; lifetime: string};
export type Preset = {id: string; name: string; fields: Fields};
export type Kind = {name: string; count: number; form: Partial<Fields> & Record<string, unknown> | null; editable: boolean};
export type DeployForm = {
  repo: string; repo_id: number; repo_link: string; new_repo: boolean; head: string;
  presets: Preset[]; kinds: Kind[]; refused: string;
};
export type Clash = {id: number; name: string; label: string; labels: string[]; busy: boolean; removable: boolean; problem: string};
export type Capacity = {cpus: number; memory: number; peak_cpus: number; peak_memory: number; limits: boolean};
export type Finding = {file: string; line?: number; field: string; message: string};
export type DeployResult = {
  repo: string; repo_link?: string; new_repo?: boolean; template: string; count: number; was_count: number; protected?: boolean;
  problems: Finding[]; refusals: string[]; clashes: Clash[]; needs: string[]; capacity?: Capacity;
  commit?: string; commit_link?: string; pull?: {number: number; url: string}; applied?: string; apply_error?: string;
  removed: string[]; remove_errors: string[];
};

// Draft is what the person set: a kind of the fleet or a new one from a preset
export type Draft = {kind: string; preset: string; fields: Fields; count: number; remove: number[]; confirm: string[]};

export const gib = 1024 * 1024 * 1024;

// copyFields copies a preset's fields: structuredClone can't take the reactive proxies Vue wraps them in
export function copyFields(f: Fields): Fields {
  return {...f, labels: [...f.labels]};
}

export function newDraft(form: DeployForm): Draft {
  const preset = form.presets.find((p) => form.kinds.every((k) => k.name !== p.name)) ?? form.presets[form.presets.length - 1];
  return {kind: '', preset: preset.id, fields: copyFields(preset.fields), count: form.kinds.length ? 1 : 3, remove: [], confirm: []};
}

export function kindDraft(k: Kind): Draft {
  const f = k.form ?? {};
  return {
    kind: k.name, preset: '', count: k.count, remove: [], confirm: [],
    fields: {labels: [...(f.labels ?? [])], from: f.from ?? '', cpu: f.cpu ?? '', memory: f.memory ?? '', lifetime: f.lifetime ?? ''},
  };
}

// fieldsChanged reports whether an editable kind's fields differ from what it has
export function fieldsChanged(k: Kind, f: Fields): boolean {
  const was = kindDraft(k).fields;
  return was.labels.join(',') !== f.labels.join(',') || was.cpu !== f.cpu || was.memory !== f.memory || was.lifetime !== f.lifetime;
}

// body is the request for the draft: a kind sends its fields only when they changed, as one the form can't show whole
// takes a count only
export function body(form: DeployForm, d: Draft, check: boolean, kinds: Kind[]) {
  const req: Record<string, unknown> = {
    repo_id: form.repo_id, head: form.head, count: d.count, remove: d.remove, check,
    confirm_limits: d.confirm.includes('limits'), confirm_capacity: d.confirm.includes('capacity'),
  };
  if (d.kind) {
    req.template = d.kind;
    const k = kinds.find((x) => x.name === d.kind);
    if (k?.editable && fieldsChanged(k, d.fields)) Object.assign(req, {labels: d.fields.labels, cpu: d.fields.cpu, memory: d.fields.memory, lifetime: d.fields.lifetime});
    return req;
  }
  const preset = form.presets.find((p) => p.id === d.preset);
  return {...req, name: preset?.name ?? '', ...d.fields};
}

// alsoTakes are the labels a clashing runner takes that the template doesn't: jobs that lose their runner when it goes
export function alsoTakes(c: Clash, labels: string[]): string[] {
  const own = new Set(labels.map((l) => l.toLowerCase()));
  return c.labels.map((l) => l.split(':')[0]).filter((l) => !own.has(l.toLowerCase()));
}

// alreadyTakes are the template's labels a clashing runner takes
export function alreadyTakes(c: Clash, labels: string[]): string[] {
  const own = new Set(labels.map((l) => l.toLowerCase()));
  const taken = c.labels.map((l) => l.split(':')[0]).filter((l) => own.has(l.toLowerCase()));
  return taken.length ? taken : [c.label];
}

// presetFor is the preset whose runners take a label, to name it in "add those runners too"
export function presetFor(presets: Preset[], label: string): Preset | undefined {
  return presets.find((p) => p.fields.labels.includes(label));
}

export function format(s: string, ...args: (string | number)[]): string {
  let i = 0;
  return s.replace(/%[sd]/g, () => String(args[i++] ?? ''));
}

export function num(n: number): string {
  return Number.isInteger(n) ? String(n) : n.toFixed(1).replace(/\.0$/, '');
}

export function pct(part: number, whole: number): string {
  return whole > 0 ? `${Math.min(100, (part / whole) * 100).toFixed(2)}%` : '0%';
}

// ready says whether Deploy may run: an answer to the current draft with nothing in the way
export function ready(res: DeployResult | null): boolean {
  return Boolean(res) && !res!.problems.length && !res!.refusals.length && !res!.needs.length;
}

// problemsOf are a result's findings and refusals as lines, the clashes the box shows aside
export function problemsOf(res: DeployResult | null): string[] {
  if (!res) return [];
  const clash = new Set(res.clashes.map((c) => c.problem));
  return [...res.problems.map((p) => (p.field ? `${p.field}: ${p.message}` : p.message)), ...res.refusals.filter((r) => !clash.has(r))];
}
