import {initDocsDeleteFolder} from './repo-docs-folder.ts';

const answers: Array<(v: Response) => void> = [];
const urls: string[] = [];
vi.mock('../modules/fetch.ts', () => ({
  GET: (url: string) => new Promise<Response>((resolve) => {
    urls.push(url);
    answers.push(resolve);
  }),
}));

test('The Delete dialog counts the files only once it has read the folder', async () => {
  document.body.innerHTML = `
    <button class="show-modal" data-modal="#docs-delete-folder-modal" data-modal-folder="a b">Delete</button>
    <button class="show-modal" data-modal="#docs-delete-folder-modal" data-modal-folder="c">Delete</button>
    <form id="docs-delete-folder-modal" data-read-url="/d/-/folder-files">
      <input type="hidden" name="print"><input type="hidden" name="folders"><div class="docs-delete-folder-error tw-hidden"></div><div class="docs-delete-folder-more tw-hidden"></div>
      <span class="docs-delete-folder-count">…</span>
      <button type="submit"><span class="docs-delete-folder-button">Reading the folder…</span></button>
    </form>`;
  const modal = document.querySelector<HTMLElement>('#docs-delete-folder-modal')!;
  initDocsDeleteFolder(modal);
  const [first, second] = document.querySelectorAll<HTMLElement>('.show-modal');
  const submit = modal.querySelector<HTMLButtonElement>('button[type="submit"]')!;
  const count = modal.querySelector('.docs-delete-folder-count')!;
  const error = modal.querySelector('.docs-delete-folder-error')!;

  first.click();
  expect(urls.at(-1)).toBe('/d/-/folder-files?folder=a%20b');
  expect(submit.disabled).toBe(true);
  second.click(); // opened again for another folder before the first answer
  const [stale, fresh] = answers.splice(0);
  fresh(Response.json({files: 3, print: 'p', folders: ['Q1'], button: 'Move 3 files', more: 'more than Anorak reads at once'}));
  await vi.waitFor(() => expect(submit.disabled).toBe(false));
  expect(count.textContent).toBe('3');
  expect(modal.querySelector('.docs-delete-folder-button')!.textContent).toBe('Move 3 files');
  expect(modal.querySelector<HTMLInputElement>('input[name="print"]')!.value).toBe('p');
  expect(modal.querySelector<HTMLInputElement>('input[name="folders"]')!.value).toBe('["Q1"]');
  expect(modal.querySelector('.docs-delete-folder-more')!.classList.contains('tw-hidden')).toBe(false);
  stale(Response.json({files: 9, print: 'old', button: 'Move 9 files'}));
  await new Promise((resolve) => setTimeout(resolve, 50));
  expect(count.textContent).toBe('3');

  first.click();
  answers.shift()!(Response.json({errorMessage: 'The share does not answer.'}, {status: 400}));
  await vi.waitFor(() => expect(error.classList.contains('tw-hidden')).toBe(false));
  expect(error.textContent).toBe('The share does not answer.');
  expect(modal.querySelector('.docs-delete-folder-more')!.classList.contains('tw-hidden')).toBe(true);
  expect(submit.disabled).toBe(true);
});
