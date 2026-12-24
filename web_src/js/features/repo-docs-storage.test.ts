import {DocsStorageForm, initDocsStorage, passLife, refreshDocsStorage, settingsKey} from './repo-docs-storage.ts';

const answers: Array<(v: Response) => void> = [];
const sent: FormData[] = [];
vi.mock('../modules/fetch.ts', () => ({
  GET: vi.fn(),
  POST: (_url: string, opts: {data: FormData}) => new Promise<Response>((resolve) => {
    sent.push(opts.data);
    answers.push(resolve);
  }),
}));

function form(): DocsStorageForm {
  document.body.innerHTML = `
    <div id="m" data-kind="server" data-test-url="/t" data-connect-url="/c">
      <label class="docs-storage-choice"><input type="radio" name="docs-storage-kind" value="server"></label>
      <label class="docs-storage-choice"><input type="radio" name="docs-storage-kind" value="folder" checked></label>
      <div class="docs-storage-fields" data-kind="folder"><input name="address" data-required value="/mnt/a"><div class="docs-storage-tested" hidden></div></div>
      <div class="docs-storage-has-files" hidden>
        <small class="docs-storage-clashes" hidden></small>
        <label class="docs-storage-choice on"><input type="radio" name="after_copy" value="keep" checked></label>
        <label class="docs-storage-choice"><input type="radio" name="after_copy" value="delete"></label>
      </div>
      <button class="docs-storage-connect" disabled></button>
    </div>`;
  const f = new DocsStorageForm(document.querySelector('#m')!);
  f.init();
  return f;
}

const passed = () => Response.json({ok: true, text: 'ok'});

test('settingsKey', () => {
  expect(settingsKey('smb', {b: '2', a: '1'})).toEqual(settingsKey('smb', {a: '1', b: '2'}));
  expect(settingsKey('smb', {a: '1'})).not.toEqual(settingsKey('folder', {a: '1'}));
});

test('Connect only for the values a test passed, while the pass lasts', async () => {
  answers.length = 0;
  const f = form();
  const connect = document.querySelector<HTMLButtonElement>('.docs-storage-connect')!;
  const address = document.querySelector<HTMLInputElement>('input[name="address"]')!;
  const testing = f.test();
  address.value = '/mnt/b'; // changed while the first test runs: its answer is about old values
  f.changed();
  answers.shift()!(passed());
  await testing;
  expect(connect.disabled).toBe(true);

  const again = f.test();
  answers.shift()!(passed());
  await again;
  expect(connect.disabled).toBe(false);
  const line = document.querySelector<HTMLElement>('.docs-storage-tested')!;
  expect(line.hidden).toBe(false);

  address.value = '/mnt/c';
  f.changed();
  expect(connect.disabled).toBe(true);
  expect(line.hidden).toBe(true);
  address.value = '/mnt/b'; // back to the tested values: a new test is still needed
  f.changed();
  expect(connect.disabled).toBe(true);

  const third = f.test();
  answers.shift()!(passed());
  await third;
  expect(f.canConnect()).toBe(true);
  const start = f.passedAt;
  f.now = () => start + passLife + 1;
  expect(f.canConnect()).toBe(false);
});

test('A Drive with files: the clash line from the test, and the choice sent with Connect', async () => {
  answers.length = 0;
  sent.length = 0;
  const f = form();
  expect(document.querySelector<HTMLElement>('.docs-storage-has-files')!.hidden).toBe(false);
  const testing = f.test();
  answers.shift()!(Response.json({ok: true, text: 'ok', clashes: '1 name is already on the share (<b>a.md</b>).'}));
  await testing;
  const clashes = document.querySelector<HTMLElement>('.docs-storage-clashes')!;
  expect(clashes.hidden).toBe(false);
  expect(clashes.innerHTML).toContain('<b>a.md</b>');

  const remove = document.querySelector<HTMLInputElement>('input[name="after_copy"][value="delete"]')!;
  remove.checked = true;
  remove.dispatchEvent(new Event('change'));
  expect(remove.closest('.docs-storage-choice')!.classList.contains('on')).toBe(true);
  document.querySelector<HTMLButtonElement>('.docs-storage-connect')!.click();
  expect(sent.at(-1)!.get('after_copy')).toBe('delete');
  expect(sent.at(-1)!.get('address')).toBe('/mnt/a');
});

test('An upload into an empty Drive: the has-files words follow without a reload', () => {
  answers.length = 0;
  document.body.innerHTML = `
    <div id="docs-storage-modal" data-kind="server" data-test-url="/t">
      <label class="docs-storage-choice"><input type="radio" name="docs-storage-kind" value="folder" checked></label>
      <div class="docs-storage-fields" data-kind="folder"><input name="address" data-required value="/mnt/a"><div class="docs-storage-tested" hidden></div></div>
      <div class="docs-storage-has-files" data-storage-fresh="has-files" hidden></div>
      <button class="docs-storage-connect" data-storage-fresh="connect" disabled>Connect</button>
    </div>`;
  const el = document.querySelector<HTMLElement>('#docs-storage-modal')!;
  initDocsStorage(el);
  const box = el.querySelector<HTMLElement>('.docs-storage-has-files')!;
  expect(box.hidden).toBe(true);

  const fresh = new DOMParser().parseFromString(`
    <div id="docs-storage-modal">
      <div class="docs-storage-has-files" data-storage-fresh="has-files" hidden><div class="docs-storage-note">This Drive already has 1 file</div>
        <label class="docs-storage-choice on"><input type="radio" name="after_copy" value="keep" checked></label>
        <label class="docs-storage-choice"><input type="radio" name="after_copy" value="delete"></label></div>
      <button data-storage-fresh="connect">Connect and copy 1 file</button>
    </div>`, 'text/html');
  refreshDocsStorage(fresh);
  expect(box.hidden).toBe(false);
  expect(box.textContent).toContain('already has 1 file');
  expect(el.querySelector('.docs-storage-connect')!.textContent).toBe('Connect and copy 1 file');

  const remove = el.querySelector<HTMLInputElement>('input[name="after_copy"][value="delete"]')!;
  remove.checked = true;
  remove.dispatchEvent(new Event('change'));
  refreshDocsStorage(fresh); // a second upload keeps the choice
  expect(el.querySelector<HTMLInputElement>('input[name="after_copy"]:checked')!.value).toBe('delete');
  expect(el.querySelector('input[value="delete"]')!.closest('.docs-storage-choice')!.classList.contains('on')).toBe(true);
});

test('A test under way during an upload: its answer is about the files before, so it tests again', async () => {
  answers.length = 0;
  const f = form();
  const older = f.test();
  const testing = f.test(); // values changed meanwhile
  answers.shift()!(Response.json({ok: true, text: 'ok'}));
  await older;
  f.refreshFrom(document.createElement('div'));
  answers.shift()!(Response.json({ok: true, text: 'ok', clashes: 'about the old files'}));
  await testing;
  expect(f.canConnect()).toBe(false);
  expect(document.querySelector<HTMLElement>('.docs-storage-clashes')!.hidden).toBe(true);
  expect(f.timer).not.toBe(0); // a new test once the wait is over
});
