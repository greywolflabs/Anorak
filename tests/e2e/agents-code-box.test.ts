import {env} from 'node:process';
import {test, expect, type Page} from '@playwright/test';
import {apiCreateRepo, login} from './utils.ts';

// Code boxes in Home's prompt box (modules/prompt-editor): the editor's parts load after the page, the plain box takes
// typing before them, and the box writes plain Markdown into the form's field.
const editorChunk = /\/js\/prompt-editor\.[^/]*\.js$/;

const loadEnd = (page: Page) => page.evaluate(() => (performance.getEntriesByType('navigation')[0] as PerformanceNavigationTiming).loadEventEnd);
const editorStart = (page: Page) => page.evaluate((source) => performance.getEntriesByType('resource')
  .find((r) => new RegExp(source).test(new URL(r.name).pathname))?.startTime ?? null, editorChunk.source);

test('the editor loads after the page, and what was typed in the plain box before it survives the swap', async ({page, request}) => {
  await login(page);
  const repo = `code-box-${Date.now()}`;
  await apiCreateRepo(request, {name: repo});
  let release!: () => void;
  const held = new Promise<void>((resolve) => release = resolve);
  await page.route(editorChunk, async (route) => {
    await held; // the editor arrives late
    await route.continue();
  });
  await page.goto(`/?repo=${env.GITEA_TEST_E2E_USER}/${repo}`);
  const field = page.locator('#agents-home-text');
  await field.click();
  await page.keyboard.type('Fix the retry');
  await expect(field).toHaveValue('Fix the retry'); // the plain box, before the editor
  release();
  const box = page.locator('.agent-prompt-editor .cm-content');
  await expect(box).toBeFocused(); // the focus stays in the box, now the editor
  await page.keyboard.type(':');
  await page.keyboard.press('Shift+Enter');
  await page.keyboard.type('```go');
  await page.keyboard.press('Enter');
  await page.keyboard.type('for {}');
  await expect(page.locator('.agent-code-lang')).toHaveText('Go');
  await page.keyboard.press('Enter');
  await page.keyboard.type('x'.repeat(200)); // a long line scrolls inside its box, never the whole box
  const long = page.locator('.cm-content .agent-code-line').filter({hasText: 'xxxx'});
  await expect.poll(() => long.evaluate((el) => parseFloat(getComputedStyle(el).textIndent))).toBeLessThan(0);
  expect(await page.locator('.agent-prompt-editor .cm-scroller').evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
  await expect.poll(() => long.evaluate((el) => el.getBoundingClientRect().right - getSelection()!.getRangeAt(0).getBoundingClientRect().x)).toBeGreaterThanOrEqual(0); // the caret at the line's end in view
  await expect(page.getByRole('button', {name: 'Code box'})).toHaveAttribute('aria-pressed', 'true');
  await page.keyboard.press('ArrowDown');
  await page.keyboard.type('Keep it short.');
  await expect(field).toHaveValue(`Fix the retry:\n\`\`\`go\nfor {}\n${'x'.repeat(200)}\n\`\`\`\nKeep it short.`);
  await expect(page.getByRole('button', {name: 'Code box'})).toHaveAttribute('aria-pressed', 'false');
  await expect(box).toHaveAccessibleName('What an agent should do');

  const start = await editorStart(page);
  expect(start).not.toBeNull();
  expect(start!).toBeGreaterThanOrEqual(await loadEnd(page)); // asked for after the page's load event
});

test('a box focused before the page finished loading asks for the editor at once', async ({page, request}) => {
  await login(page);
  const repo = `code-box-early-${Date.now()}`;
  await apiCreateRepo(request, {name: repo});
  let release!: () => void;
  const held = new Promise<void>((resolve) => release = resolve);
  await page.route('**/held-image.png', async (route) => {
    await held;
    await route.fulfill({status: 404});
  });
  await page.addInitScript(() => document.addEventListener('DOMContentLoaded', () => { // an image that holds the load event back
    const img = document.createElement('img');
    img.src = '/held-image.png';
    document.body.append(img);
  }));
  await page.goto(`/?repo=${env.GITEA_TEST_E2E_USER}/${repo}`, {waitUntil: 'domcontentloaded'});
  await page.evaluate(() => document.querySelector<HTMLElement>('#agents-home-text')!.focus()); // Home may have focused it already
  await expect(page.locator('.agent-prompt-editor .cm-content')).toBeFocused();
  expect(await loadEnd(page)).toBe(0); // the page is still loading
  release();
  await page.waitForLoadState('load');
  expect(await editorStart(page)).toBeLessThan(await loadEnd(page));
});

test('the language menu: a click or the keyboard opens it, a pick writes the word, and at phone width it is a sheet', async ({page, request}) => {
  await login(page);
  const repo = `code-box-menu-${Date.now()}`;
  await apiCreateRepo(request, {name: repo});
  await page.goto(`/?repo=${env.GITEA_TEST_E2E_USER}/${repo}`);
  const field = page.locator('#agents-home-text');
  const box = page.locator('.agent-prompt-editor .cm-content');
  await box.click(); // the editor, once it took the plain box's place
  await expect(box).toBeFocused();
  await page.keyboard.type('```');
  await page.keyboard.press('Enter');
  await page.keyboard.type('fn main() {}');
  const lang = page.getByRole('button', {name: 'Language: Plain text'});
  await lang.click();
  const menu = page.getByRole('dialog', {name: 'Languages'});
  await expect(menu.getByRole('option')).toHaveText(['Plain text', 'Bash', 'CSS', 'Diff', 'Dockerfile', 'Go', 'HTML', 'JavaScript', 'JSON', 'Python', 'TypeScript']); // an empty repository: no section of its own
  await expect(menu.getByRole('option', {name: 'Plain text'})).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.type('rust');
  await page.keyboard.press('Enter'); // picks, never sends
  await expect(menu).toBeHidden();
  await expect(field).toHaveValue('```rust\nfn main() {}\n```\n');
  await expect(box).toBeFocused();
  await expect(page.locator('.agent-code-line .tok-keyword').first()).toHaveText('fn'); // Rust's colours at once

  await page.keyboard.press('Escape');
  await page.keyboard.press('Tab');
  await expect(page.getByRole('button', {name: 'Language: Rust'})).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(menu).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(menu).toBeHidden();
  await expect(box).toBeFocused();

  await page.setViewportSize({width: 390, height: 800});
  await page.getByRole('button', {name: 'Language: Rust'}).click();
  await expect(menu).toBeVisible();
  const sheet = await menu.boundingBox();
  expect(sheet!.x).toBe(0);
  expect(Math.round(sheet!.y + sheet!.height)).toBe(800); // a sheet from the bottom
  expect(sheet!.width).toBe(390);
  await page.mouse.click(195, 40); // the dimmed page closes it
  await expect(menu).toBeHidden();
  await expect(field).toHaveValue('```rust\nfn main() {}\n```\n');
});
