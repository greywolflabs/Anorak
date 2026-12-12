import {createApp} from 'vue';

export async function initAgentHostModelServer() {
  const el = document.querySelector<HTMLElement>('#agent-host-model-server');
  if (!el) return;
  try {
    const {default: AgentHostModelServer} = await import('../components/AgentHostModelServer.vue');
    createApp(AgentHostModelServer, {
      host: JSON.parse(el.getAttribute('data-host')!),
      serversUrl: el.getAttribute('data-servers-url')!,
      texts: JSON.parse(el.getAttribute('data-texts')!),
    }).mount(el);
  } catch (err) {
    console.error('AgentHostModelServer failed to load', err);
    el.textContent = el.getAttribute('data-load-failed');
  }
}
