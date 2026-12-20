'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

let Processor = null;
const reports = [];
const sandbox = {
  AudioWorkletProcessor: class {
    constructor() {
      this.port = {
        onmessage: null,
        postMessage(message) {
          reports.push(message);
        },
      };
    }
  },
  registerProcessor(name, processor) {
    assert.equal(name, 'party-playback');
    Processor = processor;
  },
  sampleRate: 48000,
  currentFrame: 0,
};
vm.createContext(sandbox);
const source = fs.readFileSync(
  path.join(__dirname, '..', 'web', 'party-worklet.js'),
  'utf8',
);
vm.runInContext(source, sandbox);
assert.ok(Processor, 'worklet did not register its processor');

const processor = new Processor();
function post(message) {
  processor.port.onmessage({ data: message });
}

post({ type: 'reset', epoch: 2 });
post({
  type: 'frame',
  epoch: 2,
  seq: 1,
  startFrame: 1000,
  pcm: Int16Array.from([32767, -32768]),
});

sandbox.currentFrame = 896;
const firstOutput = [[new Float32Array(128)]];
processor.process([], firstOutput);
assert.equal(firstOutput[0][0][0], 0);
assert.ok(firstOutput[0][0][103] === 0);
assert.ok(Math.abs(firstOutput[0][0][104] - (32767 / 32768)) < 1e-6);
assert.equal(firstOutput[0][0][105], -1);

post({
  type: 'frame',
  epoch: 2,
  seq: 2,
  startFrame: 2000,
  pcm: Int16Array.from([16384, 16384]),
});
sandbox.currentFrame = 1920;
const gapOutput = [[new Float32Array(128)]];
processor.process([], gapOutput);
for (let i = 0; i < 80; i += 1) {
  assert.equal(gapOutput[0][0][i], 0);
}
assert.equal(gapOutput[0][0][80], 0.5);
assert.equal(gapOutput[0][0][81], 0.5);

const queuedBeforeInvalidFrames = processor.chunks.length;
const lateBeforeInvalidFrames = processor.lateFrames;
post({
  type: 'frame',
  epoch: 1,
  seq: 3,
  startFrame: 2048,
  pcm: Int16Array.from([1]),
});
post({
  type: 'frame',
  epoch: 2,
  seq: 4,
  startFrame: 40,
  pcm: Int16Array.from([1]),
});
assert.equal(
  processor.chunks.length,
  queuedBeforeInvalidFrames,
  'old-epoch and late frames must be dropped',
);
assert.equal(processor.lateFrames, lateBeforeInvalidFrames + 1);

sandbox.sampleRate = 44100;
post({ type: 'reset', epoch: 3 });
const ramp = new Int16Array(960);
for (let i = 0; i < ramp.length; i += 1) ramp[i] = i * 10;
post({
  type: 'frame',
  epoch: 3,
  seq: 5,
  startFrame: 5000,
  pcm: ramp,
});
assert.equal(processor.chunks.length, 1);
assert.equal(processor.chunks[0].samples.length, 882);
assert.ok(Math.abs(processor.chunks[0].samples[1] - ((48000 / 44100) * 10) / 32768) < 1e-5);

console.log('ok - AudioWorklet schedules exact frames, preserves loss gaps, filters epoch/late');
console.log('ok - AudioWorklet resamples fallback 44.1 kHz output without changing timeline length');
