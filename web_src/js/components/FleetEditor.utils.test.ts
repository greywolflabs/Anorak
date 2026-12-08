import {createApp, nextTick} from 'vue';
import {POST} from '../modules/fetch.ts';
import FleetEditor from './FleetEditor.vue';
import {canCount, cardOrder, changedFiles, mergeLocal, planPrefill, readPrefill, staleDrafts, summary, templateName, tryLink, withDraft, type FleetFile, type FleetForm} from './FleetEditor.utils.ts';

vi.mock('../modules/fetch.ts', () => ({POST: vi.fn()}));

const head = (path: string, content: string): FleetFile => ({path, content, blob: `blob-${path}`, folder: false, problems: []});

test('canCount', () => {
  expect(canCount({go: 3}, 'go', 32)).toBe(true);
  expect(canCount({go: 3}, 'go', 33)).toBe(false);
  expect(canCount({go: 3}, 'go', -1)).toBe(false);
  expect(canCount({go: 32, py: 30}, 'deploy', 2)).toBe(true);
  expect(canCount({go: 32, py: 30}, 'deploy', 3)).toBe(false); // 64 in all
});

test('drafts per file', () => {
  const fleet = head('runners/fleet.yaml', 'go: 3\n');
  let d = withDraft({}, fleet.path, 'go: 5\n', fleet);
  expect(d[fleet.path]).toMatchObject({op: 'update', original: 'go: 3\n', content: 'go: 5\n', blob: fleet.blob});
  d = withDraft(d, 'runners/templates/maven.yaml', 'labels: [maven]\n', undefined);
  expect(d['runners/templates/maven.yaml']).toMatchObject({op: 'create', original: '', blob: ''});
  expect(changedFiles(d)).toEqual(['runners/fleet.yaml', 'runners/templates/maven.yaml']); // the changes count is the files
  expect(Object.keys(withDraft(d, fleet.path, 'go: 3\n', fleet))).toEqual(['runners/templates/maven.yaml']); // back to the branch's
  expect(withDraft(d, 'runners/templates/maven.yaml', null, undefined)['runners/templates/maven.yaml']).toBeUndefined();
  const go = head('runners/templates/go.yaml', 'labels: [go]\n');
  expect(withDraft({}, go.path, null, go)[go.path]).toMatchObject({op: 'delete', blob: go.blob});
  expect(staleDrafts(d, {[fleet.path]: {...fleet, blob: 'moved'}})).toEqual(['runners/fleet.yaml']);
});

test('cards and names', () => {
  expect(cardOrder(['deploy', 'go', 'maven', 'python'], '# counts\ngo: 3\ndeploy: 1\npython: 2\n')).toEqual(['go', 'deploy', 'python', 'maven']);
  expect(templateName('runners/templates/go.yaml')).toBe('go');
  expect(templateName('runners/templates/go/Containerfile')).toBe('');
  const form = {from: 'golang:1.27', packages: ['git', 'make'], cpu: '', memory: '', lifetime: '', repos: null} as unknown as FleetForm;
  const texts = {packages_one: '1 package', packages: '%d packages', cpu_one: '1 CPU', cpus: '%s CPUs', restricted: 'restricted'};
  expect(summary(form, texts)).toEqual(['golang:1.27 + 2 packages', '2 CPUs · 3 GiB · per-job']);
  expect(summary({...form, cpu: '1', memory: '1G', lifetime: 'long-lived', repos: ['alex/homelab']}, texts)[1]).toBe('1 CPU · 1 GiB · long-lived · restricted');
});

test('an answer keeps a field typed into while the edit before it was pending', () => {
  const synced = {from: 'maven:3', run: '', cpu: '', memory: '', yaml: 'image: {from: maven:3}\n'};
  const typed = {...synced, from: 'maven:3.9', cpu: '4'}; // from was sent, then cpu typed before the answer came
  const sentFrom = {...synced, from: 'maven:3.9'}; // a sent field counts as synced to its text
  const answer = {...synced, from: 'maven:3.9', yaml: 'image: {from: maven:3.9}\n'};
  expect(mergeLocal(typed, sentFrom, answer)).toEqual({...answer, cpu: '4'});
  expect(mergeLocal(synced, synced, answer)).toEqual(answer); // nothing typed: the answer as it is
});

