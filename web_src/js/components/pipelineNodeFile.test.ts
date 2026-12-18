import {followRename, nodeFileOps, readyFor, renameQueue, useAppliedText, useTypedFields} from './pipelineNodeFile.ts';

test('a failed edit stays dirty with its error until a retry applies it', async () => {
  const queue = async (task: (live: () => boolean, failed: () => void) => Promise<void>) => {
    await Promise.resolve(); // the task reaches the front after the edits typed meanwhile
    await task(() => true, () => {});
  };
  const answers = ['the server is down', '', ''];
  const sent: string[] = [];
  const f = useAppliedText('a', queue, (content) => {
    sent.push(content);
    return Promise.resolve(answers.shift()!);
  });
  f.text.value = 'ab';
  f.dirty.value = true;
  const first = f.apply();
  f.text.value = 'abc'; // typed before the request reached the front: the request takes it
  await first;
  expect(sent).toEqual(['abc']);
  expect([f.dirty.value, f.failed.value, f.error.value]).toEqual([true, true, 'the server is down']);
  await f.apply(true);
  expect(sent).toEqual(['abc', 'abc']);
  expect([f.dirty.value, f.failed.value, f.error.value]).toEqual([false, false, '']);
  f.text.value = 'x';
  f.dirty.value = true;
  await f.apply();
  f.reset('a'); // a discard
  expect([f.text.value, f.dirty.value, f.failed.value]).toEqual(['a', false, false]);
});

test('a rename or delete waits for the queued YAML edit and is refused while it failed', async () => {
  let pending = Promise.resolve();
  const queue = (task: (live: () => boolean, failed: () => void) => Promise<void>) => {
    pending = (async () => {
      await Promise.resolve();
      await task(() => true, () => {});
    })();
    return pending;
  };
  const drain = () => pending;
  const answers = ['the server is down', ''];
  const f = useAppliedText('a', queue, () => Promise.resolve(answers.shift()!));
  const unapplied = () => (f.failed.value ? "Your last YAML edit didn't apply: retry it or discard your changes" : '');
  f.text.value = 'b';
  f.dirty.value = true;
  const first = f.apply(); // the dialog opens before the edit's answer
  expect(await readyFor(drain, unapplied)).toBe("Your last YAML edit didn't apply: retry it or discard your changes");
  await first;
  const retry = f.apply(true);
  expect(await readyFor(drain, unapplied)).toBe('');
  await retry;
  expect(await readyFor(drain)).toBe(''); // the canvas has no YAML of its own
});

test('the kind cards edit runs.with, and queued renames are followed', () => {
  expect(nodeFileOps([{op: 'set_field', field: 'with.prompt', value: 'x'}, {op: 'set_fail_if', rows: []}])).toEqual([
    {op: 'set_field', field: 'runs.with.prompt', value: 'x'}, {op: 'set_fail_if', rows: []},
  ]);
  const renames = new Map([['a', 'b'], ['b', 'c'], ['x', 'y'], ['y', 'x']]);
  expect([followRename(renames, 'a'), followRename(renames, 'c'), followRename(renames, 'x')]).toEqual(['c', 'c', 'y']);
});

test('a refused edit resets its own field and keeps the typing in another', async () => {
  const f = useTypedFields();
  let answer = () => {};
  const edit = () => new Promise<void>((resolve) => answer = resolve); // queued until the server answers
  const change = (key: string, value: string) => f.bind(key, 'old', edit).onChange({target: {value}} as unknown as Event);
  const type = (key: string, value: string) => f.bind(key, 'old', edit).onInput({target: {value}} as unknown as Event);
  change('name', 'refused');
  type('description', 'half typed');
  expect([f.bind('name', 'old', edit).value, f.dirty.value]).toEqual(['refused', true]);
  answer(); // the edit answers, refused: the view still says old
  await new Promise((r) => setTimeout(r, 0));
  expect(f.bind('name', 'old', edit).value).toBe('old');
  expect(f.bind('description', 'old', edit).value).toBe('half typed');
  expect(f.dirty.value).toBe(true);

  change('name', 'first');
  type('name', 'typed over'); // typed again while the edit was queued: that typing stays
  answer();
  await new Promise((r) => setTimeout(r, 0));
  expect(f.bind('name', 'new', edit).value).toBe('typed over');
});

test('an edit follows only the renames queued before it, as each one answers', async () => {
  // rename A to B, edit A, rename to C, all queued before the first answer
  for (const [refused, cExists, lands, final] of [
    [false, false, 'B', ['C']], // the edit lands on B, then B becomes C
    [false, true, 'B', ['B', 'C']], // C is taken, so the second rename is refused
    [true, false, 'A', ['C']], // the first rename is refused: the edit lands on A, then A becomes C
  ] as const) {
    let names = cExists ? ['A', 'C'] : ['A'];
    let tail: Promise<void> = Promise.resolve();
    const queue = (task: () => void) => { // one task at a time, in order
      const before = tail;
      tail = (async () => {
        await before;
        task();
      })();
      return tail;
    };
    const renames = renameQueue();
    const edited: string[] = [];
    const rename = (name: string, to: string, refuse: boolean) => renames.rename(name, to, (from, applied) => queue(() => {
      const ok = !refuse && names.includes(from()) && !names.includes(to);
      if (ok) names = names.map((n) => n === from() ? to : n);
      applied(ok);
    }), () => tail);
    const first = rename('A', 'B', refused);
    const at = renames.mark();
    const edit = queue(() => {
      edited.push(renames.follow('A', at));
    });
    const second = rename('A', 'C', false); // typed into the row that still shows A
    await Promise.all([first, edit, second]);
    expect(edited).toEqual([lands]);
    expect(names).toEqual(final);
    expect(renames.follow('A', renames.mark())).toBe('A'); // nothing left once the queue drained
  }
});
