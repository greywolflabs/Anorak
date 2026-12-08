// as services/anorak/agents_model_choices.go gives them
export type ModelChoice = {id: string, name: string, efforts: string[], default?: boolean};
export type EngineChoices = {name: string, models: ModelChoice[], efforts: string[]};
export type PickOption = {value: string, label: string, model?: string, unlisted?: boolean, tile?: string, hint?: string}; // tile: an engine, shown as its letter
export type PickTexts = {default: string, default_named: string, unlisted: string};

const fill = (text: string, value: string) => text.replace('%[1]s', () => value);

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

export function matches(option: PickOption, filter: string): boolean {
  const f = filter.trim().toLowerCase();
  return !f || option.label.toLowerCase().includes(f) || Boolean(option.model?.toLowerCase().includes(f));
}
