import {GET} from '../../modules/fetch.ts';
import {sleep} from '../../utils.ts';
import type {TaskGit} from './task-git.ts';

const readTimeout = 5000;

async function readGit(taskUrl: string): Promise<TaskGit | null> {
  try {
    const resp = await GET(`${taskUrl}/git`);
    return resp.ok ? await resp.json() : null;
  } catch {
    return null;
  }
}

// projectNote is what completing or deleting a project's chat says first: its work isn't in the project yet, or that
// couldn't be read. It reads the git now, as what a page shows may be old.
export async function projectNote(taskUrl: string, texts: {notIn: string, unknown: string}): Promise<string> {
  const git = await Promise.race([readGit(taskUrl), sleep(readTimeout)]);
  const state = git?.project?.state ?? 'unknown';
  if (state === 'unknown') return `${texts.unknown} `;
  return state === 'not_added' ? `${texts.notIn} ` : '';
}

// leaveBody is what a list asks before it completes or deletes the task of el, whose data-project is a project's chat,
// with the texts of holder.
export async function leaveBody(el: HTMLElement, holder: HTMLElement, what: 'complete' | 'delete'): Promise<string> {
  const chat = el.getAttribute('data-project');
  if (!chat) return holder.getAttribute(`data-${what}-body`)!;
  const note = await projectNote(chat, {notIn: holder.getAttribute('data-project-not-in')!, unknown: holder.getAttribute('data-project-unknown')!});
  return note + holder.getAttribute(`data-project-${what}-body`)!;
}
