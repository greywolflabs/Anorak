import {
  clockText, dropSpot, durationText, fitScale, joinNames, layoutPipeline, maxScale, runNodeHref, traceSubtitle, withElapsed, newNodeSpot, pipelineDepths, pipelineZoom, pipelineNodeSummary, removalEffect, snap, snapWithin, spotsOf, wireFocusMoves, wireTargets, type PipelineNode,
} from './PipelineGraph.utils.ts';

const buildTestDeploy: PipelineNode[] = [
  {id: 'build', kind: 'job'},
  {id: 'test', kind: 'job', needs: ['build']},
  {id: 'lint', kind: 'job', needs: ['build']},
  {id: 'review', kind: 'agent', needs: ['test', 'lint']},
  {id: 'comment', kind: 'tool', needs: ['review']},
  {id: 'approve', kind: 'approval', needs: ['review']},
  {id: 'deploy', kind: 'workflow', needs: ['approve']},
];

test('layoutPipeline', () => {
  const {pos, width, height} = layoutPipeline(buildTestDeploy, false, 600);
  expect(Object.fromEntries(pipelineDepths(buildTestDeploy))).toEqual({build: 0, test: 1, lint: 1, review: 2, comment: 3, approve: 3, deploy: 4});
  expect(pos.get('build')).toEqual({x: 236, y: 14});
  expect(pos.get('test')).toEqual({x: 161, y: 90});
  expect(pos.get('lint')).toEqual({x: 311, y: 90});
  expect([width, height]).toEqual([600, 414]);
  expect(layoutPipeline(buildTestDeploy, true, 600).pos.get('build')!.y).toEqual(90);
});

test('layoutPipeline with saved spots', () => {
  const nodes: PipelineNode[] = [
    {id: 'a', kind: 'job', at: {x: -64, y: 0}},
    {id: 'b', kind: 'job', at: {x: 100, y: 76}},
    {id: 'c', kind: 'job', needs: ['b']}, // added in YAML by hand: the first free spot below the placed cards
  ];
  const l = layoutPipeline(nodes, true, 600);
  expect(l.placed).toBe(true);
  expect(l.origin).toEqual({x: 300, y: 90});
  expect(Object.fromEntries(l.pos)).toEqual({'': {x: 236, y: 14}, a: {x: 236, y: 90}, b: {x: 400, y: 166}, c: {x: 236, y: 250}});
  expect([l.width, l.height]).toEqual([600, 396]);
  expect(layoutPipeline(nodes, false, 600, new Map([['a', {x: 0, y: 0}]])).pos.get('a')).toEqual({x: 300, y: 14}); // a move still saving
  expect(layoutPipeline([{id: 'far', kind: 'job', at: {x: 900, y: 0}}], false, 600).width).toEqual(2076);
  const edgeMost = {id: 'e', kind: 'job', at: {x: 300 - 128 - 10, y: 0}}; // as far right as a drag goes on a 600 px canvas
  expect(layoutPipeline([edgeMost], false, 600).width).toEqual(600);

  const auto = layoutPipeline(buildTestDeploy, false, 600);
  const spots = spotsOf(auto, buildTestDeploy.map((n) => n.id)); // saving the layout as shown moves nothing
  expect(spots.build).toEqual({x: -64, y: 0});
  const saved = layoutPipeline(buildTestDeploy.map((n) => ({...n, at: spots[n.id]})), false, 600);
  expect(Object.fromEntries(saved.pos)).toEqual(Object.fromEntries(auto.pos));
  expect(spotsOf(layoutPipeline(buildTestDeploy, false, 0), ['test'])).toEqual({test: spots.test}); // whatever the width
});