test('a failed edit locks its file until it is retried or discarded', async () => {
  sessionStorage.clear();
  const known: Record<string, string> = {edit_error: 'Edit failed: %s', edit_failed: '%s didn\'t take your last edit', more: 'more %s', count_of: 'count %s'};
  const texts = new Proxy(known, {get: (o, k: string) => o[k] ?? k});
  const form = {labels: null, from: '', packages: null, run: null, containerfile: '', cpu: '', memory: '', lifetime: '', repos: null, refs: null, events: null, secrets: null, cache: null};
  const files = [
    {...head('runners/fleet.yaml', 'go: 2\npy: 1\n'), counts: {go: 2, py: 1}},
    {...head('runners/templates/go.yaml', 'image: {from: golang:1.27}\n'), form: {...form, from: 'golang:1.27'}},
    {...head('runners/templates/py.yaml', 'labels: [py]\n'), form: {...form, labels: ['py']}},
  ];
  const root = document.createElement('div');
  document.body.append(root);
  const app = createApp(FleetEditor, {data: {
    editor: {repo: 'alex/webapp-ci', repo_id: 1, repo_link: '/alex/webapp-ci', branch: 'main', commit: 'abc', refused: '', files},
    edit_link: '/edit', propose_link: '/propose', events: ['push'], texts,
  }});
  app.mount(root);
  const answer = (ok: boolean, body: any) => Promise.resolve({ok, status: ok ? 200 : 400, statusText: '', json: () => Promise.resolve(body)} as Response);
  const settle = async () => {
    await nextTick(); // the edit is queued: the editor reads busy
    await vi.waitFor(() => { if (root.querySelector('[aria-busy="true"]')) throw new Error('busy'); });
    await nextTick();
  };
  const $ = <T extends Element>(sel: string) => root.querySelector<T>(sel);
  const button = (text: string) => [...root.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent.trim() === text)!;

  // a failed count of go locks fleet.yaml: py's counter too, and Save
  vi.mocked(POST).mockReturnValueOnce(answer(false, {errorMessage: 'the server is restarting'}));
  $<HTMLButtonElement>('button[aria-label="more go"]')!.click();
  await settle();
  expect($('[data-testid="fleet-yaml-error"]')!.textContent).toBe('Edit failed: the server is restarting');
  expect($<HTMLButtonElement>('button[aria-label="more py"]')!.disabled).toBe(true);
  $<HTMLButtonElement>('button[aria-label="more py"]')!.click();
  await settle();
  expect(vi.mocked(POST)).toHaveBeenCalledTimes(1);
  expect($<HTMLButtonElement>('.fl-save .fl-bp')!.disabled).toBe(true);

  // Retry sends exactly the failed edit, which applies and unlocks
  vi.mocked(POST).mockReturnValueOnce(answer(true, {content: 'go: 3\npy: 1\n', problems: [], counts: {go: 3, py: 1}}));
  button('retry').click();
  await settle();
  expect(vi.mocked(POST).mock.calls[1][1]).toEqual(vi.mocked(POST).mock.calls[0][1]);
  expect($('[data-testid="fleet-yaml-error"]')).toBeNull();
  expect($('[aria-label="count go"]')!.textContent).toBe('3');
  expect($<HTMLButtonElement>('button[aria-label="more py"]')!.disabled).toBe(false);
  expect($<HTMLButtonElement>('.fl-save .fl-bp')!.disabled).toBe(false);

  // a failed field locks the template's other fields; discarding the edit unlocks them and drops its text
  [...root.querySelectorAll<HTMLElement>('.fl-cc')].find((c) => c.textContent.includes('py'))!.click();
  await vi.waitFor(() => { if (!document.querySelector('#fl-from')) throw new Error('no form'); }); // opening waits for the queue
  vi.mocked(POST).mockReturnValueOnce(answer(false, {errorMessage: 'no'}));
  const from = $<HTMLInputElement>('#fl-from')!;
  from.value = 'python:3.13';
  from.dispatchEvent(new Event('input'));
  from.dispatchEvent(new FocusEvent('blur'));
  await settle();
  expect($('[data-testid="form-edit-error"]')!.textContent).toBe('Edit failed: no');
  expect($<HTMLInputElement>('#fl-cpu')!.disabled).toBe(true);
  expect($<HTMLInputElement>('#fl-from')!.value).toBe('python:3.13'); // the failed text is kept
  button('drop_edit').click();
  await nextTick();
  expect($('[data-testid="form-edit-error"]')).toBeNull();
  expect($<HTMLInputElement>('#fl-cpu')!.disabled).toBe(false);
  expect($<HTMLInputElement>('#fl-from')!.value).toBe('');
  expect(vi.mocked(POST)).toHaveBeenCalledTimes(3);
  app.unmount();
  root.remove();
});

