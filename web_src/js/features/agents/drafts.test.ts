import {afterSend, changeTaskNotes, clearDrafts, initDraftsSignedOut, keepHomeDraft, keptTasks, saveTaskDraft, taskDraft, taskNotes} from './drafts.ts';

beforeEach(() => {
  window.config.signedUserId = 1;
  clearDrafts();
});

const type = (text: HTMLTextAreaElement, value: string) => {
  text.value = value;
  text.dispatchEvent(new Event('input'));
};
function homeBox(prefill = '') {
  document.body.innerHTML = `<textarea>${prefill}</textarea>`;
  const text = document.querySelector('textarea')!;
  return {text, draft: keepHomeDraft(text)};
}

test('a task keeps its reply until it is sent or emptied, the latest tasks only', () => {
  saveTaskDraft(1, 2, 'half a reply');
  saveTaskDraft(1, 3, 'other');
  expect(taskDraft(1, 2)).toBe('half a reply');
  expect(taskDraft(2, 2)).toBe('');
  saveTaskDraft(1, 2, ' \n');
  expect(taskDraft(1, 2)).toBe('');
  expect(taskDraft(1, 3)).toBe('other');

  for (let i = 0; i < keptTasks; i++) saveTaskDraft(5, i, `t${i}`);
  expect(taskDraft(1, 3)).toBe('');
  saveTaskDraft(5, 0, 't0 again'); // typed in again, it's the latest
  saveTaskDraft(6, 1, 'new');
  expect(taskDraft(5, 0)).toBe('t0 again');
  expect(taskDraft(5, 1)).toBe('');
});

test("Home's box keeps what was typed, and one filled in leaves it alone", () => {
  type(homeBox().text, 'fix the login');
  expect(homeBox().text.value).toBe('fix the login');

  const filled = homeBox('Ask about #5');
  expect(filled.text.value).toBe('Ask about #5');
  type(filled.text, 'Ask about #5 now');
  filled.draft.sent();
  const {text, draft} = homeBox();
  expect(text.value).toBe('fix the login');

  draft.sent();
  expect(homeBox().text.value).toBe('');
  type(homeBox().text, 'again');
  type(homeBox().text, '');
  expect(homeBox().text.value).toBe('');
});

test("they're each signed-in person's own, and a signed-out page forgets them", () => {
  saveTaskDraft(1, 2, 'reply');
  window.config.signedUserId = 2;
  expect(taskDraft(1, 2)).toBe('');
  saveTaskDraft(1, 2, 'theirs');
  window.config.signedUserId = 1;
  expect(taskDraft(1, 2)).toBe('reply');

  window.config.signedUserId = -1; // a page that failed before sign-in was checked
  initDraftsSignedOut();
  saveTaskDraft(1, 2, 'lost');
  window.config.signedUserId = 1;
  expect(taskDraft(1, 2)).toBe('reply');

  type(homeBox().text, 'prompt');
  changeTaskNotes(1, 2, () => [{id: 'n'} as any]);
  expect(taskNotes(1, 2)).toHaveLength(1);
  window.config.signedUserId = 0;
  initDraftsSignedOut();
  window.config.signedUserId = 1;
  expect(taskDraft(1, 2)).toBe('');
  expect(taskNotes(1, 2)).toEqual([]);
  expect(homeBox().text.value).toBe('');
});

test('a send empties the box unless more was typed while it went', () => {
  expect(afterSend('hi', 'hi')).toBe('');
  expect(afterSend('hi and more', 'hi')).toBe('hi and more');
});
