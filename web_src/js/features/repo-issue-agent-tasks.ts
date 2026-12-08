import {createApp} from 'vue';
import IssueAgentTasks from '../components/IssueAgentTasks.vue';
import {registerGlobalInitFunc} from '../modules/observer.ts';

// the issue sidebar's Agent tasks section (templates/repo/issue/sidebar/agent_tasks.tmpl)
export function initRepoIssueAgentTasks() {
  registerGlobalInitFunc('initRepoIssueAgentTasks', (el) => {
    createApp(IssueAgentTasks, JSON.parse(el.getAttribute('data-props')!)).mount(el);
  });
}
