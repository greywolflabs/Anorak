<script setup lang="ts">
import {computed, nextTick, ref} from 'vue';
import {GET, POST} from '../modules/fetch.ts';
import SvgIcon from './SvgIcon.vue';
import FleetChips from './FleetChips.vue';
import FleetFmt from './FleetFmt.ts';
import {
  alreadyTakes, alsoTakes, body, copyFields, format, gib, kindDraft, newDraft, num, pct, presetFor, problemsOf, ready,
  type DeployForm, type DeployResult, type Draft,
} from './AddRunnersDialog.utils.ts';

const props = defineProps<{data: {link: string; fleet_link: string; texts: Record<string, string>}}>();
const t = props.data.texts;
const lang = document.documentElement.lang;

const dialog = ref<HTMLDialogElement | null>(null);
const shown = ref(false);
const form = ref<DeployForm | null>(null);
const draft = ref<Draft | null>(null);
const check = ref<DeployResult | null>(null); // the server's answer to the draft numbered checked
const result = ref<DeployResult | null>(null); // the deploy's, once it ran
const error = ref('');
const stale = ref(false);
const sending = ref(false);
const status = ref<{wanted: number; ready: number; starting: number} | null>(null);

// the checks run one at a time, for the newest draft, so an older answer never lands on a newer draft
const version = ref(0);
const checked = ref(-1);
const checking = ref(false); // reactive, so Deploy's state follows it
let inflight: Promise<void> | null = null;
let timer = 0;
let polling = 0;

const kind = computed(() => form.value?.kinds.find((k) => k.name === draft.value?.kind) ?? null);
const editable = computed(() => !kind.value || kind.value.editable);
const preset = computed(() => form.value?.presets.find((p) => p.id === draft.value?.preset) ?? null);
const freePresets = computed(() => form.value?.presets.filter((p) => form.value!.kinds.every((k) => k.name !== p.name)) ?? []);
const kindName = computed(() => (kind.value ? kind.value.name : preset.value ? presetText(preset.value.id) : ''));

// presetText is a preset's title, or its note with note set: preset_<id> and preset_<id>_note, dashes as underscores
function presetText(id: string, note = false) {
  return id ? t[`preset_${id.replaceAll('-', '_')}${note ? '_note' : ''}`] ?? '' : '';
}
const current = computed(() => checked.value === version.value && !checking.value);
const canDeploy = computed(() => current.value && ready(check.value) && !sending.value && !stale.value);
const problems = computed(() => problemsOf(check.value));
const deployText = computed(() => {
  const d = draft.value!;
  return kind.value ? format(t.deploy_change, kind.value.count, d.count) : format(d.count === 1 ? t.deploy_one : t.deploy_n, d.count);
});

async function getJSON(url: string) {
  const resp = await GET(url);
  const json = await resp.json();
  if (!resp.ok) throw new Error(json.errorMessage ?? resp.statusText);
  return json;
}

async function open() {
  shown.value = true;
  result.value = null;
  status.value = null;
  error.value = '';
  stale.value = false;
  await nextTick();
  dialog.value?.showModal();
  await load();
}

async function load() {
  try {
    form.value = await getJSON(props.data.link);
    draft.value = newDraft(form.value!);
    stale.value = false;
    changed(0);
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err);
  }
}

function close() {
  window.clearTimeout(timer);
  window.clearInterval(polling);
  dialog.value?.close();
  shown.value = false;
  if (result.value) window.location.reload(); // the list and the flash show what the deploy did
}

function pickKind(name: string) {
  const k = form.value!.kinds.find((x) => x.name === name);
  draft.value = k ? kindDraft(k) : newDraft(form.value!);
  changed(0);
}

function pickPreset(id: string) {
  const p = form.value!.presets.find((x) => x.id === id)!;
  draft.value = {...draft.value!, preset: id, fields: copyFields(p.fields)};
  changed(0);
}

function setCount(n: number) {
  draft.value!.count = Math.max(0, Math.min(32, n));
  changed();
}

function toggle(list: 'remove' | 'confirm', v: number | string, on: boolean) {
  const cur = draft.value![list] as (number | string)[];
  (draft.value as Record<string, unknown>)[list] = on ? [...new Set([...cur, v])] : cur.filter((x) => x !== v);
  changed(0);
}

