import {localUserSettings} from '../../modules/user-settings.ts';
import {ownHostPieces, ownHostPolls, ownHostSteps, pendingSignIn, setPendingSignIn} from './own-host.ts';

test('ownHostSteps', () => {
  expect(ownHostSteps('none')).toEqual([]);
  expect(ownHostSteps('failed')).toEqual([]);
  expect(ownHostSteps('installing').map((s) => s.status)).toEqual(['done', 'now', 'todo']);
  expect(ownHostSteps('connecting').map((s) => s.status)).toEqual(['done', 'done', 'now']);
});

test('ownHostPolls', () => {
  expect(ownHostPolls('none')).toBe(false);
  expect(ownHostPolls('ready')).toBe(false);
  expect(ownHostPolls('removing')).toBe(true);
  expect(ownHostPolls('failed')).toBe(true);
});

test('ownHostPieces', () => {
  expect(ownHostPieces('See why with %[1]s, or in %[2]s.')).toEqual([
    {text: 'See why with '}, {text: '', arg: 1}, {text: ', or in '}, {text: '', arg: 2}, {text: '.'},
  ]);
  expect(ownHostPieces('No arguments')).toEqual([{text: 'No arguments'}]);
});

test('pendingSignIn', () => {
  setPendingSignIn(2, 'codex');
  expect(pendingSignIn(2)).toBe('codex'); // a reload finds it
  expect(pendingSignIn(3)).toBe(''); // another person's isn't theirs
  localUserSettings.setJsonObject('anorak-own-host-sign-in:2', {engine: 'codex', at: Date.now() - 25 * 60 * 60 * 1000});
  expect(pendingSignIn(2)).toBe('');
  setPendingSignIn(2, 'claude');
  setPendingSignIn(2, '');
  expect(pendingSignIn(2)).toBe('');
});