test('an edit queued behind one that fails stays typed and unsent, and Save sends it once the lock clears', async () => {
  sessionStorage.clear();
  vi.mocked(POST).mockReset();
  const known: Record<string, string> = {edit_error: 'Edit failed: %s'};
  const texts = new Proxy(known, {get: (o, k: string) => o[k] ?? k});
  const form = {labels: ['py'], from: '', packages: null, run: null, containerfile: '', cpu: '', memory: '', lifetime: '', repos: null, refs: null, events: null, secrets: null, cache: null};
  const files = [{...head('runners/fleet.yaml', 'py: 1\n'), counts: {py: 1}}, {...head('runners/templates/py.yaml', 'labels: [py]\n'), form}];
  const root = document.createElement('div');
  document.body.append(root);
  const app = createApp(FleetEditor, {data: {
    editor: {repo: 'alex/webapp-ci', repo_id: 1, repo_link: '/alex/webapp-ci', branch: 'main', commit: 'abc', refused: '', files},
    edit_link: '/edit', propose_link: '/propose', events: ['push'], texts,
  }});
  app.mount(root);
  const answer = (ok: boolean, body: any) => ({ok, status: ok ? 200 : 400, statusText: '', json: () => Promise.resolve(body)} as Response);
  const settle = async () => {
    await nextTick();
    await vi.waitFor(() => { if (root.querySelector('[aria-busy="true"]')) throw new Error('busy'); });
    await nextTick();
  };
  const commit = (sel: string, value: string) => {
    const el = root.querySelector<HTMLInputElement>(sel)!;
    el.value = value;
    el.dispatchEvent(new Event('input'));
    el.dispatchEvent(new FocusEvent('blur'));
  };
  [...root.querySelectorAll<HTMLElement>('.fl-cc')].find((c) => c.textContent.includes('py'))!.click();
  await vi.waitFor(() => { if (!document.querySelector('#fl-from')) throw new Error('no form'); }); // opening waits for the queue

  let fail!: () => void;
  vi.mocked(POST).mockReturnValueOnce(new Promise((resolve) => {
    fail = () => resolve(answer(false, {errorMessage: 'no'}));
  }));
  commit('#fl-from', 'python:3.13'); // A is in flight
  await nextTick();
  commit('#fl-cpu', '4'); // B queues behind it, its blur firing as the form disables
  fail();
  await settle();
  expect(root.querySelector('[data-testid="form-edit-error"]')!.textContent).toBe('Edit failed: no');
  expect(vi.mocked(POST)).toHaveBeenCalledTimes(1); // B was skipped, not sent
  expect(root.querySelector<HTMLInputElement>('#fl-cpu')!.value).toBe('4');

  const content = 'labels: [py]\nimage: {from: python:3.13}\n';
  vi.mocked(POST).mockReturnValueOnce(Promise.resolve(answer(true, {content, problems: [], form: {...form, from: 'python:3.13'}})));
  [...root.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent.trim() === 'retry')!.click();
  await settle();
  expect(root.querySelector('[data-testid="form-edit-error"]')).toBeNull();
  expect(root.querySelector<HTMLInputElement>('#fl-from')!.value).toBe('python:3.13');
  expect(root.querySelector<HTMLInputElement>('#fl-cpu')!.value).toBe('4'); // A's answer doesn't wipe B, which wasn't sent

  vi.mocked(POST).mockImplementation((url: string) => Promise.resolve(url === '/edit' ?
    answer(true, {content: `${content}resources: {cpu: 4}\n`, problems: [], form: {...form, from: 'python:3.13', cpu: '4'}}) :
    answer(true, {branch: 'fleet/change-py', title: 'ci(runners): change py', files: [], apply_notes: [], apply_confirms: []})));
  root.querySelector<HTMLButtonElement>('.fl-save .fl-bp')!.click(); // Save sends the field the lock skipped first
  await settle();
  expect(vi.mocked(POST).mock.calls.slice(2).map(([url]) => url)).toEqual(['/edit', '/propose']);
  expect(vi.mocked(POST).mock.calls[2][1]).toMatchObject({data: {ops: [{op: 'set_field', field: 'resources.cpu', value: '4'}]}});
  expect(vi.mocked(POST).mock.calls[3][1]).toMatchObject({data: {files: [{path: 'runners/templates/py.yaml', content: `${content}resources: {cpu: 4}\n`}]}});
  expect(root.querySelector<HTMLInputElement>('#fl-cpu')!.value).toBe('4');
  app.unmount();
  root.remove();
});

