import {fleetFileTag, needsDialog, promotersText} from './AgentTaskFleetDraftCard.utils.ts';

const t = {fleet_card_promoters: 'Site administrators promote it: %s', fleet_card_promoters_more: '%[1]s and %[2]d more', fleet_card_promoters_none: 'A site administrator promotes it'};

test('fleetFileTag', () => {
  expect(fleetFileTag('create')).toBe('new');
  expect(fleetFileTag('delete')).toBe('removed');
  expect(fleetFileTag('update')).toBe('');
});

test('promotersText', () => {
  expect(promotersText({names: ['ann', 'bo'], more: 0}, t)).toBe('Site administrators promote it: ann, bo');
  expect(promotersText({names: ['ann', 'bo', 'cy'], more: 2}, t)).toBe('Site administrators promote it: ann, bo, cy and 2 more');
  expect(promotersText(undefined, t)).toBe('A site administrator promotes it');
});

test('needsDialog', () => {
  expect(needsDialog({confirms: [], notes: [], review: null})).toBe(false);
  expect(needsDialog({confirms: null, notes: null})).toBe(false);
  expect(needsDialog({confirms: [{need: 'limits'}]})).toBe(true);
  expect(needsDialog({notes: ['set MAVEN_REPO_TOKEN']})).toBe(true);
  expect(needsDialog({review: {}})).toBe(true);
});
