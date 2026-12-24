import {createApp} from 'vue';

// Site Administration → Agents: the box of agents from the ACP list, and its Add page
export async function initAdminACPAgents() {
  for (const [id, load] of [
    ['admin-acp-agents', () => import('../components/AdminACPAgents.vue')],
    ['admin-acp-add', () => import('../components/AdminACPAdd.vue')],
  ] as const) {
    const el = document.querySelector<HTMLElement>(`#${id}`);
    if (!el) continue;
    try {
      const {default: component} = await load();
      const props: Record<string, unknown> = {url: el.getAttribute('data-url')!, texts: JSON.parse(el.getAttribute('data-texts')!)};
      if (el.hasAttribute('data-back')) props.back = el.getAttribute('data-back');
      if (el.hasAttribute('data-connect')) props.connect = el.getAttribute('data-connect');
      createApp(component, props).mount(el);
    } catch (err) {
      console.error(`${id} failed to load`, err);
      el.textContent = el.getAttribute('data-load-failed');
    }
  }
}
