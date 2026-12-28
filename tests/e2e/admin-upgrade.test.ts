import {env} from 'node:process';
import {existsSync, mkdirSync, rmSync, unlinkSync, writeFileSync} from 'node:fs';
import {join} from 'node:path';
import {setTimeout as sleep} from 'node:timers/promises';
import {test, expect, type Page} from '@playwright/test';
import {login} from './utils.ts';

// The test is the upgrade helper (tools/upgrade-helper.sh): it takes the server's request and writes the steps and the
// result the helper would. The setup changes the whole server, so runs in either browser take turns.
const lock = join(env.GITEA_WORK_DIR, 'upgrade-e2e.lock');

test.describe.configure({mode: 'serial'});

test.beforeEach(async () => {
  for (;;) {
    try {
      mkdirSync(lock);
      return;
    } catch {
      await sleep(200);
    }
  }
});

test.afterEach(async ({page}) => {
  try {
    await page.unrouteAll({behavior: 'ignoreErrors'});
    await page.request.post('/devtest/upgrade-button', {form: {action: 'reset'}});
  } finally {
    rmSync(lock, {recursive: true, force: true}); // each run has its own work dir, so a killed worker blocks only this run
  }
});

async function setup(page: Page) {
  await login(page);
  const resp = await page.request.post('/devtest/upgrade-button', {form: {running: '0.3.0-beta.4', version: '0.3.0-beta.5'}});
  expect(resp.ok()).toBe(true);
  const {base} = await resp.json();
  const status = (name: string, content: string) => writeFileSync(join(base, 'status', name), content);
  return {
    // what the helper does on taking a request: remove it, then say it runs
    async take() {
      const request = join(base, 'requests', 'upgrade-v0.3.0-beta.5');
      await expect.poll(() => existsSync(request)).toBe(true);
      unlinkSync(request);
      const id = Math.floor(Date.now() / 1000) + 1;
      status('result', `id=${id}\nversion=0.3.0-beta.5\nfrom=0.3.0-beta.4\noutcome=running\nstarted=${id}\n`);
      status('steps', `${id} accepted\n${id} downloaded\n${id} upgrading\n`);
      return {
        steps: (...names: string[]) => status('steps', [`${id} accepted`, `${id} downloaded`, `${id} upgrading`, ...names.map((n) => `${id} ${n}`)].join('\n')),
        end: (outcome: string) => status('result', `id=${id}\nversion=0.3.0-beta.5\nfrom=0.3.0-beta.4\noutcome=${outcome}\nsnapshot=/var/backups/anorak/upgrades/e2e.tar\nstarted=${id}\nfinished=${id + 52}\n`),
      };
    },
  };
}

async function askFromTheCard(page: Page) {
  await page.goto('/-/admin');
  await page.locator('#admin-update').getByRole('button', {name: 'Upgrade', exact: true}).click();
  const dialog = page.getByRole('dialog', {name: 'Upgrade to v0.3.0-beta.5?'});
  await expect(dialog).toBeVisible();
  await dialog.getByRole('button', {name: 'Upgrade now'}).click();
  await page.waitForURL(/\/-\/admin\/update$/);
}

test('Upgrade follows the helper through the restart to the new version', async ({page}) => {
  const helper = await setup(page);
  await askFromTheCard(page);
  await expect(page.getByRole('heading', {name: 'Upgrading to v0.3.0-beta.5'})).toBeVisible();
  const run = await helper.take();
  await expect(page.getByText('Downloaded, and it matches the release\'s checksum')).toBeVisible();

  await page.route('**/-/admin/update/status', (route) => route.abort()); // Anorak is away
  await expect(page.getByText('Anorak is restarting. This page keeps trying.')).toBeVisible();
  run.steps('stopping', 'backed-up', 'switched', 'started', 'finished');
  run.end('upgraded');
  await page.unroute('**/-/admin/update/status');
  await expect(page.getByText('You\'re on v0.3.0-beta.5')).toBeVisible();
  await expect(page.getByText('Took 52 seconds.')).toBeVisible();
  await expect(page.getByText('Anorak is restarting')).toBeHidden();
  await expect(page.getByText('Started, and it answers as v0.3.0-beta.5')).toBeVisible();
});

test('Upgrade says when Anorak went back to the version before', async ({page}) => {
  const helper = await setup(page);
  await askFromTheCard(page);
  const run = await helper.take();
  await page.route('**/-/admin/update/status', (route) => route.abort());
  await expect(page.getByText('Anorak is restarting. This page keeps trying.')).toBeVisible();
  run.steps('stopping', 'backed-up', 'switched', 'restoring', 'finished');
  run.end('restored');
  await page.unroute('**/-/admin/update/status');
  await expect(page.getByText('The upgrade didn\'t finish')).toBeVisible();
  await expect(page.getByText(/went back to v0\.3\.0-beta\.4/)).toBeVisible();
  await expect(page.getByRole('link', {name: 'Show what happened'})).toBeVisible();
});

test('Upgrade gives up waiting after 30 minutes and points at the recovery', async ({page}) => {
  await page.clock.install();
  const helper = await setup(page);
  await askFromTheCard(page);
  const run = await helper.take();
  await expect(page.getByText('Downloaded, and it matches the release\'s checksum')).toBeVisible();
  run.steps('stopping');
  await page.route('**/-/admin/update/status', (route) => route.abort()); // and it never comes back
  await expect(page.getByText('Anorak is restarting. This page keeps trying.')).toBeVisible();
  await page.clock.fastForward('31:00');
  await expect(page.getByText('Anorak hasn\'t come back after 30 minutes.')).toBeVisible();
  await expect(page.getByRole('link', {name: 'When an upgrade doesn\'t come back'})).toBeVisible();
  await expect(page.getByText('Anorak is restarting')).toBeHidden();
});
