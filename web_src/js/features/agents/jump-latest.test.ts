import {arrived, jumpButton, scrolledTo, type LatestMark} from './jump-latest.ts';

test('Jump to latest shows away from the end, with a dot once something arrived', () => {
  const atEnd: LatestMark = {atEnd: true, unread: false};
  expect(jumpButton(arrived(atEnd))).toEqual({shown: false, dot: false});
  const away = scrolledTo(atEnd, false);
  expect(jumpButton(away)).toEqual({shown: true, dot: false});
  const news = arrived(away);
  expect(jumpButton(news)).toEqual({shown: true, dot: true});
  expect(jumpButton(scrolledTo(news, false))).toEqual({shown: true, dot: true});
  const back = scrolledTo(news, true);
  expect(jumpButton(back)).toEqual({shown: false, dot: false});
  expect(jumpButton(scrolledTo(back, false))).toEqual({shown: true, dot: false});
});
