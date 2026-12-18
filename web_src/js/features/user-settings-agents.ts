import {createApp} from 'vue';

export async function initUserSettingsAgents() {
  await Promise.all([initConnections(), initMCPConnections(), initAgentProfiles(), initRepoDefaults()]);
}

async function initAgentProfiles() {
  const el = document.querySelector<HTMLElement>('#user-settings-agent-profiles');
  if (!el) return;
  const json = (name: string) => JSON.parse(el.getAttribute(`data-${name}`)!);
  try {
    const {default: AgentProfiles} = await import('../components/AgentProfiles.vue');
    createApp(AgentProfiles, {
      url: el.getAttribute('data-url')!,
      initial: json('card'),
      engines: json('engines'),
      connected: json('connected'),
      choices: json('choices'),
      pickTexts: json('pick-texts'),
      texts: json('texts'),
      limit: Number(el.getAttribute('data-limit')),
    }).mount(el);
  } catch (err) {
    console.error('AgentProfiles failed to load', err);
    el.textContent = el.getAttribute('data-load-failed');
  }
}

async function initMCPConnections() {
  const el = document.querySelector<HTMLElement>('#user-settings-agent-mcp');
  if (!el) return;
  try {
    const {default: AgentMCPConnections} = await import('../components/AgentMCPConnections.vue');
    createApp(AgentMCPConnections, {
      url: el.getAttribute('data-url')!,
      connections: JSON.parse(el.getAttribute('data-connections')!),
      texts: JSON.parse(el.getAttribute('data-texts')!),
    }).mount(el);
  } catch (err) {
    console.error('AgentMCPConnections failed to load', err);
    el.textContent = el.getAttribute('data-load-failed');
  }
}

async function initRepoDefaults() {
  const el = document.querySelector<HTMLElement>('#user-settings-agent-repos');
  if (!el) return;
  const json = (name: string) => JSON.parse(el.getAttribute(`data-${name}`)!);
  try {
    const {default: AgentRepoDefaults} = await import('../components/AgentRepoDefaults.vue');
    createApp(AgentRepoDefaults, {
      url: el.getAttribute('data-url')!,
      initial: json('rows'),
      agents: json('card'),
      choices: json('choices'),
      pickTexts: json('pick-texts'),
      texts: json('texts'),
    }).mount(el);
  } catch (err) {
    console.error('AgentRepoDefaults failed to load', err);
    el.textContent = el.getAttribute('data-load-failed');
  }
}

async function initConnections() {
  const el = document.querySelector<HTMLElement>('#user-settings-agents');
  if (!el) return;
  try {
    const {default: AgentConnections} = await import('../components/AgentConnections.vue');
    createApp(AgentConnections, {
      hosts: JSON.parse(el.getAttribute('data-hosts')!),
      connectionsUrl: el.getAttribute('data-connections-url')!,
      signInUrl: el.getAttribute('data-sign-in-url')!,
      loginUrl: el.getAttribute('data-login-url')!,
      texts: JSON.parse(el.getAttribute('data-texts')!),
      serverTexts: JSON.parse(el.getAttribute('data-server-texts')!),
      serversUrl: el.getAttribute('data-servers-url')!,
      terminalTexts: JSON.parse(el.getAttribute('data-terminal-texts')!),
      ownHost: JSON.parse(el.getAttribute('data-own-host') ?? 'null'), // a multi-user server's only
      ownHostUrl: el.getAttribute('data-own-host-url') ?? '',
      ownTexts: JSON.parse(el.getAttribute('data-own-texts') ?? '{}'),
      adminUrl: el.getAttribute('data-admin-url') ?? '',
      userId: Number(el.getAttribute('data-user-id')),
    }).mount(el);
  } catch (err) {
    console.error('AgentConnections failed to load', err);
    el.textContent = el.getAttribute('data-load-failed');
  }
}
