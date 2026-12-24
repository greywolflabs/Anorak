import {unsavedDo, unsavedText} from './project-saves.ts';

const texts = {
  project_unsaved_clash: 'Not saved: the project changed the same lines in %[1]s.',
  project_unsaved_clash_more: 'Not saved: the project changed the same lines in %[1]s and %[2]d more.',
  project_unsaved_busy: 'Not saved: another chat was saving.',
  project_unsaved_other: 'Not saved.',
  project_unsaved_do_clash: 'Reply "Merge them".',
  project_unsaved_kept: 'It saves with the next turn.',
};

test('unsavedText names the clashing files, a known reason, or the fallback', () => {
  expect(unsavedText({reason: 'clash', paths: ['plan.md']}, texts)).toBe('Not saved: the project changed the same lines in plan.md.');
  expect(unsavedText({reason: 'clash', paths: ['plan.md', 'a.md', 'b.md']}, texts)).toBe('Not saved: the project changed the same lines in plan.md and 2 more.');
  expect(unsavedText({reason: 'busy'}, texts)).toBe('Not saved: another chat was saving.');
  expect(unsavedText({reason: 'new_reason'}, texts)).toBe('Not saved.');
  expect(unsavedDo({reason: 'clash'}, texts)).toBe('Reply "Merge them".');
  expect(unsavedDo({reason: 'busy'}, texts)).toBe('It saves with the next turn.');
});
