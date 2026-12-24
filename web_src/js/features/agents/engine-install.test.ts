import {installStep, installWaitMs} from './engine-install.ts';

test('installStep', () => {
  const fresh = {since: 1000, seen: false};
  const host = {online: true};
  expect(installStep(fresh, host, 'install_failed', 2000)).toBe('wait'); // the last try's failure, from before this one started
  expect(installStep(fresh, host, 'not_installed', 2000)).toBe('wait');
  expect(installStep(fresh, host, 'installing', 2000)).toBe('seen');
  expect(installStep({since: 1000, seen: true}, host, 'installing', 2000)).toBe('wait');
  expect(installStep({since: 1000, seen: true}, host, 'install_failed', 2000)).toBe('failed');
  expect(installStep(fresh, host, 'install_failed', 1000 + installWaitMs + 1)).toBe('failed');
  expect(installStep(fresh, host, '', 2000)).toBe('open'); // installed between two answers
  expect(installStep(fresh, {online: false}, 'installing', 2000)).toBe('offline');
  expect(installStep(fresh, undefined, undefined, 2000)).toBe('gone');
  expect(installStep(fresh, host, undefined, 2000)).toBe('gone');
});
