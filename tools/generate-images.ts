#!/usr/bin/env node
import {initWasm, Resvg} from '@resvg/resvg-wasm';
import {optimize} from 'svgo';
import {mkdir, readFile, writeFile} from 'node:fs/promises';
import {argv, exit} from 'node:process';

async function generateMailIcon(icon: string, name: string, color: string) {
  await generate(
    (await readFile(
      new URL(import.meta.resolve(`${icon.replace('octicon-', '@primer/octicons/build/svg/')}.svg`)),
      'utf8',
    )).replace('<svg ', () => `<svg fill="${color}" `),
    `../services/mailer/icons/${name}.png`,
    {size: 48},
  );
}

async function generate(svg: string, path: string, {size, bg, viewBox}: {size: number, bg?: string, viewBox?: string}) {
  const outputFile = new URL(path, import.meta.url);
  if (viewBox) svg = svg.replace(/viewBox="[^"]*"/, () => `viewBox="${viewBox}"`);

  if (outputFile.href.endsWith('.svg')) {
    const {data} = optimize(svg, {
      plugins: [
        'preset-default',
        'removeDimensions',
        {
          name: 'addAttributesToSVGElement',
          params: {
            attributes: [{width: String(size)}, {height: String(size)}],
          },
        },
      ],
    });
    await writeFile(outputFile, data);
    return;
  }

  const resvgJS = new Resvg(svg, {
    fitTo: {
      mode: 'width',
      value: size,
    },
    ...(bg && {background: bg}),
  });
  const renderedImage = resvgJS.render();
  const pngBytes = renderedImage.asPng();
  await writeFile(outputFile, Buffer.from(pngBytes));
}

async function main() {
  const gitea = argv.slice(2).includes('gitea');
  const logoSvg = await readFile(new URL('../assets/logo.svg', import.meta.url), 'utf8');
  const faviconSvg = await readFile(new URL('../assets/favicon.svg', import.meta.url), 'utf8');
  await initWasm(await readFile(new URL(import.meta.resolve('@resvg/resvg-wasm/index_bg.wasm'))));
  await mkdir(new URL('../services/mailer/icons/', import.meta.url), {recursive: true});

  await Promise.all([
    generateMailIcon('octicon-check-circle-fill-16', 'status-success', '#2da44e'),
    generateMailIcon('octicon-x-circle-fill-16', 'status-failure', '#e5534b'),
    generateMailIcon('octicon-stop-16', 'status-cancelled', '#8c959f'),
    generateMailIcon('octicon-skip-16', 'status-skipped', '#8c959f'),
    generate(logoSvg, '../public/assets/img/logo.svg', {size: 32}),
    generate(logoSvg, '../public/assets/img/logo.png', {size: 512}),
    generate(logoSvg, '../public/assets/img/logo-192.png', {size: 192}),
    // launchers crop maskable icons to a circle of 40% radius: the logo's corners are ~37.3 of its 64 units from its
    // centre (32.5, 32), so a 96-unit view centred there keeps them inside
    generate(logoSvg, '../public/assets/img/logo-maskable.png', {size: 512, bg: 'white', viewBox: '-15.5 -16 96 96'}),
    generate(logoSvg, '../public/assets/img/logo-maskable-dark.png', {size: 512, bg: '#101117', viewBox: '-15.5 -16 96 96'}), // webtheme.NavColorDark
    generate(faviconSvg, '../public/assets/img/favicon.svg', {size: 32}),
    generate(faviconSvg, '../public/assets/img/favicon.png', {size: 180}),
    generate(logoSvg, '../public/assets/img/avatar_default.png', {size: 200}),
    generate(logoSvg, '../public/assets/img/apple-touch-icon.png', {size: 180, bg: 'white'}),
    gitea && generate(logoSvg, '../public/assets/img/gitea.svg', {size: 32}),
  ]);
}

try {
  await main();
} catch (err) {
  console.error(err);
  exit(1);
}
