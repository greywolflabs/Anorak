import './globals.ts';

window.config = {
  appUrl: `${window.location.origin}/`,
  rootUrl: `${window.location.origin}/`,
  appSubUrl: '',
  assetUrlPrefix: '/assets',
  sharedWorkerUri: '',
  voiceWorkletUri: '',
  serviceWorker: false,
  runModeIsProd: true,
  customEmojis: {},
  pageData: {},
  notificationSettings: {MinTimeout: 0, TimeoutStep: 0, MaxTimeout: 0},
  enableTimeTracking: true,
  mermaidMaxSourceCharacters: 5000,
  i18n: {},
  engines: [{name: 'claude', display: 'Claude', letter: 'C', from_list: false, plans: true}, {name: 'codex', display: 'Codex', letter: 'X', from_list: false, plans: true}],
  frontendInited: false,
  signedUserId: 1,
};
