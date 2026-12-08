import {foundIssues, issueSearchUrl} from './task-issues.ts';

test('the search names issues as the card does and leaves out pull requests and linked issues', () => {
  const repo = {id: 1, full_name: 'user2/repo1'}, other = {id: 2, full_name: 'org3/repo3'};
  const found = foundIssues([
    {id: 10, number: 1, title: 'here', state: 'open', repository: repo},
    {id: 11, number: 2, title: 'linked', state: 'open', repository: repo},
    {id: 12, number: 3, title: 'a pull', state: 'open', pull_request: {}, repository: repo},
    {id: 13, number: 4, title: 'there', state: 'closed', repository: other},
  ], [{issue_id: 11, ref: '#2', title: 'linked', state: 'open', url: '', closes: true, agent_hidden: false, pull_note: ''}], 1);
  expect(found).toEqual([
    {id: 10, ref: '#1', title: 'here', repo: 'user2/repo1', state: 'open'},
    {id: 13, ref: 'org3/repo3#4', title: 'there', repo: 'org3/repo3', state: 'closed'},
  ]);
  expect(issueSearchUrl('/sub', 1, 'dark #4')).toBe('/sub/issues/search?q=dark%20%234&priority_repo_id=1&type=issues&state=all&limit=10');
});
