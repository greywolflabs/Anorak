import {chatMin, clampSideWidth, closeFileWidth, dragWidth, expandedWidth, fileHasRoom, handleWidth, maxSideWidth, openFileWidth, previewWidth, sideWidthKey} from './side-width.ts';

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

test('a file widens the panel as Expand does and gives the width back when it closes', () => {
  const body = 972; // a 1280 px window beside the task list
  expect(expandedWidth(body)).toBe(body - chatMin - handleWidth); // the chat keeps its 420 px
  const opened = openFileWidth({px: 300, expanded: false, widened: false, bodyWidth: body});
  expect(opened).toEqual({expanded: true, widened: true});
  expect(openFileWidth({...opened, px: expandedWidth(body), bodyWidth: body})).toEqual(opened); // another file: as it is
  expect(closeFileWidth(opened)).toEqual({expanded: false, widened: false});

  expect(openFileWidth({px: 300, expanded: true, widened: false, bodyWidth: body})).toEqual({expanded: true, widened: false}); // expanded by the person
  expect(closeFileWidth({expanded: true, widened: false})).toEqual({expanded: true, widened: false}); // stays expanded
  expect(openFileWidth({px: 540, expanded: false, widened: false, bodyWidth: body})).toEqual({expanded: false, widened: false}); // dragged as wide
  expect(openFileWidth({px: 400, expanded: false, widened: false, bodyWidth: 2000})).toEqual({expanded: true, widened: true});
  expect(expandedWidth(2000)).toBe(1200); // 60% on a wide screen
  expect(closeFileWidth({expanded: false, widened: true})).toEqual({expanded: false, widened: false}); // the person narrowed it meanwhile
  expect(fileHasRoom(body)).toBe(true);
  expect(fileHasRoom(716)).toBe(false); // a 1024 px window beside the task list: the panel can't grow, so full screen
  expect(fileHasRoom(737)).toBe(true);
});

test('previewWidth: the Expand share until dragged', () => {
  expect(previewWidth(null, 2000)).toBe(expandedWidth(2000));
  expect(previewWidth(700, 2000)).toBe(700);
  expect(previewWidth(100, 2000)).toBe(300);
  expect(previewWidth(1900, 2000)).toBe(maxSideWidth(2000));
});
