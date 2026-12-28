import {env} from 'node:process';
import {createServer, type Server} from 'node:http';
import {test, expect, type APIRequestContext} from '@playwright/test';
import {apiCreateRepo, apiHeaders, baseUrl, login, loginUser} from './utils.ts';
import {requireAgentHost, startAgentHost, stopAgentHost, terminalShows, timeoutFactor, type AgentHost} from './agents-host.ts';

test.describe.configure({mode: 'default'}); // in turn: the same admin's second recording would stop the first

// A whisper.cpp-style speech server that hears the same words in every clip.
let speech: Server;
let speechUrl = '';

test.beforeAll(async () => {
  speech = createServer((req, res) => {
    req.resume();
    req.on('end', () => {
      if (req.method !== 'POST' || req.url !== '/inference') {
        res.writeHead(404).end();
        return;
      }
      res.writeHead(200, {'Content-Type': 'application/json'}).end(JSON.stringify({text: 'testing one two three'}));
    });
  });
  await new Promise<void>((resolve) => speech.listen(0, '127.0.0.1', resolve));
  const address = speech.address();
  speechUrl = `http://127.0.0.1:${typeof address === 'object' && address ? address.port : 0}`;
});

test.afterAll(() => {
  speech?.close();
});

const voiceSetting = async (request: APIRequestContext) => { // on with the fake server; the returned function puts it back
  const url = `${baseUrl()}/api/v1/admin/agents/voice-typing`; // through the API: the admin section's own test is below
  const was = await (await request.get(url, {headers: apiHeaders()})).json();
  const set = async (data: {enabled: boolean, address: string}) => {
    expect((await request.patch(url, {headers: apiHeaders(), data})).ok()).toBe(true);
  };
  await set({enabled: true, address: speechUrl});
  return () => set({enabled: was.enabled, address: was.address}); // the other tests' prompt boxes as they were
};

// the browser's microphone: a tone in bursts of 0.4 s, as words are, after a moment of quiet
const fakeMic = () => {
  navigator.mediaDevices.getUserMedia = async () => {
    const ctx = new AudioContext();
    const tone = ctx.createOscillator();
    const gain = ctx.createGain();
    const out = ctx.createMediaStreamDestination();
    tone.frequency.value = 220;
    gain.gain.value = 0;
    for (let at = 0.3; at < 30; at += 0.6) {
      gain.gain.setValueAtTime(0.5, ctx.currentTime + at);
      gain.gain.setValueAtTime(0, ctx.currentTime + at + 0.4);
    }
    tone.connect(gain).connect(out);
    tone.start();
    await ctx.resume();
    return out.stream;
  };
};

test('the admin tries voice typing with their own voice', async ({page}) => {
  await page.addInitScript(fakeMic);
  await login(page);
  await page.goto('/-/admin/agents');
  const form = page.locator('#voice-typing-form');
  await form.getByLabel('Speech server address').fill(speechUrl); // typed, not saved: the test tries the form
  const button = form.getByRole('button', {name: 'Test with my voice'});
  const stop = form.getByRole('button', {name: 'Stop', exact: true});
  await button.click();
  await expect(stop).toHaveAttribute('aria-pressed', 'true');
  const result = form.locator('.voice-typing-result');
  await expect(result).toContainText('testing one two three'); // while talking
  await stop.click();
  await expect(result).toContainText('Works. Heard “testing one two three”');
  await expect(result).toContainText('whisper.cpp');
  await expect(button).toHaveAttribute('aria-pressed', 'false');
});

test('the mic in Home\'s prompt box writes the words where the cursor is and sends nothing', async ({page, request}) => {
  await page.addInitScript(fakeMic);
  await login(page);
  const repo = `voice-${Date.now()}`;
  await apiCreateRepo(request, {name: repo});
  const putBack = await voiceSetting(request);
  try {
    const creates: string[] = [];
    page.on('request', (r) => {
      if (r.method() === 'POST' && new URL(r.url()).pathname.endsWith('/agents')) creates.push(r.url());
    });
    await page.goto(`/?repo=${env.GITEA_TEST_E2E_USER}/${repo}`);
    const box = page.getByLabel('What an agent should do');
    const text = page.locator('#agents-home-text'); // the form's field, which the code box editor writes to
    const mic = page.locator('.agents-home-compose .agent-voice');
    const line = page.locator('.agents-home-compose .agent-voice-line');
    await expect(mic).toHaveAccessibleName('Talk instead of typing');
    await expect(mic).toHaveAttribute('data-admin-url', '/-/admin/agents#voice-typing'); // an admin gets the link to the setting

    await mic.click();
    await expect(mic).toHaveAttribute('aria-pressed', 'true');
    await expect(mic).toHaveAccessibleName('Stop listening');
    await expect(line).toContainText('Listening. Your voice goes to this Anorak\'s speech server and nothing is kept.');
    await expect(text).toHaveValue(/testing one two three/); // while talking
    await box.press('Escape');
    await expect(mic).toHaveAttribute('aria-pressed', 'false');
    await expect(text).toHaveValue(/^testing one two three/);
    await expect(line).toBeHidden();

    await box.fill('Please');
    await box.press('Control+Shift+Space');
    await expect(mic).toHaveAttribute('aria-pressed', 'true');
    await expect(text).toHaveValue(/^Please testing one two three/);
    await box.press('Enter'); // stops, never sends
    await expect(mic).toHaveAttribute('aria-pressed', 'false');
    await expect(text).toHaveValue(/^Please testing one two three/);

    await box.press('Control+Shift+Space');
    await expect(mic).toHaveAttribute('aria-pressed', 'true');
    await box.press('Control+Shift+Space');
    await expect(mic).toHaveAttribute('aria-pressed', 'false');
    expect(creates).toEqual([]);
  } finally {
    await putBack();
  }
});

