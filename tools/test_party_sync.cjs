'use strict';

const assert = require('node:assert/strict');
const sync = require('../web/party-sync.js');

const tests = [];
function test(name, fn) {
  tests.push({ name, fn });
}

test('NTP clock sample computes offset and excludes server processing time', () => {
  const sample = sync.computeClockSample(1000, 6020, 6022, 1040);
  assert.deepEqual(sample, { rttMs: 38, offsetMs: 5001 });
});

test('clock estimator prefers low-RTT offsets and rejects a queued outlier', () => {
  const estimator = new sync.ClockEstimator(16, 30000);
  estimator.add({ rttMs: 90, offsetMs: 900 }, 1000);
  estimator.add({ rttMs: 4, offsetMs: 12 }, 2000);
  estimator.add({ rttMs: 6, offsetMs: 14 }, 3000);
  estimator.add({ rttMs: 5, offsetMs: 13 }, 4000);
  const estimate = estimator.estimate(5000);
  assert.equal(estimate.rttMs, 4);
  assert.equal(estimate.offsetMs, 13);
  assert.equal(estimate.sampleCount, 3);
});

test('playhead follows the server anchor while playing and freezes while paused', () => {
  const playing = {
    playing: true,
    positionMs: 700,
    anchorServerMs: 1000,
  };
  assert.equal(sync.computePlayheadMs(playing, 1250), 950);
  assert.equal(sync.computePlayheadMs({ ...playing, playing: false }, 1250), 700);
  assert.equal(sync.computePlayheadMs(playing, 900), 700);
});

test('different RTT and clock origins map one media timestamp to one server instant', () => {
  const state = {
    epoch: 7,
    playing: true,
    positionMs: 9700,
    anchorServerMs: 10000,
    leadMs: 300,
  };
  const frame = { epoch: 7, ptsMs: 10010 };
  const sampleRate = 48000;

  const clientA = new sync.PlaybackTimeline(sampleRate);
  clientA.reset(7);
  const a = {
    perfNow: 500,
    offsetMs: 9500,
    contextTime: 0.5,
  };
  const aFrame = clientA.schedule(
    frame,
    state,
    a.perfNow + a.offsetMs,
    a.contextTime,
    0,
  );
  assert.equal(aFrame, Math.round(0.81 * sampleRate));
  const aServerPlaybackMs =
    a.perfNow + a.offsetMs + ((aFrame / sampleRate) - a.contextTime) * 1000;

  const clientB = new sync.PlaybackTimeline(sampleRate);
  clientB.reset(7);
  const b = {
    perfNow: 100,
    offsetMs: 9900,
    contextTime: 2.0,
  };
  const bFrame = clientB.schedule(
    frame,
    state,
    b.perfNow + b.offsetMs,
    b.contextTime,
    0,
  );
  assert.equal(bFrame, Math.round(2.31 * sampleRate));
  const bServerPlaybackMs =
    b.perfNow + b.offsetMs + ((bFrame / sampleRate) - b.contextTime) * 1000;

  assert.ok(Math.abs(aServerPlaybackMs - 10310) < 0.03);
  assert.ok(Math.abs(bServerPlaybackMs - 10310) < 0.03);
});

test('packet loss leaves a silent timeline gap instead of advancing later audio', () => {
  const state = {
    epoch: 3,
    playing: true,
    positionMs: 9700,
    anchorServerMs: 10000,
    leadMs: 300,
  };
  const timeline = new sync.PlaybackTimeline(48000);
  timeline.reset(3);
  const serverNow = 10000;
  const first = timeline.schedule(
    { epoch: 3, ptsMs: 10010 },
    state,
    serverNow,
    1,
    0,
  );
  const second = timeline.schedule(
    { epoch: 3, ptsMs: 10030 },
    state,
    serverNow + 20,
    1.02,
    0,
  );
  // 10050 is intentionally lost.
  const afterLoss = timeline.schedule(
    { epoch: 3, ptsMs: 10070 },
    state,
    serverNow + 60,
    1.06,
    0,
  );
  assert.equal(second - first, 960);
  assert.equal(afterLoss - second, 1920);
});