test('Save and switching templates send what was typed but not sent', async () => {
  sessionStorage.clear();
  vi.mocked(POST).mockReset();
  const known: Record<string, string> = {edit_error: 'Edit failed: %s'};
  const texts = new Proxy(known, {get: (o, k: string) => o[k] ?? k});
  const form = {labels: null, from: '', packages: null, run: null, containerfile: '', cpu: '', memory: '', lifetime: '', repos: null, refs: null, events: null, secrets: null, cache: null};
  const files = [
    {...head('runners/fleet.yaml', 'go: 1\npy: 1\n'), counts: {go: 1, py: 1}},
    {...head('runners/templates/go.yaml', 'labels: [go]\n'), form: {...form, labels: ['go']}},
    {...head('runners/templates/py.yaml', 'labels: [py]\n'), form: {...form, labels: ['py']}},
  ];
  const root = document.createElement('div');
  document.body.append(root);
  const app = createApp(FleetEditor, {data: {
    editor: {repo: 'alex/webapp-ci', repo_id: 1, repo_link: '/alex/webapp-ci', branch: 'main', commit: 'abc', refused: '', files},
    edit_link: '/edit', propose_link: '/propose', events: ['push'], texts,
  }});
  app.mount(root);
  const answer = (body: any) => Promise.resolve({ok: true, status: 200, statusText: '', json: () => Promise.resolve(body)} as Response);
  vi.mocked(POST).mockImplementation((url: string, opts: any) => {
    if (url === '/propose') return answer({branch: 'fleet/x', title: 'ci(runners): change go and py', files: [], apply_notes: [], apply_confirms: []});
    const {file, content, ops} = opts.data;
    const from = ops[0].value;
    return answer({content: `${content}image: {from: ${from}}\n`, problems: [], form: {...form, labels: [file.includes('go') ? 'go' : 'py'], from}});
  });
  const settle = async () => {
    await nextTick();
    await vi.waitFor(() => { if (root.querySelector('[aria-busy="true"]')) throw new Error('busy'); });
    await nextTick();
  };
  const card = (name: string) => [...root.querySelectorAll<HTMLElement>('.fl-cc')].find((c) => c.querySelector('b')?.textContent === name)!;
  const type = (value: string) => { // no blur: the field keeps focus
    const el = root.querySelector<HTMLInputElement>('#fl-from')!;
    el.value = value;
    el.dispatchEvent(new Event('input'));
  };

  card('py').click();
  await vi.waitFor(() => { if (!document.querySelector('#fl-from')) throw new Error('no form'); }); // opening waits for the queue
  type('python:3.13');
  await nextTick();
  expect(root.querySelector('.fl-save')!.textContent).toContain('runners/templates/py.yaml'); // unsent counts as a change
  card('go').click(); // switching sends py's typed field first
  await settle();
  await vi.waitFor(() => { if (root.querySelector('.fl-form-h b')!.textContent !== 'go') throw new Error('not switched'); });
  expect(vi.mocked(POST).mock.calls[0][1]).toMatchObject({data: {file: 'runners/templates/py.yaml', ops: [{op: 'set_field', field: 'image.from', value: 'python:3.13'}]}});
  expect(root.querySelector('.fl-form-h b')!.textContent).toBe('go');

  type('golang:1.27');
  root.querySelector<HTMLButtonElement>('.fl-save .fl-bp')!.click(); // Save sends go's typed field before the check
  await settle();
  expect(vi.mocked(POST).mock.calls.map(([url]) => url)).toEqual(['/edit', '/edit', '/propose']);
  const sent = (vi.mocked(POST).mock.calls[2][1] as any).data.files;
  expect(sent.map((f: any) => f.path)).toEqual(['runners/templates/go.yaml', 'runners/templates/py.yaml']);
  expect(sent[0].content).toBe('labels: [go]\nimage: {from: golang:1.27}\n');
  expect(root.querySelector('dialog.fl-mbox[open]')).not.toBeNull();
  app.unmount();
  root.remove();
});

