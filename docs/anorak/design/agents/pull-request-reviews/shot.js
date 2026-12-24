// node shot.js <chrome-headless-shell> <in.html> <out.png> [scenes dir]: the whole page at 1280 px wide, plus one PNG per .mk-sec, with Playwright from NODE_PATH
const {chromium} = require('playwright');
const path = require('path');
const SCENES = {s1: '1-conversation', s2: '2-files-changed', s2b: '2b-applied', s3: '3-states', s4: '4-settings', s5: '5-fix-with-an-agent', s6: '6-counts-as-approval'};
(async () => {
  const [exe, input, out, scenes] = process.argv.slice(2);
  const browser = await chromium.launch({executablePath: exe});
  const page = await browser.newPage({viewport: {width: 1280, height: 900}});
  await page.goto('file://' + path.resolve(input));
  await page.evaluate(() => document.fonts.ready);
  await page.screenshot({path: out, fullPage: true, animations: 'disabled'});
  const wide = await page.evaluate(() => [...document.querySelectorAll('body *')].filter((e) => e.getBoundingClientRect().right > 1281).map((e) => e.className).slice(0, 10));
  console.log('height', await page.evaluate(() => document.documentElement.scrollHeight), 'wider than 1280:', JSON.stringify(wide));
  if (scenes) {
    require('fs').mkdirSync(scenes, {recursive: true});
    await page.addStyleTag({content: '.mk-top{display:none!important}.mk-sec{margin:0!important;padding:16px 0}'}); // the sticky bar would cover each shot
    for (const [sid, name] of Object.entries(SCENES)) {
      const sec = page.locator(`.mk-sec[data-s="${sid}"]`);
      const box = await sec.boundingBox();
      await sec.screenshot({path: path.join(scenes, `${name}.png`), animations: 'disabled'});
      console.log(name, Math.round(box.width), 'x', Math.round(box.height));
    }
  }
  await browser.close();
})();