test('late frames and frames from an old epoch are rejected', () => {
  const state = {
    epoch: 4,
    playing: true,
    positionMs: 9700,
    anchorServerMs: 10000,
    leadMs: 300,
  };
  const timeline = new sync.PlaybackTimeline(48000);
  timeline.reset(4);
  assert.equal(
    timeline.schedule({ epoch: 3, ptsMs: 10010 }, state, 10000, 1, 0),
    null,
  );
  assert.equal(
    timeline.schedule({ epoch: 4, ptsMs: 9000 }, state, 10000, 1, 0),
    null,
  );
});

test('large drift or suspend gap re-anchors the timeline with a fresh lead', () => {
  const state = {
    epoch: 5,
    playing: true,
    positionMs: 9700,
    anchorServerMs: 10000,
    leadMs: 300,
  };
  const timeline = new sync.PlaybackTimeline(48000);
  timeline.reset(5);
  const first = timeline.schedule(
    { epoch: 5, ptsMs: 10010 },
    state,
    10000,
    1,
    0,
  );
  assert.equal(first, Math.round(1.31 * 48000));

  // The audio clock only advanced 1 second while the server clock advanced
  // 1.5 seconds, as happens after wake/suspend or severe clock drift.
  const rebased = timeline.schedule(
    { epoch: 5, ptsMs: 11520 },
    state,
    11500,
    2,
    0,
  );
  assert.equal(timeline.lastRebased, true);
  assert.equal(rebased, Math.round(2.32 * 48000));
});

test('binary party frame parser separates channel, codec and little-endian PCM', () => {
  const pcm = [1, -2, 32767, -32768];
  const buffer = new ArrayBuffer(28 + pcm.length * 2);
  const bytes = new Uint8Array(buffer);
  bytes.set([0x50, 0x42, 0x52, 0x31], 0);
  const view = new DataView(buffer);
  view.setUint32(4, 9, true);
  view.setUint32(8, 42, true);
  view.setBigUint64(12, 123456n, true);
  view.setUint32(20, 48000, true);
  view.setUint8(24, 0);
  view.setUint8(25, 0);
  pcm.forEach((value, index) => view.setInt16(28 + index * 2, value, true));

  const parsed = sync.parsePartyAudioFrame(buffer);
  assert.equal(parsed.epoch, 9);
  assert.equal(parsed.seq, 42);
  assert.equal(parsed.ptsMs, 123456);
  assert.equal(parsed.sampleRate, 48000);
  assert.equal(parsed.channel, 'mono');
  assert.equal(parsed.codec, 'pcm');
  assert.deepEqual(Array.from(parsed.pcm), pcm);
});

test('binary party frame parser handles right-channel Opus without PCM conversion', () => {
  const packet = Uint8Array.from([0xf8, 0xff, 0xfe]);
  const buffer = new ArrayBuffer(28 + packet.length);
  const bytes = new Uint8Array(buffer);
  bytes.set([0x50, 0x42, 0x52, 0x31], 0);
  const view = new DataView(buffer);
  view.setUint32(4, 2, true);
  view.setUint32(8, 12, true);
  view.setBigUint64(12, 5000n, true);
  view.setUint32(20, 48000, true);
  view.setUint8(24, 2);
  view.setUint8(25, 1);
  bytes.set(packet, 28);

  const parsed = sync.parsePartyAudioFrame(buffer);
  assert.equal(parsed.channel, 'right');
  assert.equal(parsed.codec, 'opus');
  assert.equal(parsed.ptsMs, 5000);
  assert.equal(parsed.pcm, null);
  assert.deepEqual(Array.from(parsed.payload), Array.from(packet));
});

let failed = 0;
for (const { name, fn } of tests) {
  try {
    fn();
    console.log(`ok - ${name}`);
  } catch (error) {
    failed += 1;
    console.error(`not ok - ${name}`);
    console.error(error);
  }
}
if (failed > 0) {
  console.error(`${failed} of ${tests.length} tests failed`);
  process.exit(1);
}
console.log(`1..${tests.length}`);