test('the editor runs edits and the save check one at a time', async () => {
  sessionStorage.clear();
  vi.mocked(POST).mockReset();
  const known: Record<string, string> = {edit_error: 'Edit failed: %s', more: 'more %s'};
  const texts = new Proxy(known, {get: (o, k: string) => o[k] ?? k});
  const form = {labels: null, from: '', packages: null, run: null, containerfile: '', cpu: '', memory: '', lifetime: '', repos: null, refs: null, events: null, secrets: null, cache: null};
  const files = [
    {...head('runners/fleet.yaml', 'go: 1\npy: 1\n'), counts: {go: 1, py: 1}},
    {...head('runners/templates/go.yaml', 'labels: [go]\n'), form: {...form, labels: ['go']}},
    {...head('runners/templates/py.yaml', 'labels: [py]\n'), form: {...form, labels: ['py']}},
  ];
  const root = document.createElement('div');
  document.body.append(root);
  const app = createApp(FleetEditor, {data: {
    editor: {repo: 'alex/webapp-ci', repo_id: 1, repo_link: '/alex/webapp-ci', branch: 'main', commit: 'abc', refused: '', files},
    edit_link: '/edit', propose_link: '/propose', events: ['push'], texts,
  }});
  app.mount(root);
  const answer = (ok: boolean, body: any) => ({ok, status: ok ? 200 : 400, statusText: '', json: () => Promise.resolve(body)} as Response);
  const settle = async () => {
    await nextTick();
    await vi.waitFor(() => { if (root.querySelector('[aria-busy="true"]')) throw new Error('busy'); });
    await nextTick();
  };
  const $ = <T extends Element>(sel: string) => root.querySelector<T>(sel)!;
  const card = (name: string) => [...root.querySelectorAll<HTMLElement>('.fl-cc')].find((c) => c.querySelector('b')?.textContent === name)!;
  const type = (sel: string, value: string, blur = false) => {
    $<HTMLInputElement>(sel).value = value;
    $<HTMLInputElement>(sel).dispatchEvent(new Event('input'));
    if (blur) $<HTMLInputElement>(sel).dispatchEvent(new FocusEvent('blur'));
  };
  const calls = () => vi.mocked(POST).mock.calls.map(([url]) => url);

  // leaving with two unsent fields, the first failing: the form stays, the second's text is intact
  card('py').click();
  await vi.waitFor(() => { if (!document.querySelector('#fl-from')) throw new Error('no form'); }); // opening waits for the queue
  type('#fl-from', 'python:3.13');
  type('#fl-cpu', '4');
  vi.mocked(POST).mockReturnValueOnce(Promise.resolve(answer(false, {errorMessage: 'no'})));
  card('go').click();
  await settle();
  expect(calls()).toEqual(['/edit']); // CPUs was never sent
  expect($('.fl-form-h b').textContent).toBe('py');
  expect($<HTMLInputElement>('#fl-cpu').value).toBe('4');
  expect($<HTMLInputElement>('#fl-from').value).toBe('python:3.13');
  [...root.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent.trim() === 'drop_edit')!.click();
  await settle();
  vi.mocked(POST).mockReset();

  // a draft changing while the check runs: the check's answer is dropped, no dialog
  const edited = (from: string) => answer(true, {content: `labels: [py]\nimage: {from: ${from}}\n`, problems: [], form: {...form, labels: ['py'], from}});
  vi.mocked(POST).mockReturnValueOnce(Promise.resolve(edited('python:3.12')));
  type('#fl-from', 'python:3.12', true);
  await settle();
  let check!: () => void;
  vi.mocked(POST).mockReturnValueOnce(new Promise((resolve) => {
    check = () => resolve(answer(true, {branch: 'fleet/x', title: 't', files: [], apply_notes: [], apply_confirms: []}));
  }));
  vi.mocked(POST).mockReturnValueOnce(Promise.resolve(edited('python:3.14')));
  $<HTMLButtonElement>('.fl-save .fl-bp').click();
  await nextTick();
  type('#fl-from', 'python:3.14', true); // its blur commits during the check, behind it
  check();
  await settle();
  expect(calls()).toEqual(['/edit', '/propose', '/edit']);
  expect(root.querySelector('dialog.fl-mbox[open]')).toBeNull();
  expect($<HTMLButtonElement>('.fl-save .fl-bp').disabled).toBe(false);

  // two Save clicks: one check, one dialog
  vi.mocked(POST).mockReturnValue(Promise.resolve(answer(true, {branch: 'fleet/x', title: 't', files: [], apply_notes: [], apply_confirms: []})));
  $<HTMLButtonElement>('.fl-save .fl-bp').click();
  $<HTMLButtonElement>('.fl-save .fl-bp').click();
  await settle();
  expect(calls().filter((u) => u === '/propose')).toHaveLength(2); // the dropped one above, and this one
  expect(root.querySelectorAll('dialog.fl-mbox[open]')).toHaveLength(1);
  app.unmount();
  root.remove();
});

