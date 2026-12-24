import {nowWith, sendWhen, takenBack} from './queued.ts';
import type {TaskState} from './task-feed.ts';

const state = (queued?: TaskState['queued']): TaskState => ({task: {}, may: {}, users: {}, turn: 't1', queued});
const queued = {id: 'q1', text: 'also the README', mode: 'build', held: ''};

test('a message waits while a turn is active, and goes at once otherwise', () => {
  expect(sendWhen(state(), true, false, 7)).toEqual({when: 'queue', turn: 't1', after_seq: 7});
  expect(sendWhen(state(queued), false, false, 7)).toEqual({after_seq: 7});
  expect(sendWhen(state(queued), false, true, 7)).toEqual({after_seq: 7});
});

test('stop and send now names the turn and the waiting message it takes along', () => {
  expect(sendWhen(state(), true, true, 7)).toEqual({when: 'now', turn: 't1', queued: ''});
  expect(nowWith(state(queued))).toEqual({when: 'now', turn: 't1', queued: 'q1'});
});

test('a message taken back goes before what was typed meanwhile', () => {
  expect(takenBack('first', '')).toBe('first');
  expect(takenBack('first', ' ')).toBe('first');
  expect(takenBack('first', 'second')).toBe('first\n\nsecond');
  expect(takenBack('', 'second')).toBe('second');
});
