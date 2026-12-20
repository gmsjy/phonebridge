(function initPartySync(root) {
  'use strict';

  function finiteNumber(value) {
    return typeof value === 'number' && Number.isFinite(value);
  }

  function computeClockSample(t0, t1, t2, t3) {
    if (![t0, t1, t2, t3].every(finiteNumber)) return null;
    const rawRTT = (t3 - t0) - (t2 - t1);
    return {
      rttMs: Math.max(0, rawRTT),
      offsetMs: ((t1 - t0) + (t2 - t3)) / 2,
    };
  }

  class ClockEstimator {
    constructor(maxSamples, maxAgeMs) {
      this.maxSamples = maxSamples || 16;
      this.maxAgeMs = maxAgeMs || 30000;
      this.samples = [];
    }

    add(sample, atMs) {
      if (!sample || !finiteNumber(sample.rttMs) || !finiteNumber(sample.offsetMs)) {
        return null;
      }
      const at = finiteNumber(atMs) ? atMs : 0;
      this.samples.push({
        rttMs: Math.max(0, sample.rttMs),
        offsetMs: sample.offsetMs,
        atMs: at,
      });
      if (this.samples.length > this.maxSamples) {
        this.samples.splice(0, this.samples.length - this.maxSamples);
      }
      return this.estimate(at);
    }

    clear() {
      this.samples.length = 0;
    }

    estimate(nowMs) {
      if (this.samples.length === 0) return null;
      const now = finiteNumber(nowMs) ? nowMs : 0;
      let usable = this.samples.filter((sample) => (
        sample.atMs === 0 || now <= 0 || now - sample.atMs <= this.maxAgeMs
      ));
      if (usable.length === 0) usable = this.samples.slice();

      let bestRTT = Infinity;
      for (const sample of usable) {
        if (sample.rttMs < bestRTT) bestRTT = sample.rttMs;
      }

      // Prefer the lowest-RTT quartile, then take the median offset. A single
      // lucky packet cannot dominate, while asymmetric-queue outliers can.
      const allowedRTT = bestRTT + Math.max(2, bestRTT * 0.25);
      const offsets = usable
        .filter((sample) => sample.rttMs <= allowedRTT)
        .map((sample) => sample.offsetMs)
        .sort((a, b) => a - b);
      const middle = Math.floor(offsets.length / 2);
      return {
        rttMs: bestRTT,
        offsetMs: offsets.length % 2 === 0
          ? (offsets[middle - 1] + offsets[middle]) / 2
          : offsets[middle],
        sampleCount: offsets.length,
      };
    }
  }

  function computePlayheadMs(state, serverNowMs) {
    if (!state || !finiteNumber(state.positionMs)) return null;
    if (!state.playing) return state.positionMs;
    if (!finiteNumber(state.anchorServerMs) || !finiteNumber(serverNowMs)) return null;
    return state.positionMs + Math.max(0, serverNowMs - state.anchorServerMs);
  }

  function computeTargetServerMs(state, ptsMs) {
    if (!state || !finiteNumber(state.positionMs) ||
        !finiteNumber(state.anchorServerMs) || !finiteNumber(ptsMs)) {
      return null;
    }
    return state.anchorServerMs + (ptsMs - state.positionMs);
  }

  class PlaybackTimeline {
    constructor(sampleRate) {
      this.sampleRate = sampleRate > 0 ? sampleRate : 48000;
      this.reset(null);
    }

    reset(epoch) {
      this.epoch = epoch === null || epoch === undefined ? null : epoch;
      this.baseAudioFrame = null;
      this.basePtsMs = 0;
      this.lastRebased = false;
    }

    schedule(frame, state, serverNowMs, contextTimeSec, calibrationMs) {
      this.lastRebased = false;
      if (!frame || !state || !state.playing || frame.epoch !== this.epoch ||
          !finiteNumber(frame.ptsMs) || !finiteNumber(serverNowMs) ||
          !finiteNumber(contextTimeSec)) {
        return null;
      }
      const calibration = finiteNumber(calibrationMs) ? calibrationMs : 0;
      const contextFrame = Math.floor(contextTimeSec * this.sampleRate);
      const toleranceFrames = Math.round(this.sampleRate * 0.04);

      if (this.baseAudioFrame === null) {
        const targetServerMs = computeTargetServerMs(state, frame.ptsMs);
        if (!finiteNumber(targetServerMs)) return null;
        const delayMs = targetServerMs + calibration - serverNowMs;
        if (delayMs < -40) return null;
        const playAtSec = contextTimeSec + Math.max(0, delayMs) / 1000;
        this.baseAudioFrame = Math.max(contextFrame, Math.round(playAtSec * this.sampleRate));
        this.basePtsMs = frame.ptsMs;
        return this.baseAudioFrame;
      }

      if (frame.ptsMs < this.basePtsMs) return null;
      const playAtFrame = this.baseAudioFrame +
        Math.round((frame.ptsMs - this.basePtsMs) * this.sampleRate / 1000);
      if (playAtFrame < contextFrame - toleranceFrames) return null;

      const targetServerMs = computeTargetServerMs(state, frame.ptsMs);
      if (finiteNumber(targetServerMs)) {
        const desiredDelayMs = targetServerMs + calibration - serverNowMs;
        const mappedDelayMs = ((playAtFrame / this.sampleRate) - contextTimeSec) * 1000;
        if (Math.abs(mappedDelayMs - desiredDelayMs) > 60) {
          if (desiredDelayMs < -40 || desiredDelayMs > 5000) return null;
          const playAtSec = contextTimeSec + Math.max(0, desiredDelayMs) / 1000;
          this.baseAudioFrame = Math.max(
            contextFrame,
            Math.round(playAtSec * this.sampleRate),
          );
          this.basePtsMs = frame.ptsMs;
          this.lastRebased = true;
          return this.baseAudioFrame;
        }
      }
      return playAtFrame;
    }
  }

  function parsePartyAudioFrame(buffer) {
    const view = new DataView(buffer);
    if (view.byteLength < 28 ||
        view.getUint8(0) !== 0x50 || view.getUint8(1) !== 0x42 ||
        view.getUint8(2) !== 0x52 || view.getUint8(3) !== 0x31) {
      return null;
    }
    const sampleRate = view.getUint32(20, true);
    const channelCode = view.getUint8(24);
    const codecCode = view.getUint8(25);
    const payloadBytes = view.byteLength - 28;
    if (channelCode > 2 || codecCode > 1 || payloadBytes < 1) return null;
    const channel = ['mono', 'left', 'right'][channelCode];
    const codec = codecCode === 1 ? 'opus' : 'pcm';
    let pcm = null;
    if (codec === 'pcm') {
      if (payloadBytes < 2 || payloadBytes % 2 !== 0) return null;
      pcm = new Int16Array(payloadBytes / 2);
      for (let i = 0; i < pcm.length; i += 1) {
        pcm[i] = view.getInt16(28 + i * 2, true);
      }
    }
    return {
      epoch: view.getUint32(4, true),
      seq: view.getUint32(8, true),
      ptsMs: Number(view.getBigUint64(12, true)),
      sampleRate,
      channel,
      codec,
      payload: new Uint8Array(buffer, 28).slice(),
      pcm,
    };
  }

  const api = {
    ClockEstimator,
    PlaybackTimeline,
    computeClockSample,
    computePlayheadMs,
    computeTargetServerMs,
    parsePartyAudioFrame,
  };

  if (typeof module !== 'undefined' && module.exports) {
    module.exports = api;
  }
  root.PartySync = api;
}(typeof globalThis !== 'undefined' ? globalThis : this));
