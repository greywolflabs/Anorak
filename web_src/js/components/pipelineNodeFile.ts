import {computed, ref} from 'vue';

type Queue = (task: (live: () => boolean, failed: () => void) => Promise<void>) => Promise<void>;

// useAppliedText is a text field whose edits apply through the page's queue: the text is read when its request reaches
// the queue's front, and an edit stays dirty, with its error, until a request for it succeeds. send answers '' when the
// text applied, else why not, and nothing once a discard made the request stale.
export function useAppliedText(initial: string, queue: Queue, send: (content: string, live: () => boolean) => Promise<string | null>) {
  const text = ref(initial);
  const dirty = ref(false); // typed but not applied
  const failed = ref(false); // its last request failed: Propose waits until it applies or is discarded
  const error = ref('');

  function apply(force = false): Promise<void> {
    if (!dirty.value && !force) return Promise.resolve();
    return queue(async (live, markFailed) => {
      const content = text.value;
      let msg: string | null;
      try {
        msg = await send(content, live);
      } catch (err) {
        msg = String(err);
      }
      if (msg === null || !live()) return;
      error.value = msg;
      failed.value = msg !== '';
      if (failed.value) markFailed();
      if (!failed.value && text.value === content) dirty.value = false;
    });
  }

  function reset(to: string) {
    text.value = to;
    dirty.value = failed.value = false;
    error.value = '';
  }

  return {text, dirty, failed, error, apply, reset};
}

// readyFor answers why a file operation can't go now, '' when it can: it waits for the queued edits first, so the check
// sees how the last one ended.
export async function readyFor(drain: () => Promise<unknown>, blocked?: () => string): Promise<string> {
  await drain();
  return blocked?.() ?? '';
}

// inputTypes are the types a node file's input may have, as the type select lists them.
export const inputTypes = ['string', 'text', 'number', 'boolean', 'choice', 'list'];

// nodeFileOps turns the kind cards' ops, which name a node page's with.<key>, into a node file's runs.with.<key>.
export function nodeFileOps(ops: Record<string, unknown>[]): Record<string, unknown>[] {
  return ops.map((op) => typeof op.field === 'string' && op.field.startsWith('with.') ? {...op, field: `runs.${op.field}`} : op);
}

// renameQueue resolves the inputs that queued edits name through the renames queued before them, in queue order: an
// edit takes its place (mark) when it's queued, and at the queue's front follows only the earlier renames that haven't
// been refused. A refused rename is dropped within its own turn, an applied one once the queue has drained.
export function renameQueue() {
  type Rename = {seq: number; from: string; to: string};
  let last = 0;
  let renames: Rename[] = [];
  const mark = () => last;
  function follow(name: string, at: number): string {
    for (const r of renames) {
      if (r.seq <= at && r.from === name) name = r.to;
    }
    return name;
  }
  // rename queues name's rename to to through run, which gets the name to rename, read at the queue's front, and calls
  // applied within its turn
  async function rename(name: string, to: string, run: (from: () => string, applied: (ok: boolean) => void) => Promise<void>, drain: () => Promise<unknown>) {
    const at = last;
    const r: Rename = {seq: ++last, from: follow(name, at), to};
    renames.push(r);
    const drop = () => renames = renames.filter((x) => x !== r);
    let ok = false;
    try {
      await run(() => r.from = follow(name, at), (applied) => {
        ok = applied;
        if (!applied) drop();
      });
      if (ok) await drain();
    } finally {
      drop();
    }
  }
  return {mark, follow, rename, clear: () => renames = []};
}

// followRename follows the renames still queued from a name to the one it will have once they apply.
export function followRename(renames: Map<string, string>, name: string): string {
  const seen = new Set([name]);
  while (renames.has(name) && !seen.has(renames.get(name)!)) {
    name = renames.get(name)!;
    seen.add(name);
  }
  return name;
}

// useTypedFields holds what's typed into each field, by key, until the edit its change starts has answered: the field
// shows it over the view's value, so an answer or a refusal elsewhere re-renders the form without losing it, and a field
// is dirty only while it holds typing. A refused edit's field then shows the value the file still has.
export function useTypedFields() {
  const typed = ref<Record<string, string>>({});
  const set = (key: string, value: string) => typed.value = {...typed.value, [key]: value};
  function drop(key: string) {
    const next = {...typed.value};
    delete next[key];
    typed.value = next;
  }
  const dirty = computed(() => Object.keys(typed.value).length > 0);
  // bind is an input's value and listeners; commit starts the edit, and the typing goes once it ends unless typed over
  function bind(key: string, value: string, commit: (value: string) => unknown) {
    return {
      value: Object.hasOwn(typed.value, key) ? typed.value[key] : value,
      onInput: (e: Event) => set(key, (e.target as HTMLInputElement).value),
      onChange: async (e: Event) => {
        const v = (e.target as HTMLInputElement).value;
        set(key, v);
        try {
          await commit(v);
        } finally {
          if (typed.value[key] === v) drop(key);
        }
      },
    };
  }
  return {typed, dirty, bind, drop, clear: () => typed.value = {}};
}
export type TypedFields = ReturnType<typeof useTypedFields>;
