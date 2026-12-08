import {linkErrorText, mergeRows, pageUrl, refreshedRows, type IssueTaskRow} from './issue-tasks.ts';

const row = (id: number, title = `t${id}`): IssueTaskRow => ({
  id, title, repo: '', url: `/o/r/agents/${id}`, status_label: 'Running', status_color: 'purple',
  driver: {name: 'u', full_name: '', avatar: '', url: '/u'},
});
const ids = (rows: IssueTaskRow[]) => rows.map((r) => r.id);

test('mergeRows keeps each task once, the latest copy, newest first', () => {
  const merged = mergeRows([row(9), row(5)], [row(7), row(5, 'renamed')]);
  expect(ids(merged)).toEqual([9, 7, 5]);
  expect(merged[2].title).toBe('renamed');
});

test('refreshedRows replaces the rows; past the page only the tasks linked here stay', () => {
  expect(ids(refreshedRows([row(9), row(5), row(3), row(2)], {tasks: [row(8), row(5)], next: 5}, new Set([2])))).toEqual([8, 5, 2]);
  expect(ids(refreshedRows([row(9), row(2)], {tasks: [row(8)]}, new Set([2])))).toEqual([8]); // a whole list drops what left
});

test('pageUrl bounds the page size and names the cursor', () => {
  expect(pageUrl('/o/r/issues/1/agent-tasks', 0, 3)).toBe('/o/r/issues/1/agent-tasks?limit=10');
  expect(pageUrl('/o/r/issues/1/agent-tasks', 42, 80)).toBe('/o/r/issues/1/agent-tasks?limit=50&before=42');
});

test('linkErrorText', () => {
  const texts = {err_full: 'full', err_gone: 'gone', err_failed: 'failed'};
  expect(linkErrorText('too_many', texts)).toBe('full');
  expect(linkErrorText('forbidden', texts)).toBe('gone');
  expect(linkErrorText('failed', texts)).toBe('failed');
});
