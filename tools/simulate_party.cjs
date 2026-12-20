'use strict';

const sync = require('../web/party-sync.js');

const SAMPLE_RATE = 48000;
const LEAD_MS = 300;
const FRAME_MS = 20;
const FRAME_COUNT = 6000; // 120 seconds
const SERVER_START_MS = 100000;

function rng(seed) {
  let state = seed >>> 0;
  return () => {
    state += 0x6d2b79f5;
    let value = state;
    value = Math.imul(value ^ (value >>> 15), value | 1);
    value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
    return ((value ^ (value >>> 14)) >>> 0) / 4294967296;
  };
}

function median(values) {
  if (values.length === 0) return 0;
  const sorted = values.slice().sort((a, b) => a - b);
  return sorted[Math.floor(sorted.length / 2)];
}

function clockEstimateFor(client) {
  const random = rng(client.seed);
  const estimator = new sync.ClockEstimator(18, 30000);
  for (let i = 0; i < 16; i += 1) {
    const t0 = i * 250;
    const up = client.upMs + random() * client.jitterMs;
    const down = client.downMs + random() * client.jitterMs;
    const t1 = t0 + client.trueOffsetMs + up;
    const t2 = t1 + 0.3;
    const t3 = t0 + up + 0.3 + down;
    const sample = sync.computeClockSample(t0, t1, t2, t3);
    estimator.add(sample, 4000);
  }
  return estimator.estimate(4000);
}

function simulateLoss(rate) {
  const clients = [
    {
      name: 'phone-a/left',
      seed: 101,
      trueOffsetMs: SERVER_START_MS,
      upMs: 8,
      downMs: 14,
      jitterMs: 4,
    },
    {
      name: 'phone-b/right',
      seed: 202,
      trueOffsetMs: SERVER_START_MS,
      upMs: 18,
      downMs: 22,
      jitterMs: 10,
    },
    {
      name: 'phone-c/mono',
      seed: 303,
      trueOffsetMs: SERVER_START_MS,
      upMs: 12,
      downMs: 38,
      jitterMs: 18,
    },
  ];

  return clients.map((client) => {
    const random = rng(client.seed ^ Math.round(rate * 100000));
    const estimate = clockEstimateFor(client);
    const timeline = new sync.PlaybackTimeline(SAMPLE_RATE);
    timeline.reset(1);
    const state = {
      epoch: 1,
      playing: true,
      positionMs: SERVER_START_MS - LEAD_MS,
      anchorServerMs: SERVER_START_MS,
      leadMs: LEAD_MS,
    };
    const errors = [];
    const droppedPts = [];
    let scheduled = 0;
    let late = 0;
    let minimumArrivalLeadMs = Infinity;
    let lastScheduledPts = null;
    let largestGapMs = 0;

    for (let i = 0; i < FRAME_COUNT; i += 1) {
      const ptsMs = SERVER_START_MS + i * FRAME_MS;
      if (random() < rate) {
        droppedPts.push(ptsMs);
        continue;
      }
      const jitter = random() * client.jitterMs;
      const spike = random() < 0.002 ? 180 : 0;
      const down = client.downMs + jitter + spike;
      const perfAtArrival = ptsMs + down - client.trueOffsetMs;
      const contextTime = perfAtArrival / 1000;
      const serverNowEstimate = perfAtArrival + estimate.offsetMs;
      const startFrame = timeline.schedule(
        { epoch: 1, ptsMs },
        state,
        serverNowEstimate,
        contextTime,
        0,
      );
      minimumArrivalLeadMs = Math.min(minimumArrivalLeadMs, LEAD_MS - down);
      if (startFrame === null) {
        late += 1;
        continue;
      }
      // Measure in the real server clock domain, not the client's estimated
      // domain, so asymmetric-path clock bias is visible.
      const serverPlaybackMs = (contextTime * 1000) + client.trueOffsetMs +
        ((startFrame / SAMPLE_RATE) - contextTime) * 1000;
      errors.push(serverPlaybackMs - (ptsMs + LEAD_MS));
      scheduled += 1;
      if (lastScheduledPts !== null) {
        largestGapMs = Math.max(largestGapMs, ptsMs - lastScheduledPts - FRAME_MS);
      }
      lastScheduledPts = ptsMs;
    }

    let maxAbsError = 0;
    let rms = 0;
    for (const error of errors) {
      maxAbsError = Math.max(maxAbsError, Math.abs(error));
      rms += error * error;
    }
    rms = errors.length ? Math.sqrt(rms / errors.length) : 0;
    return {
      name: client.name,
      estimateError: estimate.offsetMs - client.trueOffsetMs,
      scheduled,
      lost: droppedPts.length,
      late,
      medianErrorMs: median(errors),
      maxAbsErrorMs: maxAbsError,
      rmsMs: rms,
      largestSilentGapMs: largestGapMs,
      minimumArrivalLeadMs,
    };
  });
}

for (const loss of [0, 0.01, 0.05, 0.10]) {
  console.log(
    `\n模拟应用层缺帧率 ${(loss * 100).toFixed(0)}%` +
    '（120 秒，20 ms 帧；对应不可靠传输或慢设备队列丢帧）',
  );
  for (const result of simulateLoss(loss)) {
    console.log(
      [
        result.name,
        `时钟误差 ${result.estimateError.toFixed(1)}ms`,
        `计划成功 ${result.scheduled}`,
        `丢失 ${result.lost}`,
        `迟到 ${result.late}`,
        `中位对齐误差 ${result.medianErrorMs.toFixed(2)}ms`,
        `最大|误差| ${result.maxAbsErrorMs.toFixed(2)}ms`,
        `最大连续静音 ${result.largestSilentGapMs.toFixed(0)}ms`,
        `最小到达余量 ${result.minimumArrivalLeadMs.toFixed(1)}ms`,
      ].join(' · '),
    );
  }
}