// changed asks the server to check the draft once edits pause
function changed(wait = 300) {
  version.value++;
  window.clearTimeout(timer);
  timer = window.setTimeout(() => void runChecks(), wait);
}

async function runChecks() {
  if (inflight) return inflight;
  checking.value = true;
  inflight = (async () => {
    while (checked.value !== version.value && !stale.value) {
      const at = version.value;
      try {
        const resp = await POST(props.data.link, {data: body(form.value!, draft.value!, true, form.value!.kinds)});
        const json = await resp.json();
        if (resp.status === 409) { // the fleet itself changed: every draft needs the form read again
          stale.value = true;
          error.value = json.error ?? t.stale;
        } else if (!resp.ok) {
          throw new Error(json.errorMessage ?? resp.statusText);
        } else if (at === version.value) {
          check.value = json;
          error.value = '';
          // a removable clash starts ticked: the box says what goes, and only Deploy removes it
          const fresh = (json as DeployResult).clashes.filter((c) => c.removable && !c.busy && !draft.value!.remove.includes(c.id));
          if (fresh.length) {
            draft.value!.remove = [...draft.value!.remove, ...fresh.map((c) => c.id)];
            version.value++;
            continue;
          }
        }
      } catch (err) {
        if (at === version.value) check.value = null; // no answer for this draft, so no Deploy
        error.value = err instanceof Error ? err.message : String(err);
      }
      checked.value = at;
    }
  })().finally(() => {
    inflight = null;
    checking.value = false;
  });
  return inflight;
}

async function deploy() {
  window.clearTimeout(timer); // check the newest draft now rather than after the pause
  await runChecks();
  if (!canDeploy.value) return;
  sending.value = true;
  try {
    const resp = await POST(props.data.link, {data: body(form.value!, draft.value!, false, form.value!.kinds)});
    const json = await resp.json();
    if (resp.status === 409) {
      stale.value = true;
      error.value = json.error ?? t.stale;
    } else if (resp.status === 422) {
      check.value = json;
    } else if (!resp.ok) {
      error.value = json.errorMessage ?? resp.statusText;
    } else {
      result.value = json;
      if (result.value!.applied) startPolling();
    }
  } catch (err) {
    error.value = err instanceof Error ? err.message : String(err);
  } finally {
    sending.value = false;
  }
}

function startPolling() {
  const poll = async () => {
    try {
      status.value = await getJSON(`${props.data.link}/status?template=${encodeURIComponent(result.value!.template)}`);
      if (status.value!.ready >= status.value!.wanted) window.clearInterval(polling);
    } catch {} // the next poll tries again
  };
  void poll();
  polling = window.setInterval(poll, 3000);
}

defineExpose({open});
</script>

