import {localUserSettings} from '../../modules/user-settings.ts';
import type {LineNote, NoteBox} from './line-notes.ts';

// what's typed in Home's prompt box and in each task's reply box, and the notes on its changes, kept in this browser for whoever typed it until it's sent or emptied
export const keptTasks = 40;
const keptNotes = 200; // tasks with notes on their changes, which only sending or removing them should clear

type Drafts = {home: string, tasks: Array<[string, string]>, notes: Array<[string, LineNote[], NoteBox?]>}; // the task typed in latest last
type Everyone = Record<string, Drafts>; // by user ID

const setting = () => `agents-drafts${window.config.appSubUrl}`; // each install on the origin keeps its own
const me = () => window.config.signedUserId; // 0 signed out, -1 unknown
const everyone = () => localUserSettings.getJsonObject<Everyone>(setting(), {});

function read(): Drafts {
  const drafts = everyone()[me()] as Drafts | undefined;
  return {
    home: typeof drafts?.home === 'string' ? drafts.home : '', tasks: Array.isArray(drafts?.tasks) ? drafts.tasks : [],
    notes: Array.isArray(drafts?.notes) ? drafts.notes : [],
  };
}

function write(drafts: Drafts) {
  if (me() <= 0) return;
  const others = Object.entries(everyone()).filter(([user]) => user !== String(me()));
  const mine = drafts.home || drafts.tasks.length || drafts.notes.length ? [[String(me()), drafts]] : [];
  localUserSettings.setJsonObject(setting(), Object.fromEntries([...others, ...mine]));
}

const kept = (text: string) => (text.trim() ? text : '');
const taskKey = (repoId: number, index: number) => `${repoId}/${index}`;

export function taskDraft(repoId: number, index: number): string {
  const key = taskKey(repoId, index);
  return read().tasks.find(([k]) => k === key)?.[1] ?? '';
}

export function saveTaskDraft(repoId: number, index: number, text: string) {
  const drafts = read();
  const key = taskKey(repoId, index);
  const tasks = drafts.tasks.filter(([k]) => k !== key);
  if (kept(text)) tasks.push([key, text]);
  write({...drafts, tasks: tasks.slice(-keptTasks)});
}

function notesOf(drafts: Drafts, key: string): {list: LineNote[], box?: NoteBox | null} {
  const [, list = [], box] = drafts.notes.find(([k]) => k === key) ?? [];
  return {list, box};
}
export const taskNotes = (repoId: number, index: number) => notesOf(read(), taskKey(repoId, index)).list;
export const taskNoteBox = (repoId: number, index: number) => notesOf(read(), taskKey(repoId, index)).box ?? null;

function saveNotes(repoId: number, index: number, by: (now: ReturnType<typeof notesOf>) => ReturnType<typeof notesOf>): LineNote[] {
  const drafts = read();
  const key = taskKey(repoId, index);
  const {list, box} = by(notesOf(drafts, key));
  const notes = drafts.notes.filter(([k]) => k !== key);
  if (list.length || box) notes.push(box ? [key, list, box] : [key, list]);
  write({...drafts, notes: notes.slice(-keptNotes)});
  return list;
}
// a change applies to the notes as kept now, so another tab's stay
export const changeTaskNotes = (repoId: number, index: number, by: (notes: LineNote[]) => LineNote[]) => saveNotes(repoId, index, ({list, box}) => ({list: by(list), box}));
export const saveTaskNoteBox = (repoId: number, index: number, box: NoteBox | null) => saveNotes(repoId, index, ({list}) => ({list, box: box && kept(box.text) ? box : null}));

export function onDraftsElsewhere(changed: () => void): () => void { // in another tab
  const on = (e: StorageEvent) => { if (e.key?.endsWith(setting())) changed(); };
  window.addEventListener('storage', on);
  return () => window.removeEventListener('storage', on);
}

// what the box holds once a send of `sent` went through: typed on while it was on its way, it stays
export const afterSend = (now: string, sent: string) => (now === sent ? '' : now);

// Home's box takes back what was typed in it; one the page opens filled in shows that and leaves what was kept alone
export function keepHomeDraft(text: HTMLTextAreaElement): {sent: () => void} {
  if (text.defaultValue.trim()) return {sent: () => {}};
  if (!text.value) text.value = read().home;
  const save = (value: string) => write({...read(), home: kept(value)});
  text.addEventListener('input', () => save(text.value));
  return {sent: () => save('')};
}

export const clearDrafts = () => localUserSettings.setJsonObject(setting(), {});

// a page seen signed out, the one sign-out lands on included, forgets them; a sign-out cancelled on the way keeps them
export function initDraftsSignedOut() {
  if (me() === 0 && Object.keys(everyone()).length) clearDrafts();
}
