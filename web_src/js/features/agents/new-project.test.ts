import {initNewProject, projectMadeEvent} from './new-project.ts';
import {GET, POST} from '../../modules/fetch.ts';
import {showErrorToast} from '../../modules/toast.ts';
import {captureNavigations} from '../../utils/testhelper.ts';

vi.mock('../../modules/fetch.ts', () => ({GET: vi.fn(), POST: vi.fn()}));
vi.mock('../../modules/toast.ts', () => ({showErrorToast: vi.fn()}));

const form = `<form class="new-project-form"><input class="new-project-name" name="name"><p class="new-project-hint"></p>
  <input type="radio" name="color" value="grey" checked><input type="radio" name="color" value="teal">
  <div class="new-project-icons repo-c-grey"><input type="radio" name="icon" value="comment" checked></div>
  <button class="new-project-create" type="submit" disabled>Create project</button></form>`;
document.body.innerHTML = `<button id="from" data-new-project>+ New project</button><dialog id="new-project" data-url="/new" data-address-url="/address" data-failed="Couldn't make it."></dialog>`;
initNewProject(); // bound once, as on a page
const box = document.querySelector<HTMLDialogElement>('#new-project')!;
const $ = <T extends HTMLElement>(sel: string) => box.querySelector<T>(sel)!;
const from = document.querySelector<HTMLElement>('#from')!;
const repo = {id: 7, name: 'u/home-lab', short: 'Home lab', project: true};
let addresses: Record<string, PromiseWithResolvers<Response>>;

const open = async () => {
  from.click();
  await vi.waitFor(() => expect(box.open).toBe(true));
};
const type = async (value: string) => { // and wait for its address to be asked for
  $<HTMLInputElement>('.new-project-name').value = value;
  $('.new-project-name').dispatchEvent(new Event('input', {bubbles: true}));
  if (value) await vi.waitFor(() => expect(addresses[value]).toBeDefined());
};
const hint = () => $('.new-project-hint').textContent;
const create = () => $<HTMLButtonElement>('.new-project-create');

beforeEach(() => {
  vi.clearAllMocks();
  addresses = {};
  vi.mocked(GET).mockImplementation((url) => {
    if (url === '/new') return Promise.resolve(new Response(form));
    const name = new URL(url, 'http://x').searchParams.get('name')!;
    addresses[name] = Promise.withResolvers<Response>();
    return addresses[name].promise;
  });
});
afterEach(() => box.close());

test('it says the address as the name is typed, only the latest name\'s, and a refused name can\'t be made', async () => {
  await open();
  expect(document.activeElement).toBe($('.new-project-name'));
  expect(create().disabled).toBe(true);
  await type('Home');
  expect(create().disabled).toBe(false);
  await type('Home lab');
  addresses['Home lab'].resolve(Response.json({line: 'Private · u/home-lab'}));
  await vi.waitFor(() => expect(hint()).toBe('Private · u/home-lab'));
  addresses.Home.resolve(Response.json({refused: 'You have it.'})); // late
  await new Promise((resolve) => { setTimeout(resolve, 0) });
  expect(hint()).toBe('Private · u/home-lab');
  expect(create().disabled).toBe(false);

  await type('Plans');
  addresses.Plans.resolve(Response.json({refused: 'You have it.'}));
  await vi.waitFor(() => expect(hint()).toBe('You have it.'));
  expect(create().disabled).toBe(true);
  expect($('.new-project-name').getAttribute('aria-invalid')).toBe('true');
  await type('Plans 2'); // not answered yet
  expect(hint()).toBe('');
  expect($('.new-project-name').hasAttribute('aria-invalid')).toBe(false);
  addresses['Plans 2'].resolve(new Response('', {status: 500}));
  await new Promise((resolve) => { setTimeout(resolve, 0) });
  expect(hint()).toBe('');
  expect(create().disabled).toBe(false);
  await type('');
  expect(hint()).toBe('');
  expect(create().disabled).toBe(true);
});

test('it makes one of a double click, keeps what was typed when refused, and hands Home the project or leaves for it', async () => {
  const {promise, resolve} = Promise.withResolvers<Response>();
  vi.mocked(POST).mockReturnValueOnce(promise);
  await open();
  await type('Home lab');
  $<HTMLInputElement>('[value=teal]').click();
  expect($('.new-project-icons').className).toBe('new-project-icons repo-c-teal');
  create().click();
  $<HTMLFormElement>('form').dispatchEvent(new SubmitEvent('submit', {cancelable: true}));
  expect(POST).toHaveBeenCalledTimes(1);
  expect(Object.fromEntries(vi.mocked(POST).mock.calls[0][1]!.data as FormData)).toEqual({name: 'Home lab', color: 'teal', icon: 'comment'});
  resolve(new Response('<html>', {status: 500}));
  await vi.waitFor(() => expect(hint()).toBe("Couldn't make it."));
  expect(create().disabled).toBe(false);
  expect($<HTMLInputElement>('.new-project-name').value).toBe('Home lab');

  const made = vi.fn((e: Event) => e.preventDefault()); // Home
  window.addEventListener(projectMadeEvent, made);
  vi.mocked(POST).mockImplementation(() => Promise.resolve(Response.json({link: '/?repo=u/home-lab', repo}, {status: 201})));
  create().click();
  await vi.waitFor(() => expect(box.open).toBe(false));
  expect((made.mock.calls[0][0] as CustomEvent).detail).toEqual(repo);
  window.removeEventListener(projectMadeEvent, made);

  const navigations = captureNavigations();
  await open();
  await type('Home lab');
  create().click();
  await vi.waitFor(() => expect(navigations.map(({url}) => new URL(url).search)).toEqual(['?repo=u/home-lab']));
});

test('closed, the focus goes back to where it was opened from; one that can\'t open says so', async () => {
  await open();
  box.close();
  await vi.waitFor(() => expect(document.activeElement).toBe(from));
  vi.mocked(GET).mockResolvedValueOnce(new Response('', {status: 404}));
  from.click();
  await vi.waitFor(() => expect(showErrorToast).toHaveBeenCalledWith("Couldn't make it."));
  expect(box.open).toBe(false);
});
