import {agentsSidebarRoom, besideListRoom, besidePage, clampSideWidth, dragCollapses, dragSideWidth, maxSideWidth, pipelinesDrawerBelow, pipelinesWidths, sideWidthKey} from './side-width.ts';

test('agents sidebar width', () => {
  const clamp = (px: number, ws: number) => clampSideWidth(px, agentsSidebarRoom(ws), 260);
  expect(clamp(300, 1200)).toBe(300);
  expect(clamp(100, 1200)).toBe(200);
  expect(clamp(1e9, 1200)).toBe(560);
  expect(clamp(1e9, 800)).toBe(400); // at most half the workspace
  expect(clamp(300, 300)).toBe(200); // a workspace too narrow keeps the minimum
  expect(clamp(Number('wide'), 1200)).toBe(260);
  expect(clamp(Infinity, 1200)).toBe(260);
  expect(clamp(250.6, 1200)).toBe(251);
  expect(maxSideWidth(agentsSidebarRoom(901))).toBe(450);

  const key = (k: string, shiftKey = false) => sideWidthKey({key: k, shiftKey}, 300, 600, 'left', 260);
  expect(key('ArrowRight')).toBe(316);
  expect(key('ArrowLeft')).toBe(284);
  expect(key('ArrowRight', true)).toBe(364);
  expect(key('Home')).toBe(200);
  expect(key('End')).toBe(560);
  expect(key('Enter')).toBeNull();
  expect(sideWidthKey({key: 'ArrowLeft', shiftKey: true}, 220, 600, 'left', 260)).toBe(200);

  const start = {x: 300, width: 300};
  expect(dragSideWidth(start, 350, 600, 'left', 260)).toBe(350);
  expect(dragSideWidth(start, 0, 600, 'left', 260)).toBe(200);
  expect(dragCollapses(start, 150, 'left')).toBe(false); // 150 wide: held at the minimum
  expect(dragCollapses(start, 110, 'left')).toBe(true);
});

test('the list beside a page leaves it its room, and the pipeline builder enough for its own sides', () => {
  const page = document.createElement('div');
  expect([besidePage(page).from, besideListRoom(1084, besidePage(page).pageMin)]).toEqual([1100, 284]);
  page.innerHTML = '<div class="pb-ws"></div>';
  expect([besidePage(page).from, besideListRoom(1384, besidePage(page).pageMin)]).toEqual([1400, 284]);
  expect(besidePage(page).pageMin - 2 * 32).toBeGreaterThan(pipelinesDrawerBelow); // less the page's margins
});

test('a right side widens towards the left', () => {
  expect(sideWidthKey({key: 'ArrowLeft', shiftKey: false}, 300, 600, 'right', 300)).toBe(316);
  expect(sideWidthKey({key: 'ArrowRight', shiftKey: true}, 300, 600, 'right', 300)).toBe(236);
  const start = {x: 1000, width: 300};
  expect(dragSideWidth(start, 900, 600, 'right', 300)).toBe(400);
  expect(dragSideWidth(start, 1100, 600, 'right', 300)).toBe(200);
  expect(dragCollapses(start, 1150, 'right')).toBe(false);
  expect(dragCollapses(start, 1190, 'right')).toBe(true);
});

test('pipelines sides share the workspace', () => {
  expect(pipelinesWidths(1600, 280, 300)).toEqual({list: 280, side: 300});
  expect(pipelinesWidths(1600, 560, 560)).toEqual({list: 560, side: 528});
  expect(pipelinesWidths(1200, 400, 400)).toEqual({list: 400, side: 288}); // the graph keeps 480 beside two 16px handles, the right side gives way first
  expect(pipelinesWidths(1000, 400, 400)).toEqual({list: 288, side: 200});
  expect(pipelinesWidths(1200, 400, null)).toEqual({list: 400, side: 0});
  expect(pipelinesWidths(1000, null, 560)).toEqual({list: 0, side: 504});
  expect(pipelinesWidths(1600, Number('x'), Number(''))).toEqual({list: 280, side: 200}); // whatever storage held; '' reads as 0
  expect(pipelinesWidths(1600, Number('wide'), NaN)).toEqual({list: 280, side: 300});
  expect(pipelinesWidths(912, Number('wide'), 300)).toEqual({list: 200, side: 200}); // the default, then the room
});
