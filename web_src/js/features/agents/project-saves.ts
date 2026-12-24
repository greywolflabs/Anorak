import {format} from './added-repos.ts';

// What a same-files chat says about its saves (docs/anorak/agents.md, "Same files: the save").

export type Unsaved = {reason: string, paths?: string[], message?: string};

// unsavedText is why a turn's work didn't reach the project, as the chat's line and the Saved card say it
export function unsavedText(u: Unsaved, texts: Record<string, string>): string {
  if (u.reason === 'clash' && u.paths?.length) {
    return u.paths.length === 1 ? format(texts.project_unsaved_clash, u.paths[0]) : format(texts.project_unsaved_clash_more, u.paths[0], u.paths.length - 1);
  }
  return texts[`project_unsaved_${u.reason}`] ?? texts.project_unsaved_other;
}

// what the person does about it: a clash is merged by the chat's next Work turn, anything else saves with it
export function unsavedDo(u: Unsaved, texts: Record<string, string>): string {
  return u.reason === 'clash' ? texts.project_unsaved_do_clash : texts.project_unsaved_kept;
}