test('pipelineZoom', () => {
  const natural = {width: 400, height: 300};
  expect(pipelineZoom(natural, 1200, 900)).toEqual(1.5); // grows, up to the cap
  expect(pipelineZoom(natural, 520, 900)).toEqual(1.3); // as wide as the canvas allows
  expect(pipelineZoom(natural, 1200, 360)).toEqual(1.2); // as tall as the room allows
  expect(pipelineZoom(natural, 1200, 200)).toEqual(1); // a short room never shrinks it, the canvas grows instead
  expect(pipelineZoom(natural, 1200, 270, maxScale, fitScale)).toEqual(0.9); // a pane's does, to keep the graph whole
  expect(pipelineZoom(natural, 1200, 200, maxScale, fitScale)).toEqual(0.8); // down to its floor, where the pane scrolls
  expect(pipelineZoom(natural, 300, 900)).toEqual(0.75);
  expect(pipelineZoom(natural, 100, 900)).toEqual(0.6); // the floor: the canvas scrolls sideways past it
  expect(pipelineZoom(natural, 1200, 900, 1)).toEqual(1); // the run page's fitted graph never grows
  expect(pipelineZoom(natural, 300, 900, 1)).toEqual(0.75);
});

test('newNodeSpot and snap', () => {
  expect(newNodeSpot([])).toEqual({x: -64, y: 0});
  expect(newNodeSpot([{x: 0, y: 0}, {x: 150, y: 76}])).toEqual({x: 150, y: 160});
  expect(newNodeSpot([{x: 0, y: 0}, {x: 150, y: 76}, {x: 160, y: 150}])).toEqual({x: 160, y: 224}); // under the lowest, on the grid
  expect([snap(7), snap(8), snap(-9), snap(150)]).toEqual([0, 16, -16, 144]);
  expect([snapWithin(170, -200, 168), snapWithin(-195, -190, 168), snapWithin(100, 0, 168)]).toEqual([160, -176, 96]);
  expect(newNodeSpot([{x: 3872, y: 8000}])).toEqual({x: 3722, y: 8000}); // in the bottom right corner it looks left, within the limits
  const fullRow = Array.from({length: 54}, (_, i) => ({x: -4000 + i * 150, y: 8000}));
  expect(newNodeSpot(fullRow)).toEqual({x: -4000, y: 7924}); // a full bottom row: the row above
});

test('dropSpot', () => {
  const l = layoutPipeline(buildTestDeploy.slice(0, 2), true, 600); // origin (300, 90)
  expect(dropSpot({x: 400, y: 200}, l, 300, false)).toEqual({x: 36, y: 85}); // the card's centre where it was dropped
  expect(dropSpot({x: 400, y: 200}, l, 300, true)).toEqual({x: 32, y: 80});
  expect(dropSpot({x: 5, y: 10}, l, 300, true)).toEqual({x: -288, y: 0}); // left of the canvas and above the start card: inside, on the grid
  expect(dropSpot({x: 900, y: 900}, l, 300, false)).toEqual({x: 162, y: 210}); // right of the canvas and below the floor
});

test('pipelineDepths survives cycles and unknown needs', () => {
  expect(Object.fromEntries(pipelineDepths([
    {id: 'a', kind: 'job', needs: ['b', 'ghost']},
    {id: 'b', kind: 'job', needs: ['a']},
    {id: 'c', kind: 'job', needs: ['c']},
  ]))).toEqual({a: 2, b: 2, c: 0});
});

test('pipelineNodeSummary', () => {
  expect(pipelineNodeSummary({id: 'r', kind: 'agent', with: [{key: 'model', value: {kind: 'scalar', scalar: 'claude-opus-5-5'}}, {key: 'effort', value: {kind: 'scalar', scalar: 'high'}}]})).toEqual('claude-opus-5-5 · high');
  expect(pipelineNodeSummary({id: 'd', kind: 'workflow', uses: 'pipelines/deploy.yaml'})).toEqual('pipelines/deploy.yaml');
  expect(pipelineNodeSummary({id: 'b', kind: 'job', steps: [{uses: 'actions/checkout@v4'}, {run: 'go test ./...'}, {run: 'echo done'}]})).toEqual('go test ./...');
  expect(pipelineNodeSummary({id: 'a', kind: 'approval', with: [{key: 'approvers', value: {kind: 'list', list: [{kind: 'scalar', scalar: 'tj'}, {kind: 'scalar', scalar: 'sam'}]}}]})).toEqual('tj, sam');
});

