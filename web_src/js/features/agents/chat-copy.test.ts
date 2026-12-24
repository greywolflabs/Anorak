import {planMarkdown} from './chat-copy.ts';

test('a plan copies its text, then its steps as a numbered list', () => {
  expect(planMarkdown('Fix **it**', [])).toBe('Fix **it**');
  expect(planMarkdown('Fix it', [{title: 'One', text: 'a\nb'}, {title: 'Two'}])).toBe('Fix it\n\n1. One\n   a\n   b\n2. Two');
  const ten = Array.from({length: 10}, (_, i) => ({title: `S${i + 1}`, text: i === 9 ? 'x\ny' : undefined}));
  expect(planMarkdown('P', ten).endsWith('\n10. S10\n    x\n    y')).toBe(true);
});
