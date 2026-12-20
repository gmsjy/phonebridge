const PARTY_INPUT_RATE = 48000;

class PartyPlaybackProcessor extends AudioWorkletProcessor {
  constructor() {
    super();
    this.epoch = null;
    this.chunks = [];
    this.lateFrames = 0;
    this.receivedFrames = 0;
    this.playedFrames = 0;
    this.lastReportFrame = 0;
    this.maxChunks = 64;

    this.port.onmessage = (event) => {
      const message = event.data;
      if (message.type === 'reset') {
        this.reset(message.epoch);
      } else if (message.type === 'frame') {
        this.push(message);
      }
    };
  }

  reset(epoch) {
    this.epoch = epoch === null || epoch === undefined ? null : epoch;
    this.chunks.length = 0;
  }

  resample(pcm) {
    if (sampleRate === PARTY_INPUT_RATE) {
      const samples = new Float32Array(pcm.length);
      for (let i = 0; i < pcm.length; i += 1) {
        samples[i] = pcm[i] / 32768;
      }
      return samples;
    }
    const outputLength = Math.max(
      1,
      Math.round((pcm.length * sampleRate) / PARTY_INPUT_RATE),
    );
    const samples = new Float32Array(outputLength);
    for (let i = 0; i < outputLength; i += 1) {
      const sourcePosition = (i * PARTY_INPUT_RATE) / sampleRate;
      const sourceIndex = Math.min(pcm.length - 1, Math.floor(sourcePosition));
      const nextIndex = Math.min(pcm.length - 1, sourceIndex + 1);
      const fraction = sourcePosition - Math.floor(sourcePosition);
      const value = pcm[sourceIndex] +
        (pcm[nextIndex] - pcm[sourceIndex]) * fraction;
      samples[i] = value / 32768;
    }
    return samples;
  }

  push(message) {
    if (this.epoch === null || message.epoch !== this.epoch) return;
    const startFrame = Math.round(message.startFrame);
    if (!Number.isFinite(startFrame) || startFrame + 1 < currentFrame) {
      this.lateFrames += 1;
      return;
    }
    const samples = this.resample(message.pcm);
    const chunk = {
      startFrame,
      endFrame: startFrame + samples.length,
      samples,
      seq: message.seq,
    };
    this.receivedFrames += samples.length;

    let insertAt = this.chunks.length;
    while (insertAt > 0 && this.chunks[insertAt - 1].startFrame > startFrame) {
      insertAt -= 1;
    }
    this.chunks.splice(insertAt, 0, chunk);
    if (this.chunks.length > this.maxChunks) {
      this.chunks.shift();
      this.lateFrames += 1;
    }
  }

  process(inputs, outputs) {
    const output = outputs[0][0];
    output.fill(0);
    const blockStart = currentFrame;
    const blockEnd = blockStart + output.length;

    while (this.chunks.length > 0 && this.chunks[0].endFrame <= blockStart) {
      this.chunks.shift();
      this.lateFrames += 1;
    }

    for (const chunk of this.chunks) {
      if (chunk.startFrame >= blockEnd) break;
      if (chunk.endFrame <= blockStart) continue;
      const overlapStart = Math.max(blockStart, chunk.startFrame);
      const overlapEnd = Math.min(blockEnd, chunk.endFrame);
      for (let frame = overlapStart; frame < overlapEnd; frame += 1) {
        output[frame - blockStart] = chunk.samples[frame - chunk.startFrame];
      }
    }
    this.playedFrames += output.length;

    if (currentFrame - this.lastReportFrame >= sampleRate * 2) {
      this.lastReportFrame = currentFrame;
      this.port.postMessage({
        type: 'metrics',
        queuedChunks: this.chunks.length,
        lateFrames: this.lateFrames,
        receivedFrames: this.receivedFrames,
        playedFrames: this.playedFrames,
      });
    }
    return true;
  }
}

registerProcessor('party-playback', PartyPlaybackProcessor);