test('tryLink fills in the first changed template it keeps', () => {
  const d = (op: 'create' | 'update' | 'delete') => ({op, original: '', content: '', count: 1, blob: ''});
  expect(tryLink('/fleet', 'fleet/go-maven', {
    'runners/fleet.yaml': d('update'), 'runners/templates/deploy.yaml': d('delete'), 'runners/templates/maven.yaml': d('create'),
  })).toBe('/fleet?try=fleet%2Fgo-maven&template=maven');
  expect(tryLink('/fleet', 'fleet/go-3', {'runners/fleet.yaml': d('update')})).toBe('/fleet?try=fleet%2Fgo-3');
});

test('readPrefill', () => {
  expect(readPrefill('?label=Rust')).toEqual({label: 'rust', labels: ['rust']});
  expect(readPrefill('?label=rust&labels=rust,GPU')).toEqual({label: 'rust', labels: ['rust', 'gpu']});
  expect(readPrefill('?label=ubuntu_latest')).toBeNull();
  expect(readPrefill('?label=ubuntu-22.04')).toEqual({label: 'ubuntu-22.04', labels: ['ubuntu-22.04']});
  expect(readPrefill('?label=rust&labels=rust,a%20b')).toBeNull();
  expect(readPrefill('')).toBeNull();
});

