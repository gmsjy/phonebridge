// AudioWorklet 处理器：播放电脑声音 + 采集手机麦克风
//
// 播放端（speaker）：
//   主线程收到 PCM 帧后 postMessage 过来，这里放进环形缓冲，
//   按 128 帧一块输出。缓冲欠载时输出静音并计数，页面据此显示状态。
//
// 采集端（mic）：
//   把输入的 128 帧攒成 960 帧一包，转成 int16 发回主线程上传。

const RING_SECONDS = 0.12; // 最多缓存 120ms
const BASE_TARGET_MS = 40;
const MAX_TARGET_MS = 100;

class SpeakerProcessor extends AudioWorkletProcessor {
  constructor(options = {}) {
    super();
    const opts = options.processorOptions || {};
    this.channels = Math.max(1, opts.channels || 2);
    this.sampleRate = sampleRate;
    this.ringFrames = Math.round(this.sampleRate * RING_SECONDS);
    this.ring = new Float32Array(this.ringFrames * this.channels);
    this.write = 0;
    this.read = 0;
    this.available = 0;
    this.underruns = 0;
    this.droppedFrames = 0;
    this.baseTarget = Math.round(this.sampleRate * (BASE_TARGET_MS / 1000));
    this.maxTarget = Math.round(this.sampleRate * (MAX_TARGET_MS / 1000));
    this.target = Math.round(
      this.sampleRate * (Math.max(BASE_TARGET_MS, opts.targetMs || BASE_TARGET_MS) / 1000)
    );
    this.started = false;
    this.consecutiveUnderruns = 0;
    this.stableBlocks = 0;
    this._ticks = 0;

    this.port.onmessage = (event) => {
      const msg = event.data;
      if (msg.type === 'pcm') {
        this.push(msg.data);
      } else if (msg.type === 'reset') {
        this.write = 0;
        this.read = 0;
        this.available = 0;
        this.droppedFrames = 0;
        this.started = false;
      }
    };
  }

  push(int16) {
    const frames = Math.floor(int16.length / this.channels);
    for (let f = 0; f < frames; f++) {
      for (let c = 0; c < this.channels; c++) {
        const idx = (this.write * this.channels + c) % this.ring.length;
        this.ring[idx] = int16[f * this.channels + c] / 32768;
      }
      this.write = (this.write + 1) % this.ringFrames;
      if (this.available < this.ringFrames) {
        this.available++;
      } else {
        this.read = (this.read + 1) % this.ringFrames;
        this.droppedFrames++;
      }
    }
  }

  process(_inputs, outputs) {
    const output = outputs[0];
    const blockFrames = output[0].length;

    // 先攒够目标缓冲再开播，避免开头爆音
    if (!this.started) {
      if (this.available >= this.target) {
        this.started = true;
      } else {
        for (let c = 0; c < output.length; c++) output[c].fill(0);
        return true;
      }
    }

    let underrun = false;
    for (let f = 0; f < blockFrames; f++) {
      if (this.available > 0) {
        for (let c = 0; c < this.channels; c++) {
          const idx = (this.read * this.channels + c) % this.ring.length;
          const ch = output[c];
          if (ch) ch[f] = this.ring[idx];
        }
        this.read = (this.read + 1) % this.ringFrames;
        this.available--;
      } else {
        underrun = true;
        for (let c = 0; c < output.length; c++) {
          const ch = output[c];
          if (ch) ch[f] = 0;
        }
      }
    }

    if (underrun) {
      this.underruns++;
      this.consecutiveUnderruns++;
      this.stableBlocks = 0;
      // 少量欠载只补静音；连续欠载才暂停并适度增大目标缓冲。
      if (this.consecutiveUnderruns >= 4) {
        this.started = false;
        this.target = Math.min(
          this.maxTarget,
          this.target + Math.round(this.sampleRate * 0.02)
        );
        this.consecutiveUnderruns = 0;
      }
    } else {
      this.consecutiveUnderruns = 0;
      this.stableBlocks++;
      if (this.stableBlocks >= 375 && this.target > this.baseTarget) {
        const step = Math.max(1, Math.round(this.sampleRate / 500));
        this.target = Math.max(this.baseTarget, this.target - step);
        this.stableBlocks = 0;
      }
    }

    this._ticks++;
    if (this._ticks >= 50) {
      this._ticks = 0;
      this.port.postMessage({
        type: 'status',
        buffered: this.available,
        underruns: this.underruns,
        dropped: this.droppedFrames,
      });
    }

    return true;
  }
}

class MicProcessor extends AudioWorkletProcessor {
  constructor() {
    super();
    this.frameFrames = 960;
    this.channels = 1;
    this.buffer = new Float32Array(this.frameFrames * this.channels);
    this.filled = 0;
    this.enabled = false;
    this.port.onmessage = (event) => {
      const msg = event.data;
      if (msg.type === 'config') {
        this.frameFrames = msg.frameFrames;
        this.channels = msg.channels;
        this.buffer = new Float32Array(this.frameFrames * this.channels);
        this.filled = 0;
      } else if (msg.type === 'enable') {
        this.enabled = msg.value;
        this.filled = 0;
      }
    };
  }

  process(inputs) {
    if (!this.enabled) return true;
    const input = inputs[0];
    if (!input || input.length === 0) return true;

    const blockFrames = input[0].length;
    for (let f = 0; f < blockFrames; f++) {
      for (let c = 0; c < this.channels; c++) {
        const src = input[c] || input[0];
        this.buffer[this.filled * this.channels + c] = src ? src[f] : 0;
      }
      this.filled++;

      if (this.filled >= this.frameFrames) {
        const pcm = new Int16Array(this.buffer.length);
        for (let i = 0; i < pcm.length; i++) {
          const v = Math.max(-1, Math.min(1, this.buffer[i]));
          pcm[i] = v < 0 ? v * 0x8000 : v * 0x7fff;
        }
        this.port.postMessage({ type: 'pcm', data: pcm }, [pcm.buffer]);
        this.filled = 0;
      }
    }
    return true;
  }
}

registerProcessor('speaker-processor', SpeakerProcessor);
registerProcessor('mic-processor', MicProcessor);
