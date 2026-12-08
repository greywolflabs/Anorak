import {clampSideWidth, dragWidth, maxSideWidth, sideWidthKey} from './side-width.ts';

test('side width', () => {
  expect(clampSideWidth(500, 1200)).toBe(500);
  expect(clampSideWidth(100, 1200)).toBe(300);
  expect(clampSideWidth(1e9, 1200)).toBe(1200 - 420 - 16);
  expect(clampSideWidth(500, 600)).toBe(300); // a body too narrow for both keeps the panel's minimum
  expect(clampSideWidth(Number('wide'), 1200)).toBe(300);
  expect(clampSideWidth(Number(''), 1200)).toBe(300);
  expect(clampSideWidth(Infinity, 1200)).toBe(300);
  expect(clampSideWidth(1e9, Infinity)).toBe(1e9); // read before the body is measured
  expect(clampSideWidth(400.6, 1200)).toBe(401);
  expect(maxSideWidth(1000.5)).toBe(564);

  const key = (k: string, shiftKey = false) => sideWidthKey({key: k, shiftKey}, 400, 1200);
  expect(key('ArrowLeft')).toBe(416);
  expect(key('ArrowRight')).toBe(384);
  expect(key('ArrowLeft', true)).toBe(464);
  expect(key('ArrowRight', true)).toBe(336);
  expect(key('Home')).toBe(300);
  expect(key('End')).toBe(764);
  expect(key('Enter')).toBeNull();
  expect(key('a')).toBeNull();
  expect(sideWidthKey({key: 'ArrowLeft', shiftKey: true}, 750, 1200)).toBe(764);
  expect(sideWidthKey({key: 'ArrowRight', shiftKey: true}, 320, 1200)).toBe(300);

  const start = {x: 900, width: 400};
  expect(dragWidth(start, 900, 1200)).toBe(400);
  expect(dragWidth(start, 800, 1200)).toBe(500);
  expect(dragWidth(start, 950, 1200)).toBe(350);
  expect(dragWidth(start, 0, 1200)).toBe(764);
  expect(dragWidth(start, 1200, 1200)).toBe(300);
});
