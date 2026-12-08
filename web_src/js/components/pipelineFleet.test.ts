import {fleetAllHint, fleetHint, fleetTemplateFor, runsOnLabels, type PipelineFleet} from './pipelineFleet.ts';

const go = {name: 'go', labels: ['go', 'linux'], restricted: false};
const fleet: PipelineFleet = {templates: {go, linux: go}, admin: true, create_link: '/-/admin/actions/fleet/edit', fleet_link: '/-/admin/actions/fleet', pending: {rust: 'rust-ci'}};
const texts = {fleet_create: 'Create a runner template for %s', fleet_pending: '%s waits', fleet_ask_admin: 'ask about %s', fleet_idle: '%s has no runner up'};

test('runsOnLabels', () => {
  expect(runsOnLabels({kind: 'scalar', scalar: 'go'})).toEqual(['go']);
  expect(runsOnLabels({kind: 'list', list: [{kind: 'scalar', scalar: 'go'}, {kind: 'scalar', scalar: 'linux'}]})).toEqual(['go', 'linux']);
  expect(runsOnLabels({kind: 'list', list: [{kind: 'scalar', scalar: 'go'}, {kind: 'scalar', scalar: `\${{ matrix.os }}`}]})).toEqual([]);
  expect(runsOnLabels({kind: 'map', map: []})).toEqual([]);
});

test('fleetTemplateFor', () => {
  expect(fleetTemplateFor(fleet, ['Go'])).toBe(go);
  expect(fleetTemplateFor(fleet, ['linux', 'go'])).toBe(go);
  expect(fleetTemplateFor(fleet, ['go', 'gpu'])).toBeNull(); // no single template takes both
  expect(fleetTemplateFor(fleet, [])).toBeNull();
  expect(fleetTemplateFor(null, ['go'])).toBeNull();
});

test('fleetHint', () => {
  expect(fleetHint(fleet, 'Node', ['Node'], texts)).toEqual({text: 'Create a runner template for node', href: '/-/admin/actions/fleet/edit?label=node'});
  expect(fleetHint(fleet, 'node', ['gpu', 'node'], texts)!.href).toBe('/-/admin/actions/fleet/edit?label=node&labels=node%2Cgpu');
  expect(fleetHint(fleet, 'rust', ['rust'], texts)).toEqual({text: 'rust-ci waits', href: '/-/admin/actions/fleet'});
  expect(fleetHint(fleet, 'ubuntu_latest', ['ubuntu_latest'], texts)).toBeNull(); // the fleet can't take that label
  expect(fleetHint(fleet, 'node', ['node', 'self_hosted'], texts)).toBeNull(); // nor this job's other label
  expect(fleetHint({...fleet, create_link: undefined}, 'node', ['node'], texts)).toBeNull(); // the fleet repo's head didn't read
  expect(fleetHint({templates: {}, admin: false}, 'Node', ['Node'], texts)).toEqual({text: 'ask about node'});
  expect(fleetHint(fleet, 'Linux', ['Linux'], texts)).toEqual({text: 'go has no runner up', href: '/-/admin/actions/fleet'}); // applied, but its runners aren't up
  expect(fleetHint({...fleet, admin: false}, 'go', ['go'], texts)).toEqual({text: 'go has no runner up', href: undefined});
});

test('fleetAllHint', () => {
  expect(fleetAllHint(fleet, ['Linux', 'go'], texts)).toEqual({text: 'go has no runner up', href: '/-/admin/actions/fleet'}); // one template takes both
  expect(fleetAllHint(fleet, ['gpu', 'go'], texts)).toEqual({text: 'Create a runner template for gpu, go', href: '/-/admin/actions/fleet/edit?label=gpu&labels=gpu%2Cgo'});
  expect(fleetAllHint(fleet, ['gpu', 'Rust'], texts)).toEqual({text: 'rust-ci waits', href: '/-/admin/actions/fleet'});
  expect(fleetAllHint({templates: {}, admin: false}, ['gpu', 'go'], texts)).toEqual({text: 'ask about gpu, go'});
  expect(fleetAllHint(fleet, ['gpu', 'self_hosted'], texts)).toBeNull(); // the fleet can't take that label
});
