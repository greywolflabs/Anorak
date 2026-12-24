import {createApp} from 'vue';

export async function initRepoAgentTerminal() {
  const el = document.querySelector<HTMLElement>('#repo-agent-terminal');
  if (!el) return;
  try {
    const taskTerminal = el.getAttribute('data-task-terminal');
    if (taskTerminal) { // opened from a task: its words, its notice lines and its way back
      const {terminal, facts, facts_url, saved_url, project} = JSON.parse(taskTerminal);
      const {default: AgentTaskTerminalPage} = await import('../components/AgentTaskTerminalPage.vue');
      createApp(AgentTaskTerminalPage, {task: Number(el.getAttribute('data-task')), terminal, facts, factsUrl: facts_url, savedUrl: saved_url, project}).mount(el);
      return;
    }
    const {default: AgentTerminal} = await import('../components/AgentTerminal.vue');
    createApp(AgentTerminal, {
      socketUrl: el.getAttribute('data-socket-url')!,
      task: el.getAttribute('data-task')!,
      signInUrl: el.getAttribute('data-sign-in-url')!,
      texts: JSON.parse(el.getAttribute('data-texts')!),
    }).mount(el);
  } catch (err) {
    console.error('AgentTerminal failed to load', err);
    el.textContent = el.getAttribute('data-load-failed');
  }
}
