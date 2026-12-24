import {pageTitle, setPageTitle, setTitleCount} from './title-count.ts';

test('the count goes in front of the title and leaves the page its own part', () => {
  document.title = '(1) draft - Home - Anorak';
  setTitleCount(2);
  expect(document.title).toBe('(2) (1) draft - Home - Anorak');
  expect(pageTitle()).toBe('(1) draft - Home - Anorak');

  setPageTitle('renamed - Home - Anorak');
  expect(document.title).toBe('(2) renamed - Home - Anorak');

  setTitleCount(120);
  expect(document.title).toBe('(99+) renamed - Home - Anorak');

  document.title = 'Files - Anorak'; // a page that sets the title itself
  setTitleCount(1);
  expect(document.title).toBe('(1) Files - Anorak');

  setTitleCount(0);
  expect(document.title).toBe('Files - Anorak');
});
