export type Branch = {name: string; commit: string};
export type Template = {name: string; changed: boolean};

// withBranch picks want, listed or not: a branch missing from the list is shown, and reading it says why; else the
// newest
export function withBranch(branches: Branch[], want = ''): {branches: Branch[]; branch: string} {
  if (want && branches.every((b) => b.name !== want)) return {branches: [{name: want, commit: ''}, ...branches], branch: want};
  return {branches, branch: want || branches[0]?.name || ''};
}

// pickTemplate keeps a template while the branch still has it, else takes its first changed one, else its first
export function pickTemplate(templates: Template[], keep = ''): string {
  if (templates.some((x) => x.name === keep)) return keep;
  return (templates.find((x) => x.changed) ?? templates[0])?.name ?? '';
}
