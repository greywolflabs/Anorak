// node shot.cjs <chrome-headless-shell> <kept-sessions.html> <out dir>: each .mk-shot as kept-sessions-<data-name>.png, with Playwright from NODE_PATH
const {chromium} = require('playwright-core');
const path = require('path');
(async () => {
  const [exe, input, out] = process.argv.slice(2);
  const browser = await chromium.launch({executablePath: exe});
  const page = await browser.newPage({viewport: {width: 1340, height: 900}, deviceScaleFactor: 1});
  await page.goto('file://' + path.resolve(input));
  await page.evaluate(() => document.fonts.ready);
  for (const shot of await page.locator('.mk-shot').all()) {
    const name = await shot.getAttribute('data-name');
    await shot.screenshot({path: path.join(out, `kept-sessions-${name}.png`), animations: 'disabled'});
    const box = await shot.boundingBox();
    console.log(name, Math.round(box.width), 'x', Math.round(box.height));
  }
  await browser.close();
})();
