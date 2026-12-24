import {createApp} from 'vue';
import {registerGlobalInitFunc} from '../modules/observer.ts';
import {liveFragment} from './agents/live-fragment.ts';

// a project's pages (docs/anorak/agents.md, "The project's page")
async function initProjectFiles(el: HTMLElement) {
  const {default: ProjectFiles} = await import('../components/ProjectFiles.vue');
  createApp(ProjectFiles, {data: JSON.parse(el.getAttribute('data-props')!)}).mount(el);
}

async function initProjectCompare(el: HTMLElement) {
  const {default: ProjectCompare} = await import('../components/ProjectCompare.vue');
  createApp(ProjectCompare, {data: JSON.parse(el.getAttribute('data-props')!)}).mount(el);
}

export function initProjectFilesPage() {
  registerGlobalInitFunc('initProjectFiles', initProjectFiles);
  registerGlobalInitFunc('initProjectCompare', initProjectCompare);
  registerGlobalInitFunc('initProjectHistory', (el: HTMLElement) => { liveFragment(el, el.getAttribute('data-live-url')!, ['agent-tasks']) }); // History's first page follows new changes
}