test('canvas helpers', () => {
  const nodes: PipelineNode[] = [
    {id: 'build', kind: 'job'},
    {id: 'test', kind: 'job', needs: ['build']},
    {id: 'lint', kind: 'job', needs: ['build']},
    {id: 'review', kind: 'agent', needs: ['test', 'lint']},
  ];
  expect(removalEffect(nodes, 'build')).toEqual({after: ['test', 'lint'], needs: []});
  expect(removalEffect(nodes, 'test')).toEqual({after: ['review'], needs: ['build']});
  expect(joinNames(['a'], 'and')).toBe('a');
  expect(joinNames(['a', 'b', 'c'], 'and')).toBe('a, b and c');
});

test('wireTargets', () => {
  expect([...wireTargets(buildTestDeploy, 'test')]).toEqual(['lint', 'comment', 'approve', 'deploy']); // not build (above), review (fed), itself
  expect([...wireTargets(buildTestDeploy, 'deploy')]).toEqual(['comment']); // a side branch, not above it
});

test('wireFocusMoves', () => {
  expect(wireFocusMoves('a>b', 'a>b', ['b>c'])).toBe(true);
  expect(wireFocusMoves('a>b', 'a>b', ['a>b', 'b>c'])).toBe(false); // refused or discarded: the wire is still there
  expect(wireFocusMoves('a>b', undefined, ['b>c'])).toBe(false); // focus moved away meanwhile
  expect(wireFocusMoves('a>b', 'b>c', ['b>c'])).toBe(false);
});

test('trace subtitles', () => {
  expect([durationText(40), durationText(72), durationText(7500)]).toEqual(['40s', '1m 12s', '2h 5m']);
  expect([clockText(41), clockText(725), clockText(3729)]).toEqual(['0:41', '12:05', '1:02:09']);
  const texts = {traceRunning: 'running · %s', traceWaiting: 'waiting', traceNotStarted: 'not started', traceSkipped: 'skipped'};
  expect(traceSubtitle({st: 'ok', secs: 72}, texts)).toEqual('1m 12s');
  expect(traceSubtitle({st: 'ok'}, texts)).toEqual('');
  expect(traceSubtitle({st: 'run', secs: 41}, texts)).toEqual('running · 0:41');
  expect(traceSubtitle({st: 'pend'}, texts)).toEqual('not started');
  const statuses = {build: {st: 'ok', secs: 72}, review: {st: 'run', secs: 41}, all: {st: 'run'}};
  expect(withElapsed(statuses, 3.7)).toEqual({build: {st: 'ok', secs: 72}, review: {st: 'run', secs: 44}, all: {st: 'run', secs: 3}});
  expect(withElapsed(statuses, 0.5)).toBe(statuses);
});

test('runNodeHref', () => {
  const links = {node: '/p/f/{node}?ref=d', run: '/p/f/{node}?ref=d&run=7', ranAt: '/p/f/{node}?ref=abc&run=7'};
  const ran = new Set(['build', 'test', 'review']);
  const since = {review: 'changed', scan: 'new'};
  expect(runNodeHref('build', ran, since, links)).toEqual('/p/f/build?ref=d&run=7');
  expect(runNodeHref('review', ran, since, links)).toEqual('/p/f/review?ref=abc&run=7');
  expect(runNodeHref('scan', ran, since, links)).toEqual('/p/f/scan?ref=d');
  expect(runNodeHref('build', ran, null, links)).toEqual('/p/f/build?ref=abc&run=7');
  expect(runNodeHref('build', ran, since, {...links, run: ''})).toEqual('/p/f/build?ref=abc&run=7');
});
