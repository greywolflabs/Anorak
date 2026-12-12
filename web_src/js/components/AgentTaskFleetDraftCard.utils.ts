import {format} from './PipelineNodeEditor.utils.ts';
import type {GitFleetDraft} from '../features/agents/task-git.ts';

// fleetFileTag is the tag a fleet draft's file shows in its card: new or removed, none for a changed file (the mark)
export function fleetFileTag(op: string): 'new' | 'removed' | '' {
  if (op === 'create') return 'new';
  if (op === 'delete') return 'removed';
  return '';
}

// promotersText names who promotes the draft for someone who can't: up to three site administrators, then how many more
export function promotersText(p: GitFleetDraft['promoters'], t: Record<string, string>): string {
  if (!p?.names.length) return t.fleet_card_promoters_none;
  const names = p.more ? format(t.fleet_card_promoters_more, p.names.join(', '), p.more) : p.names.join(', ');
  return format(t.fleet_card_promoters, names);
}

// needsDialog is whether a promote check asks for more than one click: something to confirm, notes to read or reviewers to pick
export function needsDialog(check: {confirms?: unknown[] | null, notes?: unknown[] | null, review?: unknown}): boolean {
  return Boolean(check.confirms?.length || check.notes?.length || check.review);
}
