// as services/anorak/agents_model_choices.go gives them
export type ModelChoice = {id: string, name: string, efforts: string[], default?: boolean};
export type ModelGroup = {server: string, source: string, answers: boolean, checked: number, models: ModelChoice[]};
export type EngineChoices = {name: string, models: ModelChoice[], efforts: string[], groups?: ModelGroup[]};
// tile: an engine, shown as its letter, with a dot when onServer; server: the model server a model is on, shown beside it once picked
export type PickOption = {value: string, label: string, model?: string, unlisted?: boolean, tile?: string, onServer?: boolean, hint?: string, server?: string, disabled?: boolean};
export type PickTexts = {default: string, default_named: string, unlisted: string};
// a picker's group: a model server's has its source's badge and, when it doesn't answer, when it was checked
export type PickGroup = {label: string, options: PickOption[], badge?: string, source?: string, checked?: number};
export type ServerTexts = {sign_in: string, yours: string, admin: string};
export type ServerModel = {model: string, server: string, source: string};

const fill = (text: string, value: string) => text.replace('%[1]s', () => value);

// a model server's model as one picker value: a model ID holds no "@", a source no ":"
export const serverValue = (m: ServerModel) => (m.server ? `${m.model}@${m.source}:${m.server}` : m.model);

export function parseValue(value: string): ServerModel {
  const at = value.indexOf('@');
  if (at < 0) return {model: value, server: '', source: ''};
  const rest = value.slice(at + 1);
  const colon = rest.indexOf(':');
  return {model: value.slice(0, at), source: rest.slice(0, colon), server: rest.slice(colon + 1)};
}

const sameServer = (g: ModelGroup, m: ServerModel) => g.source === m.source && g.server.toLowerCase() === m.server.toLowerCase();

// the engine's own models under its sign-in, then a group per model server, its models greyed out while it doesn't
// answer; a model of a server that's gone stays offered under its name, so a saved one never changes by itself
export function modelGroups(engine: string, choices: EngineChoices | undefined, current: ServerModel, texts: PickTexts & ServerTexts, required = false): PickGroup[] {
  const own = modelOptions(choices, current.server ? '' : current.model, texts, required);
  const servers = [...(choices?.groups ?? [])];
  if (current.server && servers.every((g) => !sameServer(g, current))) servers.push({server: current.server, source: current.source, answers: false, checked: 0, models: []});
  if (!servers.length) return [{label: engine, options: own}];
  return [{label: fill(texts.sign_in, engine), options: own}, ...servers.map((g) => {
    const options: PickOption[] = g.models.map((m) => ({value: serverValue({model: m.id, server: g.server, source: g.source}), label: m.name || m.id, model: m.id, server: g.server, disabled: !g.answers}));
    if (sameServer(g, current) && g.models.every((m) => m.id !== current.model)) {
      options.push({value: serverValue(current), label: fill(texts.unlisted, current.model), model: current.model, server: g.server, unlisted: true});
    }
    return {label: g.server, options, badge: g.source === 'admin' ? texts.admin : texts.yours, source: g.source, checked: g.answers ? undefined : g.checked};
  })];
}

// the default model's for "", the engine's when no model is the default or the model isn't listed
export function modelEfforts(choices: EngineChoices | undefined, model: string): string[] {
  if (!choices) return [];
  const m = choices.models.find((c) => (model ? c.id === model : c.default));
  return m ? m.efforts : choices.efforts;
}

// the current value stays offered when it isn't listed, so a saved one never changes by itself
export function modelOptions(choices: EngineChoices | undefined, current: string, texts: PickTexts, required = false): PickOption[] {
  const models = choices?.models ?? [];
  const options: PickOption[] = [];
  if (!required) {
    const def = models.find((m) => m.default);
    options.push({value: '', label: def ? fill(texts.default_named, def.name) : texts.default});
  }
  for (const m of models) options.push({value: m.id, label: m.name || m.id, model: m.id});
  if (current && models.every((m) => m.id !== current)) options.push({value: current, label: fill(texts.unlisted, current), model: current, unlisted: true});
  return options;
}

export function effortOptions(efforts: string[], current: string, texts: Omit<PickTexts, 'default_named'>, label = (e: string) => e): PickOption[] {
  if (!efforts.length && !current) return [];
  const options: PickOption[] = [{value: '', label: texts.default}, ...efforts.map((e) => ({value: e, label: label(e)}))];
  if (current && !efforts.includes(current)) options.push({value: current, label: fill(texts.unlisted, label(current)), unlisted: true});
  return options;
}

// a model's label from the choices, under its model server's name when it's on one
export function serverModelLabel(choices: EngineChoices | undefined, m: ServerModel): string {
  const g = choices?.groups?.find((x) => sameServer(x, m));
  const label = g?.models.find((x) => x.id === m.model)?.name || m.model;
  return `${label} · ${m.server}`;
}

export function matches(option: PickOption, filter: string): boolean {
  const f = filter.trim().toLowerCase();
  return !f || option.label.toLowerCase().includes(f) || Boolean(option.model?.toLowerCase().includes(f));
}