test('the mic in a task\'s reply box works while the agent works, and send waits for the words', async ({page, request}) => {
  test.skip(!requireAgentHost(), 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(150000 * timeoutFactor);
  let host: AgentHost | undefined;
  const putBack = await voiceSetting(request);
  try {
    host = await startAgentHost(request, 'voice');
    await page.addInitScript(fakeMic);
    await loginUser(page, host.username);
    await page.goto('/user/settings/agents');
    const claude = page.locator('.agent-engine[data-engine="claude"]');
    await claude.getByRole('button', {name: 'Connect Claude on e2e'}).click();
    await expect.poll(terminalShows(page.locator('.xterm-rows'), 'Paste code here'), {timeout: 30000 * timeoutFactor}).toBe(true);
    await page.getByLabel('Terminal input').focus();
    await page.keyboard.type('e2e-code\n');
    await expect(claude.getByText('Connected', {exact: true})).toBeVisible({timeout: 20000 * timeoutFactor});

    await page.goto(`/?repo=${host.username}/${host.repo}`);
    await page.getByLabel('What an agent should do').fill('Add a font switch\nAdd a font size switch.'); // a turn that runs until it's stopped
    await page.getByRole('button', {name: 'Start task'}).click();
    await page.waitForURL(/\/agents\/\d+$/);
    await expect(page.locator('.agent-chat').getByText('Switching the font sizes')).toBeVisible({timeout: 30000 * timeoutFactor});
    await expect(page.locator('.agent-task-head .agent-task-status')).toHaveText('Running');

    const composer = page.locator('.agent-composer');
    const reply = page.locator('.agent-composer-box .cm-content'); // the code-box editor, which writes the textarea's text
    const text = page.locator('.agent-composer-input');
    const mic = composer.locator('.agent-voice');
    const queued = composer.getByRole('group', {name: 'Queued'});
    await expect(mic).toHaveAccessibleName('Talk instead of typing');
    await mic.click();
    await expect(mic).toHaveAttribute('aria-pressed', 'true');
    await expect(composer.locator('.agent-composer-foot')).toContainText('Esc stops listening');
    await expect(text).toHaveValue(/testing one two three/); // while the agent works
    await composer.locator('.agent-send').click(); // stops, sends nothing
    await expect(mic).toHaveAttribute('aria-pressed', 'false');
    await expect(text).toHaveValue(/^testing one two three/);
    await expect(composer.locator('.agent-composer-foot')).not.toContainText('Esc stops listening');

    await reply.press('End');
    await reply.press('Control+Shift+Space');
    await expect(mic).toHaveAttribute('aria-pressed', 'true');
    await expect(text).toHaveValue(/^testing one two three\S* testing one two three/);
    await reply.press('Enter'); // stops, never queues
    await expect(mic).toHaveAttribute('aria-pressed', 'false');
    await expect(queued).toBeHidden();
    await reply.press('Enter'); // the words as typed ones: they wait for the turn
    await expect(queued).toContainText('testing one two three');
    await expect(page.getByRole('textbox', {name: 'Add to your queued message'})).toBeVisible(); // the same box, named for the queue now
    await expect(text).toHaveValue('');
    await queued.getByRole('button', {name: 'Remove', exact: true}).click(); // the host stops cleanly with no turn running
    await composer.getByRole('button', {name: 'Stop', exact: true}).click();
    await expect(page.locator('.agent-task-head .agent-task-status')).toHaveText('Stopped', {timeout: 30000 * timeoutFactor});
  } finally {
    await putBack();
    await stopAgentHost(host);
  }
});
