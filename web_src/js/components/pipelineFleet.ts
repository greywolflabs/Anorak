import type {PipelineValue} from './PipelineGraph.utils.ts';
import {format} from './PipelineNodeEditor.utils.ts';

// what a pipeline page shows of the runner fleet, as services/anorak.PipelineFleet sends it
export type PipelineFleetTemplate = {name: string; labels: string[]; restricted: boolean};
export type PipelineFleet = {
  templates: Record<string, PipelineFleetTemplate>; // by lowercased label
  template_link?: string; // with {name}
  admin: boolean;
  create_link?: string;
  fleet_link?: string;
  pending?: Record<string, string> | null;
};
export type FleetHint = {text: string; href?: string};

const labelRE = /^[a-z][a-z0-9.-]{0,30}$/; // runnerfleet's labels

// runsOnLabels are a runs-on value's labels as written, none when one is an expression or it's a group
export function runsOnLabels(v: PipelineValue | null | undefined): string[] {
  if (!v) return [];
  const items = v.kind === 'scalar' ? [v] : v.kind === 'list' ? v.list ?? [] : null;
  if (!items) return [];
  const out: string[] = [];
  for (const item of items) {
    if (item.kind !== 'scalar' || !item.scalar || item.scalar.includes('${{')) return [];
    out.push(item.scalar);
  }
  return out;
}

// fleetTemplateFor is the applied template a job with these labels goes to: one that takes all of them
export function fleetTemplateFor(fleet: PipelineFleet | null | undefined, labels: string[]): PipelineFleetTemplate | null {
  if (!fleet || !labels.length) return null;
  const t = fleet.templates[labels[0].toLowerCase()];
  if (!t) return null;
  const takes = new Set(t.labels.map((l) => l.toLowerCase()));
  return labels.every((l) => takes.has(l.toLowerCase())) ? t : null;
}

export function fleetTemplateLink(fleet: PipelineFleet | null | undefined, name: string): string {
  return fleet?.template_link ? fleet.template_link.replace('{name}', () => encodeURIComponent(name)) : '';
}

// fleetHint is what a "no runner has the label" warning adds: that the applied template for it has no runner up; for a
// site admin, where to add a template for the label, or that one in the fleet repository isn't applied yet; for anyone
// else, who can add one
export function fleetHint(fleet: PipelineFleet | null | undefined, label: string, jobLabels: string[], texts: Record<string, string>): FleetHint | null {
  if (!fleet || !label) return null;
  const l = label.toLowerCase();
  const applied = fleet.templates[l];
  if (applied) return {text: format(texts.fleet_idle, applied.name), href: fleet.admin ? fleet.fleet_link : undefined};
  if (!fleet.admin) return {text: format(texts.fleet_ask_admin, l)};
  const pending = fleet.pending?.[l];
  if (pending) return {text: format(texts.fleet_pending, pending), href: fleet.fleet_link};
  const others = jobLabels.map((x) => x.toLowerCase()).filter((x) => x !== l);
  if (!fleet.create_link || [l, ...others].some((x) => !labelRE.test(x))) return null; // a fleet template can't take the job
  const params = new URLSearchParams({label: l});
  if (others.length) params.set('labels', [l, ...others].join(','));
  return {text: format(texts.fleet_create, l), href: `${fleet.create_link}?${params}`};
}

// fleetAllHint is what a "no runner has all of the labels" warning adds: like fleetHint, for the job's labels together
export function fleetAllHint(fleet: PipelineFleet | null | undefined, jobLabels: string[], texts: Record<string, string>): FleetHint | null {
  if (!fleet || !jobLabels.length) return null;
  const applied = fleetTemplateFor(fleet, jobLabels);
  if (applied) return {text: format(texts.fleet_idle, applied.name), href: fleet.admin ? fleet.fleet_link : undefined};
  const labels = jobLabels.map((x) => x.toLowerCase());
  if (!fleet.admin) return {text: format(texts.fleet_ask_admin, labels.join(', '))};
  const pending = labels.map((l) => fleet.pending?.[l]).find(Boolean);
  if (pending) return {text: format(texts.fleet_pending, pending), href: fleet.fleet_link};
  if (!fleet.create_link || labels.some((x) => !labelRE.test(x))) return null;
  return {text: format(texts.fleet_create, labels.join(', ')), href: `${fleet.create_link}?${new URLSearchParams({label: labels[0], labels: labels.join(',')})}`};
}

// findingHint is the fleet hint a runs-on warning adds, if any
export function findingHint(fleet: PipelineFleet | null | undefined, f: {code?: string; label?: string}, jobLabels: string[], texts: Record<string, string>): FleetHint | null {
  if (f.code === 'no_runner') return fleetHint(fleet, f.label ?? '', jobLabels, texts);
  if (f.code === 'no_runner_for_all') return fleetAllHint(fleet, jobLabels, texts);
  return null;
}
