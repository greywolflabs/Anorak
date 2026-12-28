import {GET} from '../../modules/fetch.ts';
import {languageSource, languageSourceFor} from './language-source.ts';

vi.mock('../../modules/fetch.ts', () => ({GET: vi.fn()}));

const ok = (name: string) => ({ok: true, json: () => Promise.resolve({name, languages: [], icons: {}, svgs: []})} as unknown as Response);

test('one request per repository the form names, again after another is picked, none without one, a failure asked again', async () => {
  const form = document.createElement('form');
  const source = languageSource(form);
  expect(await source(['x.go'])).toBeNull();
  expect(GET).not.toHaveBeenCalled();

  form.setAttribute('data-action', '/user2/repo1/agents');
  vi.mocked(GET).mockResolvedValue(ok('repo1'));
  expect((await source(['x.go', 'Dockerfile']))!.name).toBe('repo1');
  await source(['x.go']);
  expect(GET).toHaveBeenCalledTimes(1);
  expect(vi.mocked(GET).mock.calls[0][0]).toBe('/user2/repo1/agents/languages?files=x.go%2CDockerfile');

  form.setAttribute('data-action', '/user2/repo2/agents');
  vi.mocked(GET).mockResolvedValueOnce({ok: false, status: 500} as Response);
  await expect(source(['x.go'])).rejects.toThrow();
  vi.mocked(GET).mockResolvedValueOnce(ok('repo2'));
  expect((await source(['x.go']))!.name).toBe('repo2');
  expect(GET).toHaveBeenCalledTimes(3);
});

test('an answer for a repository picked away from meanwhile gives the new one\'s', async () => {
  vi.mocked(GET).mockReset();
  const form = document.createElement('form');
  form.setAttribute('data-action', '/a/agents');
  const first = Promise.withResolvers<Response>();
  vi.mocked(GET).mockReturnValueOnce(first.promise).mockResolvedValueOnce(ok('b'));
  const asked = languageSource(form)([]);
  form.setAttribute('data-action', '/b/agents');
  first.resolve(ok('a'));
  expect((await asked)!.name).toBe('b');
});

test('a task\'s reply box asks its repository\'s URL, once', async () => {
  vi.mocked(GET).mockReset().mockResolvedValue(ok('repo1'));
  const source = languageSourceFor(() => '/user2/repo1/agents/languages');
  expect((await source(['x.go']))!.name).toBe('repo1');
  await source(['x.go']);
  expect(GET).toHaveBeenCalledTimes(1);
  expect(vi.mocked(GET).mock.calls[0][0]).toBe('/user2/repo1/agents/languages?files=x.go');
});
