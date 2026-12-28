import {GET} from '../../modules/fetch.ts';
import type {LanguageAnswer, LanguageSource} from '../../modules/prompt-editor/language-menu.ts';

// languageSource is the code box menu's source for a prompt box's form: {repo}/agents/languages for the repository the
// form names in data-action (Home's picker changes it).
export function languageSource(form: HTMLFormElement): LanguageSource {
  return languageSourceFor(() => {
    const action = form.getAttribute('data-action');
    return action ? `${action}/languages` : null;
  });
}

// languageSourceFor asks the URL urlOf gives, once per URL; a failure is asked again next time
export function languageSourceFor(urlOf: () => string | null): LanguageSource {
  const answers = new Map<string, Promise<LanguageAnswer>>();
  const ask = async (files: string[]): Promise<LanguageAnswer | null> => {
    const url = urlOf();
    if (!url) return null;
    let asked = answers.get(url);
    if (!asked) {
      asked = (async () => {
        const resp = await GET(`${url}?${new URLSearchParams({files: files.join(',')})}`);
        if (!resp.ok) throw new Error(`languages: ${resp.status}`);
        return await resp.json() as LanguageAnswer;
      })();
      answers.set(url, asked);
    }
    let got: LanguageAnswer;
    try {
      got = await asked;
    } catch (err) {
      if (answers.get(url) === asked) answers.delete(url);
      throw err;
    }
    return urlOf() === url ? got : ask(files); // another repository was picked meanwhile
  };
  return ask;
}
