import {createApp} from 'vue';

export async function initRepoAgentTask() {
  const el = document.querySelector<HTMLElement>('#repo-agent-task');
  if (!el) return;
  try {
    const {default: AgentTask} = await import('../components/AgentTask.vue');
    createApp(AgentTask, {
      state: JSON.parse(el.getAttribute('data-state')!),
      stateUrl: el.getAttribute('data-state-url')!,
      eventsUrl: el.getAttribute('data-events-url')!,
      liveUrl: el.getAttribute('data-live-url')!,
      taskUrl: el.getAttribute('data-task-url')!,
      repoId: Number(el.getAttribute('data-repo-id')),
      attach: JSON.parse(el.getAttribute('data-attach')!),
      savedUrl: el.getAttribute('data-saved-url')!,
      pullsUrl: el.getAttribute('data-pulls-url')!,
      artifactsUrl: el.getAttribute('data-artifacts-url')!,
      memoryUrl: el.getAttribute('data-memory-url') ?? '',
      repoMemoryUrl: el.getAttribute('data-repo-memory-url') ?? '',
      repoName: el.getAttribute('data-repo-name')!,
      languagesUrl: el.getAttribute('data-languages-url')!,
      texts: JSON.parse(el.getAttribute('data-texts')!),
      where: el.hasAttribute('data-where') ? JSON.parse(el.getAttribute('data-where')!) : null,
      terminal: el.hasAttribute('data-terminal') ? JSON.parse(el.getAttribute('data-terminal')!) : null,
      layout: el.hasAttribute('data-layout') ? JSON.parse(el.getAttribute('data-layout')!) : null,
      layoutUrl: el.getAttribute('data-layout-url') ?? '',
      voice: el.hasAttribute('data-voice-typing') ? JSON.parse(el.getAttribute('data-voice-typing')!) : null,
    }).mount(el);
  } catch (err) {
    console.error('AgentTask failed to load', err); // the page keeps its server-rendered head and first instruction
  }
}