test('planPrefill', () => {
  const labelsOf = {go: ['go', 'linux'], gpu: ['gpu'], broken: null};
  expect(planPrefill({label: 'rust', labels: ['rust']}, labelsOf)).toEqual({kind: 'new', name: 'rust', labels: ['rust']});
  expect(planPrefill({label: 'rust', labels: ['rust', 'linux']}, labelsOf)).toEqual({kind: 'open', template: 'go', add: ['rust']});
  expect(planPrefill({label: 'rust', labels: ['rust', 'linux', 'gpu']}, labelsOf)).toEqual({kind: 'split', templates: ['go', 'gpu']});
  expect(planPrefill({label: 'broken', labels: ['broken']}, labelsOf)).toEqual({kind: 'taken', name: 'broken', labels: ['broken']});
  expect(planPrefill({label: 'ubuntu-22.04', labels: ['ubuntu-22.04']}, labelsOf)).toEqual({kind: 'new', name: 'ubuntu-22-04', labels: ['ubuntu-22.04']});
});

test('a pipeline link makes its template, and keeps its address until the edits apply', async () => {
  sessionStorage.clear();
  vi.mocked(POST).mockReset();
  window.history.replaceState(null, '', '/-/admin/actions/fleet/edit?label=rust');
  const known: Record<string, string> = {edit_error: 'Edit failed: %s'};
  const texts = new Proxy(known, {get: (o, k: string) => o[k] ?? k});
  const files = [{...head('runners/fleet.yaml', 'go: 1\n'), counts: {go: 1}}];
  const root = document.createElement('div');
  document.body.append(root);
  const answer = (ok: boolean, body: any) => Promise.resolve({ok, status: ok ? 200 : 400, statusText: '', json: () => Promise.resolve(body)} as Response);
  vi.mocked(POST).mockReturnValueOnce(answer(false, {errorMessage: 'the server is restarting'}));
  const app = createApp(FleetEditor, {data: {
    editor: {repo: 'alex/webapp-ci', repo_id: 1, repo_link: '/alex/webapp-ci', branch: 'main', commit: 'abc', refused: '', files},
    edit_link: '/edit', propose_link: '/propose', events: ['push'], texts,
  }});
  app.mount(root);
  await vi.waitFor(() => expect(vi.mocked(POST)).toHaveBeenCalledTimes(1));
  expect(vi.mocked(POST).mock.calls[0][1]).toEqual({data: {file: 'runners/templates/rust.yaml', content: '', ops: [{op: 'new_template', fields: {labels: ['rust'], lifetime: 'per-job'}}]}});
  await vi.waitFor(() => expect(root.textContent).toContain('the server is restarting'));
  expect(vi.mocked(POST)).toHaveBeenCalledTimes(1); // no count for a template that wasn't made
  expect(window.location.search).toBe('?label=rust'); // a reload asks again

  // Retry makes the template, then gives it its count
  vi.mocked(POST).mockReturnValueOnce(answer(true, {content: 'labels: [rust]\n', problems: [], form: {labels: ['rust']}}));
  vi.mocked(POST).mockReturnValueOnce(answer(true, {content: 'go: 1\nrust: 1\n', problems: [], counts: {go: 1, rust: 1}}));
  [...root.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent.trim() === 'retry')!.click();
  await vi.waitFor(() => expect(vi.mocked(POST)).toHaveBeenCalledTimes(3));
  expect(vi.mocked(POST).mock.calls[2][1]).toEqual({data: {file: 'runners/fleet.yaml', content: 'go: 1\n', ops: [{op: 'set_count', template: 'rust', count: 1}]}});
  app.unmount();
  root.remove();
  window.history.replaceState(null, '', '/');
});
