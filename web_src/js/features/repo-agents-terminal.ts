import {createApp} from 'vue';

export async function initRepoAgentTerminal() {
  const el = document.querySelector<HTMLElement>('#repo-agent-terminal');
  if (!el) return;
  try {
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
