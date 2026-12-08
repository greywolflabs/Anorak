import {checkUpload} from './repo-docs-check.ts';

const opts = {maxFileSize: 100, maxSize: 1000, used: 900};

test('checkUpload', () => {
  expect(checkUpload(10, opts)).toEqual({refused: null, quotaWarning: false});
  expect(checkUpload(101, opts).refused).toEqual('size');
  expect(checkUpload(99, opts).quotaWarning).toBe(false);
  expect(checkUpload(99, {...opts, used: 950})).toEqual({refused: null, quotaWarning: true});
  expect(checkUpload(99, {...opts, maxSize: -1}).quotaWarning).toBe(false);
});