<template>
  <dialog v-if="shown" ref="dialog" class="fl-mbox fl-mbox-w" aria-labelledby="fl-add-h" @cancel.prevent="close">
    <!-- after Deploy: what it did, step by step -->
    <template v-if="result">
      <div id="fl-add-h" class="fl-mh">{{ format(result.count === 1 ? t.deploying_one : t.deploying_n, result.count, kindName) }}</div>
      <div class="fl-mb">
        <template v-if="result.pull">
          <div class="fl-okrow"><SvgIcon name="octicon-check" :size="13" class="fl-green"/><span>{{ t.checked }}</span></div>
          <div class="fl-okrow fl-amber">
            <SvgIcon name="octicon-git-pull-request" :size="13"/>
            <FleetFmt :text="t.protected_opened" :args="[{text: result.repo, tag: 'b'}, {text: `#${result.pull.number}`, tag: 'a', href: result.pull.url}]"/>
          </div>
          <div class="fl-pnote fl-okindent">{{ t.protected_merge }}</div>
          <div class="fl-row">
            <span class="tw-flex-1"/>
            <button type="button" class="fl-btn" @click="close">{{ t.close }}</button>
            <a class="fl-btn fl-bp" :href="result.pull.url">{{ format(t.open_pull, result.pull.number) }}</a>
          </div>
        </template>
        <template v-else>
          <div v-if="result.new_repo" class="fl-okrow">
            <SvgIcon name="octicon-check" :size="13" class="fl-green"/><span>{{ t.made_repo }} <a :href="result.repo_link">{{ result.repo }}</a></span>
          </div>
          <div class="fl-okrow">
            <SvgIcon name="octicon-check" :size="13" class="fl-green"/>
            <span>{{ format(t.saved, result.template, result.count) }} <a class="fl-sha" :href="result.commit_link">{{ result.commit?.slice(0, 7) }}</a></span>
          </div>
          <div v-for="name in result.removed" :key="name" class="fl-okrow">
            <SvgIcon name="octicon-check" :size="13" class="fl-green"/><span>{{ format(t.removed, name) }}</span>
          </div>
          <div v-for="e in result.remove_errors" :key="e" class="fl-okrow fl-red">
            <SvgIcon name="octicon-x" :size="13"/><span>{{ format(t.remove_failed, e) }}</span>
          </div>
          <div v-if="result.apply_error" class="fl-okrow fl-red">
            <SvgIcon name="octicon-x" :size="13"/><span>{{ format(t.apply_failed, result.apply_error) }}</span>
          </div>
          <template v-else-if="result.applied === 'building'">
            <div class="fl-okrow"><span class="fl-spin"/><span>{{ t.building }}</span></div>
          </template>
          <template v-else>
            <div class="fl-okrow">
              <SvgIcon v-if="status && status.ready >= status.wanted" name="octicon-check" :size="13" class="fl-green"/>
              <span v-else class="fl-spin"/>
              <span>{{ t.starting }} · <b>{{ format(t.ready_of, status?.ready ?? 0, status?.wanted ?? result.count) }}</b></span>
            </div>
            <div class="fl-pnote fl-okindent">{{ t.first_start }}</div>
          </template>
          <div class="fl-row">
            <span class="tw-flex-1"/>
            <a class="fl-btn" :href="data.fleet_link">{{ t.open_fleet }}</a>
            <button type="button" class="fl-btn fl-bp" @click="close">{{ t.close }}</button>
          </div>
        </template>
      </div>
    </template>

    <!-- the form -->
    <template v-else>
      <div id="fl-add-h" class="fl-mh">
        {{ t.title }}<span v-if="form && form.kinds.length" class="fl-faint fl-normal"> · {{ format(t.fleet_in, form.repo) }}</span>
      </div>
      <div class="fl-mb">
        <div v-if="!form || !draft" class="fl-faint">{{ error || t.reading }}</div>
        <template v-else-if="form.refused">
          <div class="fl-err">{{ form.refused }}</div>
          <div class="fl-row"><span class="tw-flex-1"/><a class="fl-btn" :href="data.fleet_link">{{ t.open_fleet }}</a></div>
        </template>
        <template v-else>
          <div>
            <span class="fl-lbl">{{ t.kind }}</span>
            <div v-if="form.kinds.length" class="fl-pick" role="radiogroup" :aria-label="t.kind">
              <button
                v-for="k in form.kinds" :key="k.name" type="button" class="fl-pc" :class="{on: draft.kind === k.name}" role="radio"
                :aria-checked="draft.kind === k.name" @click="pickKind(k.name)"
              >
                <b>{{ k.name }}</b>
                <span>{{ format(t.kind_running, k.count) }} · {{ k.form?.lifetime === 'per-job' ? t.fresh_short : t.stays_short }}</span>
              </button>
              <button
                v-if="freePresets.length" type="button" class="fl-pc fl-pc-new" :class="{on: !draft.kind}" role="radio" :aria-checked="!draft.kind"
                @click="pickKind('')"
              >
                {{ t.new_kind }}
              </button>
            </div>
            <span v-if="!draft.kind" class="fl-in fl-sel" :class="{'fl-sel-gap': form.kinds.length}">
              <b>{{ kindName }}</b>
              <span v-if="preset && presetText(preset.id, true)" class="fl-faint">· {{ presetText(preset.id, true) }}</span>
              <span v-if="preset && preset.fields.from" class="fl-faint">· {{ preset.fields.from }}</span>
              <span class="tw-flex-1"/>
              <SvgIcon name="octicon-triangle-down" :size="12"/>
              <select :value="draft.preset" :aria-label="t.kind" :disabled="sending" @change="pickPreset(($event.target as HTMLSelectElement).value)">
                <option v-for="p in freePresets" :key="p.id" :value="p.id">{{ presetText(p.id) }}</option>
              </select>
            </span>
          </div>
          <div v-if="!draft.kind && draft.preset === 'custom'">
            <label class="fl-lbl" for="fl-add-from">{{ t.from }}</label>
            <input id="fl-add-from" v-model="draft.fields.from" class="fl-in fl-mono" placeholder="docker.io/library/node:24" @input="changed()">
          </div>
          <div class="fl-g2">
            <div>
              <span class="fl-lbl">{{ t.labels }} <span class="fl-faint">· {{ t.labels_hint }}</span></span>
              <FleetChips
                :items="draft.fields.labels" :add="t.add_label" :label="t.labels" :remove="t.remove" :disabled="!editable || sending"
                @change="draft.fields.labels = $event; changed(0)"
              />
            </div>
            <div>
              <span class="fl-lbl">{{ t.how_many }}</span>
              <div class="fl-row">
                <span class="fl-ctr" :class="{'fl-changed': kind && draft.count !== kind.count}">
                  <button type="button" :aria-label="t.fewer" :disabled="draft.count <= 0 || sending" @click="setCount(draft.count - 1)">−</button>
                  <b>{{ draft.count }}</b>
                  <button type="button" :aria-label="t.more" :disabled="draft.count >= 32 || sending" @click="setCount(draft.count + 1)">+</button>
                </span>
                <span class="fl-faint fl-small">{{ kind && draft.count !== kind.count ? format(t.was, kind.count) : t.up_to }}</span>
              </div>
            </div>
          </div>
          <template v-if="editable">
            <div class="fl-g2">
              <div>
                <label class="fl-lbl" for="fl-add-cpu">{{ t.cpus }}</label>
                <input id="fl-add-cpu" v-model="draft.fields.cpu" class="fl-in" inputmode="decimal" :disabled="sending" @input="changed()">
              </div>
              <div>
                <label class="fl-lbl" for="fl-add-memory">{{ t.memory }}</label>
                <input id="fl-add-memory" v-model="draft.fields.memory" class="fl-in" :disabled="sending" @input="changed()">
              </div>
            </div>
            <div>
              <span id="fl-add-life" class="fl-lbl">{{ t.each_runner }}</span>
              <div class="fl-life" role="radiogroup" aria-labelledby="fl-add-life">
                <label class="fl-lo" :class="{on: draft.fields.lifetime !== 'per-job'}">
                  <input type="radio" class="fl-rad" value="long-lived" :checked="draft.fields.lifetime !== 'per-job'" :disabled="sending" @change="draft.fields.lifetime = 'long-lived'; changed(0)">
                  <span><b>{{ t.stays_up }}</b><span>{{ t.stays_up_hint }}</span></span>
                </label>
                <label class="fl-lo" :class="{on: draft.fields.lifetime === 'per-job'}">
                  <input type="radio" class="fl-rad" value="per-job" :checked="draft.fields.lifetime === 'per-job'" :disabled="sending" @change="draft.fields.lifetime = 'per-job'; changed(0)">
                  <span><b>{{ t.fresh }}</b><span>{{ t.fresh_hint }}</span></span>
                </label>
              </div>
            </div>
          </template>
          <div v-else class="fl-pnote">{{ format(t.count_only, draft.kind) }} <a :href="`${data.fleet_link}/edit`">{{ t.edit_on_fleet }}</a></div>

          <template v-if="check?.capacity">
            <div class="fl-sec">
              {{ t.this_machine }} <span class="fl-hint">{{ t.after_deploy }}</span><span class="tw-flex-1"/>
              <span class="fl-tag" :class="check.capacity.limits ? 'fl-tag-ok' : 'fl-tag-warn'">
                <SvgIcon :name="check.capacity.limits ? 'octicon-check' : 'octicon-alert'" :size="12"/>{{ check.capacity.limits ? t.limits_enforced : t.limits_not }}
              </span>
            </div>
            <div class="fl-cr">
              <span class="fl-dim">{{ t.cpus_short }}</span>
              <span class="fl-bar"><i class="fl-f" :style="{width: pct(check.capacity.peak_cpus, check.capacity.cpus)}"/></span>
              <FleetFmt class="fl-dim" :text="t.of_cpus" :args="[{text: num(check.capacity.peak_cpus), tag: 'b'}, {text: num(check.capacity.cpus)}]"/>
            </div>
            <div class="fl-cr">
              <span class="fl-dim">{{ t.memory_short }}</span>
              <span class="fl-bar"><i class="fl-f" :style="{width: pct(check.capacity.peak_memory, check.capacity.memory)}"/></span>
              <FleetFmt class="fl-dim" :text="t.of_gib" :args="[{text: num(check.capacity.peak_memory / gib), tag: 'b'}, {text: num(check.capacity.memory / gib)}]"/>
            </div>
          </template>

          <div v-for="c in check?.clashes ?? []" :key="c.id" class="fl-warn2">
            <div class="fl-wt">
              <SvgIcon name="octicon-alert" :size="13" class="fl-amber"/>
              <FleetFmt :text="t.clash" :args="[{text: c.name, tag: 'b'}, {text: '', list: alreadyTakes(c, draft.fields.labels), lang, cls: 'fl-tcode'}]"/>
            </div>
            <label v-if="c.removable" class="fl-cb fl-wcb">
              <input type="checkbox" :checked="draft.remove.includes(c.id)" :disabled="sending" @change="toggle('remove', c.id, ($event.target as HTMLInputElement).checked)">
              <span>{{ t.remove_it }} <span class="fl-faint">· {{ c.busy ? t.remove_busy : t.remove_idle }}</span></span>
            </label>
            <div v-else class="fl-wt fl-red"><span>{{ c.problem }}</span></div>
            <div v-for="l in alsoTakes(c, draft.fields.labels)" :key="l" class="fl-wt fl-faint">
              <SvgIcon name="octicon-info" :size="13"/>
              <FleetFmt
                :text="presetFor(form.presets, l) ? t.also_takes_preset : t.also_takes"
                :args="[{text: l, cls: 'fl-tcode'}, {text: presetText(presetFor(form.presets, l)?.id ?? ''), tag: 'b'}]"
              />
            </div>
          </div>

          <label v-if="check?.needs.includes('limits') || draft.confirm.includes('limits')" class="fl-cb">
            <input type="checkbox" :checked="draft.confirm.includes('limits')" @change="toggle('confirm', 'limits', ($event.target as HTMLInputElement).checked)">
            <span>{{ t.confirm_limits }}</span>
          </label>
          <label v-if="check?.needs.includes('capacity') || draft.confirm.includes('capacity')" class="fl-cb">
            <input type="checkbox" :checked="draft.confirm.includes('capacity')" @change="toggle('confirm', 'capacity', ($event.target as HTMLInputElement).checked)">
            <span>{{ t.confirm_capacity }}</span>
          </label>

          <div v-if="form.new_repo" class="fl-info">
            <SvgIcon name="octicon-lock" :size="13"/><FleetFmt :text="t.new_repo" :args="[{text: form.repo, tag: 'b'}]"/>
          </div>
          <div v-if="check?.protected" class="fl-info">
            <SvgIcon name="octicon-git-pull-request" :size="13"/><span>{{ t.protected_note }}</span>
          </div>
          <div v-if="kind && editable" class="fl-pnote">{{ t.replace_note }}</div>
          <div v-for="p in problems" :key="p" class="fl-err">{{ p }}</div>
          <div v-if="error" class="fl-err fl-pre">{{ error }}</div>
          <div class="fl-row">
            <a class="fl-lnk fl-small" :href="data.fleet_link">{{ t.more_settings }}</a>
            <span class="tw-flex-1"/>
            <button v-if="stale" type="button" class="fl-btn" @click="load">{{ t.reload }}</button>
            <button type="button" class="fl-btn" :disabled="sending" @click="close">{{ t.cancel }}</button>
            <button type="button" class="fl-btn fl-bp" :disabled="!canDeploy" @click="deploy">{{ deployText }}</button>
          </div>
        </template>
      </div>
    </template>
  </dialog>
</template>
