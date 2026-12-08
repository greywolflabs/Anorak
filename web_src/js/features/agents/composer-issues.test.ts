import {composerRef, createIssues, foundComposerIssues, issueInfoUrl, issueRefs, issuesFieldValue} from './composer-issues.ts';

test('the refs an instruction names are issues of the repo or of owner/repo, once each, and nothing else', () => {
  expect(issueRefs('Fixes #12, see org/repo#3 and #12 again; C#1, a/b/c#4, x.com/o/r#5, (#7)', 'o/r').map((r) => r.key))
    .toEqual(['o/r#12', 'org/repo#3', 'o/r#7']);
  expect(issueRefs('#1 and O/R#2', '').map((r) => r.key)).toEqual(['o/r#2']); // no repo picked, no bare #N
});

test('the issues field holds the picks, and the create takes their IDs and closes', () => {
  const picks = [{id: 5, number: 3, repo: 'o/r', repo_id: 1, title: 't', state: 'open', closes: false}];
  expect(createIssues(issuesFieldValue(picks))).toEqual([{issue_id: 5, closes: false}]);
  expect(issuesFieldValue([])).toBe('');
  expect(createIssues('')).toEqual([]);
  expect(createIssues('not json')).toEqual([]);
});

test('issues are named from the composer\'s repo, and the search leaves out pull requests and picks', () => {
  expect(composerRef({number: 3, repo: 'O/R'}, 'o/r')).toBe('#3');
  expect(composerRef({number: 3, repo: 'org/x'}, 'o/r')).toBe('org/x#3');
  const repo = {id: 1, full_name: 'o/r'};
  const found = foundComposerIssues([
    {id: 10, number: 1, title: 'a', state: 'open', repository: repo},
    {id: 11, number: 2, title: 'pull', state: 'open', pull_request: {}, repository: repo},
    {id: 12, number: 3, title: 'picked', state: 'open', repository: repo},
  ], [{id: 12, number: 3, repo: 'o/r', repo_id: 1, title: 'picked', state: 'open', closes: true}]);
  expect(found.map((i) => i.id)).toEqual([10]);
  expect(issueInfoUrl('/sub', 'o w/r', 4)).toBe('/sub/o%20w/r/issues/4/info');
});
