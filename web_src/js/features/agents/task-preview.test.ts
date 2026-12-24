import {PassGate, appAddress, appCardLook, barPorts, crashText, fenced, firstPath, idleTime, keepPanelSetting, keptPort, previewLine, previewView, stillServes, stoppedText, validPath, type TaskApp} from './task-preview.ts';

const running: TaskApp = {run: 'r1', state: 'running', ports: [5173, 5174, 5175, 5176, 5177], path: '/settings', source: 'agent', mine: true};

test('previewView', () => {
  expect(previewView({off: 'repo'}, running, true)).toBe('off');
  expect(previewView({off: 'host'}, undefined, true)).toBe('off');
  expect(previewView({}, undefined, true)).toBe('none');
  expect(previewView({}, {...running, state: 'crashed'}, true)).toBe('crashed');
  expect(previewView({}, {...running, state: 'crashed', mine: false}, false)).toBe('crashed'); // said to everyone, without what it printed
  expect(previewView({}, {...running, state: 'stopped'}, true)).toBe('stopped');
  expect(previewView({}, {...running, state: 'exited'}, true)).toBe('stopped');
  expect(previewView({}, running, true)).toBe('app');
  expect(previewView({}, {...running, mine: false}, false)).toBe('lock');
  expect(previewView({}, undefined, false)).toBe('none');
});

test('previewLine', () => {
  expect(previewLine(undefined, running, true)).toBeNull(); // Preview off for the instance: no line
  expect(previewLine({off: 'repo'}, running, true)).toEqual({text: 'preview_line_off', dot: 'none'});
  expect(previewLine({}, undefined, true)).toEqual({text: 'preview_line_none', dot: 'none'});
  expect(previewLine({}, running, true)).toEqual({text: 'preview_line_running', dot: ''});
  expect(previewLine({}, {...running, ports: []}, true)).toEqual({text: 'preview_line_no_port', dot: ''});
  expect(previewLine({}, {...running, mine: false}, false)).toEqual({text: 'preview_line_only', dot: ''});
  expect(previewLine({}, {...running, mine: false}, true)).toEqual({text: 'preview_line_only', dot: ''}); // an app started before a take-over
  expect(previewLine({}, {...running, state: 'crashed'}, true)).toEqual({text: 'preview_line_crashed', dot: 'bad'});
  expect(previewLine({}, {...running, state: 'crashed', mine: false}, false)).toEqual({text: 'preview_line_crashed', dot: 'bad'});
  expect(previewLine({}, {...running, state: 'stopped'}, true)).toEqual({text: 'preview_line_stopped', dot: 'off'});
  expect(previewLine({}, {...running, state: 'exited'}, true)).toEqual({text: 'preview_line_stopped', dot: 'off'});
});

test('how an app ended, in words', () => {
  expect(['1', undefined, '137', 'SIGKILL', 'lost'].map(crashText)).toEqual(['preview_crashed_when', 'preview_crashed_when', 'preview_crashed_when_code', 'preview_crashed_when_signal', 'preview_crashed_when_lost']);
  const stopped = {...running, state: 'stopped', reason: 'driver'};
  expect(stoppedText(stopped, true)).toBe('preview_stopped_driver_you');
  expect(stoppedText(stopped, false)).toBe('preview_stopped_driver');
  expect(stoppedText({...stopped, reason: 'idle'}, true)).toBe('preview_stopped_idle');
  expect(stoppedText({...running, state: 'exited'}, true)).toBe('preview_stopped_exited');
  expect(stoppedText({...running, state: 'exited', source: 'terminal'}, true)).toBe('preview_stopped_exited_terminal');
  expect([undefined, 60, 180, 90].map((m) => idleTime(m))).toEqual([['preview_time_two_hours', 2], ['preview_time_hour', 1], ['preview_time_hours', 3], ['preview_time_minutes', 90]]);
  expect(fenced('Error: x')).toBe('```\nError: x\n```');
  expect(fenced('a\n````\nb')).toBe('`````\na\n````\nb\n`````');
});

test('barPorts and firstPath', () => {
  expect(barPorts(running)).toEqual([5173, 5174, 5175, 5176]);
  expect(barPorts(undefined)).toEqual([]);
  expect(firstPath(running)).toBe('/settings');
  expect(firstPath({...running, path: '//evil.example'})).toBe('/');
  expect(firstPath(undefined)).toBe('/');
});

test('keptPort and stillServes', () => {
  expect(keptPort(5174, [5173, 5174])).toBe(5174);
  expect(keptPort(5174, [5175])).toBe(5175); // it moved while the tab was hidden
  expect(keptPort(5174, [])).toBe(0);
  expect(stillServes(running, 'r1', 5174)).toBe(true);
  expect(stillServes(running, 'r2', 5174)).toBe(false); // a new run while the pass was asked
  expect(stillServes({...running, ports: [5173]}, 'r1', 5174)).toBe(false);
  expect(stillServes({...running, state: 'stopped'}, 'r1', 5174)).toBe(false);
  expect(stillServes(undefined, 'r1', 5174)).toBe(false);
});

test('validPath', () => {
  for (const p of ['/', '/settings?x=1#top', `/${'a'.repeat(2047)}`]) expect(validPath(p), p).toBe(true);
  for (const p of ['', 'settings', '//host', '/\\host', '/__anorak/enter', '/a\nb', '/a\u007fb', `/${'a'.repeat(2048)}`]) expect(validPath(p), p).toBe(false);
});

test('appAddress', () => {
  expect(appAddress(5173, '/settings')).toBe('http://localhost:5173/settings');
});

test('appCardLook', () => {
  expect(appCardLook('r1', '', running, true)).toBe('running');
  expect(appCardLook('r1', '', {...running, mine: false}, false)).toBe('locked');
  expect(appCardLook('r0', 'stopped', running, true)).toBe('stopped');
  expect(appCardLook('r0', '', running, true)).toBe('stopped');
  expect(appCardLook('r0', 'crashed', running, true)).toBe('crashed');
  expect(appCardLook('r1', '', {...running, state: 'crashed'}, true)).toBe('crashed');
  expect(appCardLook('r1', '', {...running, state: 'exited'}, true)).toBe('stopped');
});

test('keepPanelSetting keeps the latest tasks', () => {
  let all = {};
  for (let i = 0; i < 60; i++) all = keepPanelSetting(all, `t${i}`, {tab: 'preview'});
  expect(Object.keys(all)).toHaveLength(50);
  expect(Object.keys(all)[0]).toBe('t10');
  all = keepPanelSetting(all, 't10', {tab: 'details'});
  expect(Object.keys(all).at(-1)).toBe('t10');
});

test('PassGate', () => {
  const gate = new PassGate();
  const first = gate.next();
  const second = gate.next();
  expect(gate.current(first)).toBe(false);
  expect(gate.current(second)).toBe(true);
});
