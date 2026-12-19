const $ = (id) => document.getElementById(id);
const state = {
  ws: null,
  ctx: null,
  speakerNode: null,
  micNode: null,
  micStream: null,
  gain: null,
  analyser: null,
  micAnalyser: null,
  speakerOn: false,
  micOn: false,
  recvFrames: 0,
  sentFrames: 0,
  underruns: 0,
  buffered: 0,
  rtt: null,
  config: {
    sampleRate: 48000,
    channels: 2,
    frameFrames: 960,
    micChannels: 1,
    codecs: ['pcm'],
    opus: { frameMS: 20, speakerBitrate: 96000, micBitrate: 48000 },
  },
  codec: { speaker: 'pcm', mic: 'pcm' },
  opusSupport: { speaker: false, mic: false },
  speakerDecoder: null,
  micEncoderBinding: null,
  codecDesired: null,
  codecRequested: null,
  codecRequestInFlight: false,
  codecRequestTimer: null,
  opusRecvLastSeq: null,
  opusRecvGaps: 0,
  micNextSeq: 1,
  micNextTimestamp: 0,
  pingTimer: null,
  reconnectTimer: null,
  reconnectAttempt: 0,
  meterRaf: null,
  wakeLock: null,
  deferredInstall: null,
  keepAwake: true,
  keepAliveAudio: null,
  contextPromise: null,
  lastMessageAt: 0,
  statusRefreshing: false,
  wakeLockPromise: null,
};

const TOKEN_KEY = 'bridge-token';
const WS_PING_INTERVAL_MS = 2000;
const WS_SILENCE_TIMEOUT_MS = 15000;
const MAX_WS_BUFFERED_BYTES = 128 * 1024;
const MAX_OPUS_WS_BUFFERED_BYTES = 8 * 1024;
const STATUS_TIMEOUT_MS = 2500;
const OPUS_HEADER_BYTES = 5;

// 令牌获取顺序：URL 参数 > localStorage（主屏幕启动时 URL 没参数）
// URL 里的令牌在 WebSocket 握手成功后才写入 localStorage，避免错误令牌覆盖已配对令牌。
function resolveToken() {
  const fromUrl = new URLSearchParams(location.search).get('token');
  if (fromUrl) return fromUrl;
  try {
    return localStorage.getItem(TOKEN_KEY) || '';
  } catch {
    return '';
  }
}

function setDot(el, cls) {
  el.className = 'dot' + (cls ? ' ' + cls : '');
}

function log(msg) {
  console.log('[bridge]', msg);
}

function isCurrentSocket(ws) {
  return Boolean(ws && state.ws === ws && ws.readyState === WebSocket.OPEN);
}

async function fetchWithTimeout(url, options = {}, timeoutMs = STATUS_TIMEOUT_MS) {
  const controller = 'AbortController' in window ? new AbortController() : null;
  const timer = controller ? setTimeout(() => controller.abort(), timeoutMs) : null;
  try {
    return await fetch(url, controller ? { ...options, signal: controller.signal } : options);
  } finally {
    if (timer) clearTimeout(timer);
  }
}

function setConnectionUI(text, cls, buttonText, disabled = false) {
  $('connText').textContent = text;
  $('headerDot').className = 'header-dot ' + (cls || '');
  setDot($('connDot'), cls);
  $('connectBtn').disabled = disabled;
  if (buttonText) $('connectBtn').textContent = buttonText;
  $('spkBtn').disabled = cls !== 'on';
  $('micBtn').disabled = cls !== 'on';
  $('mediaBtn').disabled = cls !== 'on';
}

// ---------- 连接 ----------

async function connect(manual = false) {
  if (manual) state.reconnectAttempt = 0;
  const token = resolveToken();
  if (!token) {
    setConnectionUI('缺少令牌', 'bad', '重新连接', false);
    $('hint').textContent = '请用电脑端打印的完整地址（含 ?token=）打开一次。';
    return;
  }

  cancelReconnect();
  if (state.ws && (state.ws.readyState === WebSocket.OPEN || state.ws.readyState === WebSocket.CONNECTING)) {
    return;
  }

  setConnectionUI('正在连接…', 'warn', '连接中…', true);

  const proto = location.protocol === 'https:' ? 'wss' : 'ws';
  const url = `${proto}://${location.host}/ws?token=${encodeURIComponent(token)}`;

  let ws;
  try {
    ws = new WebSocket(url);
  } catch (err) {
    setConnectionUI('连接失败', 'bad', '重新连接', false);
    $('hint').textContent = err.message;
    return;
  }
  ws.binaryType = 'arraybuffer';
  state.ws = ws;
  state.lastMessageAt = 0;
  resetCodecState();

  ws.onopen = () => {
    if (state.ws !== ws) return;
    state.reconnectAttempt = 0;
    state.lastMessageAt = performance.now();
    try {
      localStorage.setItem(TOKEN_KEY, token);
    } catch {}
    setConnectionUI('已连接', 'on', '已连接', false);
    startPing();
    acquireWakeLock();
  };

  ws.onmessage = (event) => {
    if (state.ws !== ws) return;
    state.lastMessageAt = performance.now();
    if (typeof event.data === 'string') {
      let msg;
      try {
        msg = JSON.parse(event.data);
      } catch {
        return;
      }
      if (msg.type === 'config') {
        state.config = {
          ...state.config,
          ...msg,
          codecs: Array.isArray(msg.codecs) ? msg.codecs : ['pcm'],
          opus: { ...(state.config.opus || {}), ...(msg.opus || {}) },
        };
        state.opusSupport = { speaker: false, mic: false };
        log('config ' + JSON.stringify(msg));
        negotiateInitialCodec(ws, msg).catch((err) => {
          log('Opus 能力协商失败：' + (err.message || err));
        });
      } else if (msg.type === 'negotiated') {
        applyNegotiatedCodec(ws, msg);
      } else if (msg.type === 'pong') {
        if (typeof msg.t === 'number') state.rtt = performance.now() - msg.t;
      } else if (msg.type === 'media-control' && msg.action === 'toggle') {
        if (msg.ok === false && msg.message === '媒体控制执行中') {
          $('mediaHint').textContent = '正在发送…';
        } else {
          $('mediaHint').textContent = msg.ok ? '已发送播放 / 暂停指令' : (msg.message || '指令失败');
        }
      }
      return;
    }

    const buf = event.data;
    if (!buf || buf.byteLength < 2) return;
    const kind = new Uint8Array(buf, 0, 1)[0];
    if (kind === 0x01) {
      const expected = state.config.frameFrames * state.config.channels * 2;
      if (buf.byteLength !== expected + 1) {
        log(`丢弃异常音频帧：${buf.byteLength} != ${expected + 1}`);
        return;
      }
      const pcm = new Int16Array(buf.slice(1));
      state.recvFrames++;
      if (state.speakerNode) {
        state.speakerNode.port.postMessage({ type: 'pcm', data: pcm }, [pcm.buffer]);
      }
    } else if (kind === 0x03) {
      state.recvFrames++;
      handleIncomingOpusFrame(ws, buf);
    }
  };

  ws.onclose = async () => {
    if (state.ws !== ws) return;
    stopPing();
    state.ws = null;
    state.lastMessageAt = 0;
    $('spkBtn').disabled = true;
    $('micBtn').disabled = true;
    $('mediaBtn').disabled = true;
    $('mediaHint').textContent = '控制电脑正在播放的音乐或视频';
    resetCodecState();
    teardownAudio();
    const diagnosis = await diagnoseClose();
    if (state.ws) return;
    setConnectionUI(diagnosis.reason, diagnosis.fatal ? 'bad' : 'warn', '重新连接', false);
    if (diagnosis.fatal) {
      $('hint').textContent = diagnosis.reason;
    } else {
      scheduleReconnect();
    }
  };

  ws.onerror = () => {
    if (state.ws !== ws) return;
    setConnectionUI('连接出错', 'bad', '重新连接', false);
  };
}

function cancelReconnect() {
  if (state.reconnectTimer) {
    clearTimeout(state.reconnectTimer);
    state.reconnectTimer = null;
  }
}

function scheduleReconnect() {
  if (state.reconnectTimer || !resolveToken()) return;
  const delay = Math.min(30000, 1000 * 2 ** Math.min(state.reconnectAttempt, 4));
  state.reconnectAttempt++;
  state.reconnectTimer = setTimeout(() => {
    state.reconnectTimer = null;
    connect();
  }, delay);
  const seconds = Math.round(delay / 1000);
  $('connectBtn').disabled = false;
  $('connectBtn').textContent = `重连中 ${seconds}s`;
  $('connText').textContent = `连接已断开，${seconds} 秒后重试`;
  $('headerDot').className = 'header-dot warn';
  setDot($('connDot'), 'warn');
}

async function diagnoseClose() {
  const token = resolveToken();
  if (!token) return { fatal: true, reason: '缺少令牌，请重新扫码配对' };
  try {
    const res = await fetchWithTimeout('/api/status', {
      headers: { 'X-Bridge-Token': token },
      cache: 'no-store',
    });
    if (res.status === 403) {
      return { fatal: true, reason: '令牌无效，请重新扫码配对' };
    }
    if (res.ok) {
      const data = await res.json();
      if (data.connected) {
        return { fatal: false, reason: '已有其他手机连接' };
      }
    }
  } catch {}
  return { fatal: false, reason: '连接已断开' };
}

function startPing() {
  stopPing();
  state.pingTimer = setInterval(() => {
    const ws = state.ws;
    if (!ws || ws.readyState !== WebSocket.OPEN) return;
    if (state.lastMessageAt && performance.now() - state.lastMessageAt > WS_SILENCE_TIMEOUT_MS) {
      log('连接心跳超时，主动重连');
      ws.close();
      return;
    }
    try {
      ws.send(JSON.stringify({ type: 'ping', t: performance.now() }));
    } catch (err) {
      log('心跳发送失败：' + err.message);
      ws.close();
    }
  }, WS_PING_INTERVAL_MS);
}

function stopPing() {
  if (state.pingTimer) {
    clearInterval(state.pingTimer);
    state.pingTimer = null;
  }
}

// ---------- Opus 协商与 WebCodecs ----------

function opusSettings() {
  const opus = state.config.opus || {};
  return {
    frameMS: Number(opus.frameMS) || 20,
    speakerBitrate: Number(opus.speakerBitrate) || 96000,
    micBitrate: Number(opus.micBitrate) || 48000,
  };
}

function opusFrameDurationUs() {
  return Math.round(opusSettings().frameMS * 1000);
}

function codecLabel(codec) {
  return codec === 'opus' ? 'Opus' : 'PCM';
}

function resetCodecState() {
  closeSpeakerDecoder();
  closeMicEncoderBinding();
  if (state.codecRequestTimer) {
    clearTimeout(state.codecRequestTimer);
    state.codecRequestTimer = null;
  }
  state.codec = { speaker: 'pcm', mic: 'pcm' };
  state.opusSupport = { speaker: false, mic: false };
  state.codecDesired = null;
  state.codecRequested = null;
  state.codecRequestInFlight = false;
  state.opusRecvLastSeq = null;
  state.opusRecvGaps = 0;
  state.micNextSeq = 1;
  state.micNextTimestamp = 0;
}

function closeSpeakerDecoder() {
  const decoder = state.speakerDecoder;
  state.speakerDecoder = null;
  state.opusRecvLastSeq = null;
  if (!decoder) return;
  try {
    if (decoder.state !== 'closed') decoder.close();
  } catch {}
}

function closeMicEncoderBinding() {
  const binding = state.micEncoderBinding;
  state.micEncoderBinding = null;
  if (!binding) return;
  try {
    binding.pendingSequences.clear();
    if (binding.encoder.state !== 'closed') binding.encoder.close();
  } catch {}
}

function speakerDecoderConfig() {
  return {
    codec: 'opus',
    sampleRate: state.config.sampleRate,
    numberOfChannels: state.config.channels,
  };
}

function micEncoderConfig() {
  const settings = opusSettings();
  return {
    codec: 'opus',
    sampleRate: state.config.sampleRate,
    numberOfChannels: state.config.micChannels,
    bitrate: settings.micBitrate,
    opus: {
      format: 'opus',
      frameDuration: opusFrameDurationUs(),
      application: 'voip',
      signal: 'voice',
      complexity: 5,
      packetlossperc: 0,
      useinbandfec: false,
      usedtx: false,
    },
  };
}

async function isWebCodecConfigSupported(ctor, config) {
  if (typeof ctor !== 'function' || typeof ctor.isConfigSupported !== 'function') return false;
  try {
    const result = await ctor.isConfigSupported(config);
    return Boolean(result && result.supported);
  } catch {
    return false;
  }
}

async function detectOpusSupport() {
  if (
    typeof window.AudioDecoder !== 'function' ||
    typeof window.AudioEncoder !== 'function' ||
    typeof window.AudioData !== 'function' ||
    typeof window.EncodedAudioChunk !== 'function'
  ) {
    return { speaker: false, mic: false };
  }
  const [speaker, mic] = await Promise.all([
    isWebCodecConfigSupported(window.AudioDecoder, speakerDecoderConfig()),
    isWebCodecConfigSupported(window.AudioEncoder, micEncoderConfig()),
  ]);
  return { speaker, mic };
}

async function negotiateInitialCodec(ws, config) {
  const codecs = Array.isArray(config.codecs) ? config.codecs : ['pcm'];
  if (!codecs.includes('opus')) return;
  const support = await detectOpusSupport();
  if (!isCurrentSocket(ws)) return;
  state.opusSupport = support;
  const speaker = support.speaker ? 'opus' : 'pcm';
  const mic = support.mic ? 'opus' : 'pcm';
  if (speaker === 'opus' || mic === 'opus') {
    requestCodec(ws, speaker, mic);
  }
  log(`Opus 能力：扬声器=${support.speaker} 麦克风=${support.mic}`);
}

function requestCodec(ws, speaker, mic) {
  if (!isCurrentSocket(ws)) return;
  const desired = { speaker: speaker === 'opus' ? 'opus' : 'pcm', mic: mic === 'opus' ? 'opus' : 'pcm' };
  state.codecDesired = desired;
  if (!state.codecRequestInFlight) {
    sendCodecRequest(ws);
  }
}

function sendCodecRequest(ws) {
  const desired = state.codecDesired;
  if (!desired || !isCurrentSocket(ws)) {
    state.codecRequestInFlight = false;
    return;
  }
  state.codecRequested = { ...desired };
  state.codecRequestInFlight = true;
  if (state.codecRequestTimer) clearTimeout(state.codecRequestTimer);
  state.codecRequestTimer = setTimeout(() => {
    if (state.ws === ws) state.codecRequestInFlight = false;
    state.codecRequestTimer = null;
  }, 5000);
  try {
    ws.send(JSON.stringify({ type: 'negotiate', speaker: desired.speaker, mic: desired.mic }));
  } catch (err) {
    state.codecRequestInFlight = false;
    log('发送编码协商失败：' + (err.message || err));
  }
}

function applyNegotiatedCodec(ws, msg) {
  if (!isCurrentSocket(ws)) return;
  const previous = state.codec;
  const next = {
    speaker: msg.speaker === 'opus' ? 'opus' : 'pcm',
    mic: msg.mic === 'opus' ? 'opus' : 'pcm',
  };
  state.codec = next;
  state.codecRequestInFlight = false;
  if (state.codecRequestTimer) {
    clearTimeout(state.codecRequestTimer);
    state.codecRequestTimer = null;
  }
  if (previous.speaker === 'opus' && next.speaker !== 'opus') closeSpeakerDecoder();
  if (previous.mic === 'opus' && next.mic !== 'opus') closeMicEncoderBinding();

  const desired = state.codecDesired;
  const requested = state.codecRequested;
  state.codecRequested = null;
  if (
    desired &&
    requested &&
    (desired.speaker !== requested.speaker || desired.mic !== requested.mic) &&
    (desired.speaker !== next.speaker || desired.mic !== next.mic)
  ) {
    sendCodecRequest(ws);
  }
  log(`编码协商结果：电脑→手机=${codecLabel(next.speaker)}，手机→电脑=${codecLabel(next.mic)}`);
}

function ensureSpeakerDecoder(ws) {
  if (state.speakerDecoder) return state.speakerDecoder;
  if (!state.opusSupport.speaker) return null;

  let decoder = null;
  try {
    decoder = new AudioDecoder({
      output: (audioData) => handleDecodedSpeakerAudio(ws, decoder, audioData),
      error: (err) => handleSpeakerDecoderFailure(ws, decoder, err),
    });
    decoder.configure(speakerDecoderConfig());
    state.speakerDecoder = decoder;
    return decoder;
  } catch (err) {
    if (decoder) {
      try {
        if (decoder.state !== 'closed') decoder.close();
      } catch {}
    }
    fallbackSpeakerToPCM(ws, err);
    return null;
  }
}

function handleIncomingOpusFrame(ws, buf) {
  if (!isCurrentSocket(ws) || buf.byteLength < OPUS_HEADER_BYTES + 2) return;
  const view = new DataView(buf);
  const seq = view.getUint32(1, false);
  const delta = state.opusRecvLastSeq == null ? 1 : (seq - state.opusRecvLastSeq) >>> 0;
  if (delta === 0 || delta >= 0x80000000) return;
  if (state.opusRecvLastSeq != null && delta > 1) {
    state.opusRecvGaps += delta - 1;
  }
  state.opusRecvLastSeq = seq;

  const decoder = ensureSpeakerDecoder(ws);
  if (!decoder) return;
  const payload = new Uint8Array(buf, OPUS_HEADER_BYTES).slice();
  try {
    decoder.decode(
      new EncodedAudioChunk({
        type: 'key',
        timestamp: seq * opusFrameDurationUs(),
        duration: opusFrameDurationUs(),
        data: payload,
      })
    );
  } catch (err) {
    handleSpeakerDecoderFailure(ws, decoder, err);
  }
}

function handleDecodedSpeakerAudio(ws, decoder, audioData) {
  try {
    if (state.speakerDecoder !== decoder) return;
    const channels = state.config.channels;
    const frames = audioData.numberOfFrames;
    const decodedChannels = audioData.numberOfChannels;
    if (frames <= 0 || decodedChannels <= 0) return;

    const plane = new Float32Array(frames);
    const pcm = new Int16Array(frames * channels);
    for (let channel = 0; channel < channels; channel++) {
      const planeIndex = Math.min(channel, decodedChannels - 1);
      audioData.copyTo(plane, { planeIndex, format: 'f32-planar' });
      for (let frame = 0; frame < frames; frame++) {
        const value = Math.max(-1, Math.min(1, plane[frame]));
        pcm[frame * channels + channel] = value < 0 ? value * 0x8000 : value * 0x7fff;
      }
    }
    if (state.speakerNode && isCurrentSocket(ws)) {
      state.speakerNode.port.postMessage({ type: 'pcm', data: pcm }, [pcm.buffer]);
    }
  } catch (err) {
    handleSpeakerDecoderFailure(ws, decoder, err);
  } finally {
    audioData.close();
  }
}

function handleSpeakerDecoderFailure(ws, decoder, err) {
  if (state.speakerDecoder === decoder) {
    closeSpeakerDecoder();
  }
  fallbackSpeakerToPCM(ws, err);
}

function fallbackSpeakerToPCM(ws, err) {
  if (state.codec.speaker !== 'opus' && !state.opusSupport.speaker) return;
  log('Opus 播放解码失败，回退 PCM：' + (err && err.message ? err.message : err));
  state.opusSupport.speaker = false;
  state.codec = { ...state.codec, speaker: 'pcm' };
  requestCodec(ws, 'pcm', state.codec.mic);
}

function ensureMicEncoder(ws) {
  if (state.micEncoderBinding) return state.micEncoderBinding;
  if (!state.opusSupport.mic) return null;

  const binding = { encoder: null, pendingSequences: new Map() };
  try {
    binding.encoder = new AudioEncoder({
      output: (chunk) => handleMicEncodedChunk(ws, binding, chunk),
      error: (err) => handleMicEncoderFailure(ws, binding, err),
    });
    binding.encoder.configure(micEncoderConfig());
    state.micEncoderBinding = binding;
    return binding;
  } catch (err) {
    if (binding.encoder) {
      try {
        if (binding.encoder.state !== 'closed') binding.encoder.close();
      } catch {}
    }
    fallbackMicToPCM(ws, err);
    return null;
  }
}

function sendMicrophoneFrame(ws, int16) {
  if (state.codec.mic === 'opus' && state.opusSupport.mic) {
    if (ws.bufferedAmount > MAX_OPUS_WS_BUFFERED_BYTES) {
      state.micNextSeq = (state.micNextSeq + 1) >>> 0;
      state.micNextTimestamp += opusFrameDurationUs();
      return;
    }

    const binding = ensureMicEncoder(ws);
    if (binding) {
      const seq = state.micNextSeq;
      const timestamp = state.micNextTimestamp;
      state.micNextSeq = (state.micNextSeq + 1) >>> 0;
      state.micNextTimestamp += opusFrameDurationUs();
      const channels = state.config.micChannels;
      const frames = Math.floor(int16.length / channels);
      let audioData = null;
      try {
        audioData = new AudioData({
          format: 's16',
          sampleRate: state.config.sampleRate,
          numberOfFrames: frames,
          numberOfChannels: channels,
          timestamp,
          data: int16,
        });
        binding.pendingSequences.set(timestamp, seq);
        binding.encoder.encode(audioData);
        return;
      } catch (err) {
        binding.pendingSequences.delete(timestamp);
        handleMicEncoderFailure(ws, binding, err);
      } finally {
        if (audioData) audioData.close();
      }
    }
  }

  if (ws.bufferedAmount > MAX_WS_BUFFERED_BYTES) return;
  const out = new Uint8Array(int16.byteLength + 1);
  out[0] = 0x02;
  out.set(new Uint8Array(int16.buffer, int16.byteOffset, int16.byteLength), 1);
  try {
    ws.send(out.buffer);
    state.sentFrames++;
  } catch (err) {
    log('麦克风音频发送失败：' + err.message);
    ws.close();
  }
}

function handleMicEncodedChunk(ws, binding, chunk) {
  if (state.micEncoderBinding !== binding || !isCurrentSocket(ws)) return;
  const seq = binding.pendingSequences.get(chunk.timestamp);
  binding.pendingSequences.delete(chunk.timestamp);
  if (seq == null) return;
  if (chunk.duration != null && Math.abs(chunk.duration - opusFrameDurationUs()) > 1) {
    handleMicEncoderFailure(ws, binding, new Error('Opus 编码帧长不是 20 ms'));
    return;
  }
  if (chunk.byteLength < 1 || chunk.byteLength > 1275) {
    if (chunk.byteLength > 1275) {
      handleMicEncoderFailure(ws, binding, new Error('Opus 编码包过大'));
    }
    return;
  }

  const payload = new Uint8Array(chunk.byteLength);
  try {
    chunk.copyTo(payload);
    if (
      payload.length >= 4 &&
      payload[0] === 0x4f &&
      payload[1] === 0x67 &&
      payload[2] === 0x67 &&
      payload[3] === 0x53
    ) {
      handleMicEncoderFailure(ws, binding, new Error('浏览器返回了 Ogg 容器而不是裸 Opus 包'));
      return;
    }
  } catch (err) {
    handleMicEncoderFailure(ws, binding, err);
    return;
  }
  if (ws.bufferedAmount > MAX_OPUS_WS_BUFFERED_BYTES) return;

  const out = new Uint8Array(OPUS_HEADER_BYTES + payload.length);
  out[0] = 0x04;
  new DataView(out.buffer).setUint32(1, seq >>> 0, false);
  out.set(payload, OPUS_HEADER_BYTES);
  try {
    ws.send(out.buffer);
    state.sentFrames++;
  } catch (err) {
    log('Opus 麦克风发送失败：' + err.message);
    ws.close();
  }
}

function handleMicEncoderFailure(ws, binding, err) {
  if (state.micEncoderBinding === binding) {
    closeMicEncoderBinding();
  } else if (binding && binding.encoder) {
    try {
      if (binding.encoder.state !== 'closed') binding.encoder.close();
    } catch {}
  }
  fallbackMicToPCM(ws, err);
}

function fallbackMicToPCM(ws, err) {
  if (state.codec.mic !== 'opus' && !state.opusSupport.mic) return;
  log('Opus 麦克风编码失败，回退 PCM：' + (err && err.message ? err.message : err));
  state.opusSupport.mic = false;
  state.codec = { ...state.codec, mic: 'pcm' };
  requestCodec(ws, state.codec.speaker, 'pcm');
}

// ---------- 音频 ----------

async function ensureContext() {
  if (state.contextPromise) return state.contextPromise;
  if (state.ctx) return state.ctx;
  const AudioCtx = window.AudioContext || window.webkitAudioContext;
  const ctx = new AudioCtx({ sampleRate: state.config.sampleRate, latencyHint: 'interactive' });
  ctx.addEventListener('statechange', () => {
    if (state.ctx === ctx && ctx.state === 'suspended' && document.visibilityState === 'visible') {
      resumeAudioContext();
    }
  });
  state.ctx = ctx;
  const promise = (async () => {
    try {
      await ctx.audioWorklet.addModule('/static/worklet.js');
      return ctx;
    } catch (err) {
      if (state.ctx === ctx) state.ctx = null;
      try {
        await ctx.close();
      } catch {}
      throw err;
    }
  })();
  state.contextPromise = promise;
  try {
    return await promise;
  } finally {
    if (state.contextPromise === promise) state.contextPromise = null;
  }
}

async function resumeAudioContext() {
  const ctx = state.ctx;
  if (!ctx || ctx.state !== 'suspended' || !isCurrentSocket(state.ws)) return;
  if (!state.speakerOn && !state.micOn) return;
  try {
    await ctx.resume();
  } catch (err) {
    log('音频上下文恢复失败：' + err.message);
  }
}

async function startSpeaker() {
  const ws = state.ws;
  const ctx = await ensureContext();
  if (!isCurrentSocket(ws) || state.ctx !== ctx) return;
  if (ctx.state === 'suspended') await ctx.resume();
  if (!isCurrentSocket(ws) || state.ctx !== ctx) return;

  let node;
  let gain;
  let analyser;
  try {
    node = new AudioWorkletNode(ctx, 'speaker-processor', {
      numberOfInputs: 0,
      numberOfOutputs: 1,
      outputChannelCount: [state.config.channels],
      processorOptions: {
        channels: state.config.channels,
        targetMs: 60,
      },
    });
    node.port.onmessage = (event) => {
      if (state.speakerNode !== node) return;
      const msg = event.data;
      if (msg.type === 'status') {
        state.buffered = msg.buffered;
        state.underruns = msg.underruns;
      }
    };

    gain = ctx.createGain();
    gain.gain.value = Number($('vol').value) / 100;

    analyser = ctx.createAnalyser();
    analyser.fftSize = 512;

    node.connect(gain).connect(analyser).connect(ctx.destination);
  } catch (err) {
    if (node) {
      try { node.disconnect(); } catch {}
    }
    if (gain) {
      try { gain.disconnect(); } catch {}
    }
    if (analyser) {
      try { analyser.disconnect(); } catch {}
    }
    throw err;
  }

  state.speakerNode = node;
  state.gain = gain;
  state.analyser = analyser;
  state.speakerOn = true;

  $('spkBtn').textContent = '停止播放';
  $('spkBtn').classList.add('is-active');
  $('spkState').textContent = '播放中';
  $('spkDot').className = 'feature-dot on';
  setupMediaSession();
  startKeepAlive();
  updateMediaSessionState();
  startMeters();
}

function stopSpeaker() {
  if (state.speakerNode) {
    try {
      state.speakerNode.port.postMessage({ type: 'reset' });
      state.speakerNode.disconnect();
    } catch {}
    state.speakerNode = null;
  }
  if (state.gain) {
    try { state.gain.disconnect(); } catch {}
    state.gain = null;
  }
  if (state.analyser) {
    try { state.analyser.disconnect(); } catch {}
    state.analyser = null;
  }
  state.speakerOn = false;
  $('spkBtn').textContent = '开始播放';
  $('spkBtn').classList.remove('is-active');
  $('spkState').textContent = '待机';
  $('spkDot').className = 'feature-dot';
  $('spkMeter').style.width = '0%';
  stopKeepAlive();
  updateMediaSessionState();
  if (!state.micOn) stopMeters();
}

function stopMediaStream(stream) {
  if (!stream) return;
  try {
    stream.getTracks().forEach((track) => track.stop());
  } catch {}
}

async function startMic() {
  if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
    $('micState').textContent = '浏览器不支持';
    $('micDot').className = 'feature-dot bad';
    return;
  }

  const ws = state.ws;
  let stream;
  try {
    stream = await navigator.mediaDevices.getUserMedia({
      audio: {
        channelCount: state.config.micChannels,
        echoCancellation: false,
        noiseSuppression: false,
        autoGainControl: false,
      },
    });
  } catch (err) {
    $('micState').textContent = '权限被拒绝';
    $('micDot').className = 'feature-dot bad';
    $('hint').textContent = `麦克风权限被拒绝：${err.name}`;
    return;
  }

  if (!isCurrentSocket(ws)) {
    stopMediaStream(stream);
    return;
  }

  let source;
  let node;
  let analyser;
  try {
    const ctx = await ensureContext();
    if (!isCurrentSocket(ws) || state.ctx !== ctx) {
      stopMediaStream(stream);
      return;
    }
    if (ctx.state === 'suspended') await ctx.resume();
    if (!isCurrentSocket(ws) || state.ctx !== ctx) {
      stopMediaStream(stream);
      return;
    }

    source = ctx.createMediaStreamSource(stream);
    node = new AudioWorkletNode(ctx, 'mic-processor', {
      numberOfInputs: 1,
      numberOfOutputs: 0,
      channelCount: state.config.micChannels,
      channelCountMode: 'explicit',
    });
    node.port.postMessage({
      type: 'config',
      frameFrames: state.config.frameFrames,
      channels: state.config.micChannels,
    });
    node.port.onmessage = (event) => {
      const msg = event.data;
      if (msg.type !== 'pcm' || state.micNode !== node || !isCurrentSocket(ws)) return;
      sendMicrophoneFrame(ws, msg.data);
    };

    analyser = ctx.createAnalyser();
    analyser.fftSize = 512;
    source.connect(analyser);
    source.connect(node);
  } catch (err) {
    if (node) {
      try { node.disconnect(); } catch {}
    }
    if (analyser) {
      try { analyser.disconnect(); } catch {}
    }
    if (source) {
      try { source.disconnect(); } catch {}
    }
    stopMediaStream(stream);
    throw err;
  }

  state.micStream = stream;
  state.micNode = node;
  state.micAnalyser = analyser;
  state.micOn = true;
  state.keepAwake = true;
  $('keepAwake').checked = true;
  $('keepAwake').disabled = true;
  if (!('wakeLock' in navigator)) {
    $('hint').textContent = '当前浏览器不支持屏幕常亮；使用麦克风时请保持页面在前台并手动关闭自动锁屏。';
  }
  acquireWakeLock();
  node.port.postMessage({ type: 'enable', value: true });

  $('micBtn').textContent = '停止说话';
  $('micBtn').classList.add('is-active');
  $('micState').textContent = '正在上传';
  $('micDot').className = 'feature-dot on';
  startMeters();
}

function stopMic() {
  if (state.micEncoderBinding) closeMicEncoderBinding();
  if (state.micNode) {
    try {
      state.micNode.port.postMessage({ type: 'enable', value: false });
      state.micNode.disconnect();
    } catch {}
    state.micNode = null;
  }
  if (state.micStream) {
    stopMediaStream(state.micStream);
    state.micStream = null;
  }
  if (state.micAnalyser) {
    try { state.micAnalyser.disconnect(); } catch {}
    state.micAnalyser = null;
  }
  state.micOn = false;
  $('keepAwake').disabled = false;
  $('micBtn').textContent = '开始说话';
  $('micBtn').classList.remove('is-active');
  $('micState').textContent = '待机';
  $('micDot').className = 'feature-dot';
  $('micMeter').style.width = '0%';
  if (!state.speakerOn) stopMeters();
}

function teardownAudio() {
  stopSpeaker();
  stopMic();
  state.contextPromise = null;
  if (state.ctx) {
    const ctx = state.ctx;
    state.ctx = null;
    try {
      const closing = ctx.close();
      if (closing && closing.catch) closing.catch(() => {});
    } catch {}
  }
  releaseWakeLock();
}

// ---------- 电平表 / 状态 ----------

function meterValue(analyser) {
  const buf = new Uint8Array(analyser.fftSize);
  analyser.getByteTimeDomainData(buf);
  let peak = 0;
  for (let i = 0; i < buf.length; i++) {
    const v = Math.abs(buf[i] - 128) / 128;
    if (v > peak) peak = v;
  }
  return Math.min(100, peak * 180);
}

function startMeters() {
  if (state.meterRaf) return;
  const tick = () => {
    if (state.analyser) $('spkMeter').style.width = meterValue(state.analyser) + '%';
    if (state.micAnalyser) $('micMeter').style.width = meterValue(state.micAnalyser) + '%';

    const ms = Math.round(state.buffered / state.config.sampleRate * 1000);
    $('sBuffered').textContent = state.speakerOn ? ms + ' ms' : '–';
    $('sUnderrun').textContent = state.speakerOn ? String(state.underruns) : '–';
    $('sRecv').textContent = String(state.recvFrames);
    $('sSent').textContent = String(state.sentFrames);
    $('sRtt').textContent = state.rtt == null ? '–' : Math.round(state.rtt) + ' ms';
    const speakerCodec = codecLabel(state.codec.speaker);
    const micCodec = codecLabel(state.codec.mic);
    $('sCodec').textContent =
      speakerCodec === micCodec ? speakerCodec : `${speakerCodec}/${micCodec}`;

    state.meterRaf = requestAnimationFrame(tick);
  };
  state.meterRaf = requestAnimationFrame(tick);
}

function stopMeters() {
  if (state.meterRaf) {
    cancelAnimationFrame(state.meterRaf);
    state.meterRaf = null;
  }
}

async function refreshServerStatus() {
  if (state.statusRefreshing) return;
  const token = resolveToken();
  if (!token) return;
  state.statusRefreshing = true;
  try {
    const res = await fetchWithTimeout('/api/status', {
      headers: { 'X-Bridge-Token': token },
      cache: 'no-store',
    });
    if (res.status === 403) {
      $('sServer').textContent = '令牌无效';
      return;
    }
    const data = await res.json();
    $('sServer').textContent = data.connected ? '电脑在线' : '等待连接';
    $('sSink').textContent = data.micSink ? (data.micSink.includes('虚拟声卡') ? '虚拟声卡' : '录音文件') : '–';
    if (data.captureError) {
      $('hint').textContent = '电脑端采集出错：' + data.captureError;
    } else if (data.micSinkError) {
      $('hint').textContent = '电脑端麦克风落点：' + data.micSinkError;
    } else {
      $('hint').textContent = '手机麦克风落点：' + (data.micSink || '–');
    }
  } catch {
    $('sServer').textContent = '–';
  } finally {
    state.statusRefreshing = false;
  }
}

// ---------- 屏幕常亮 ----------

async function acquireWakeLock() {
  if (!state.keepAwake || !('wakeLock' in navigator)) return;
  if (state.wakeLock && !state.wakeLock.released) return;
  if (state.wakeLockPromise) return state.wakeLockPromise;
  const request = (async () => {
    try {
      const lock = await navigator.wakeLock.request('screen');
      if (!state.keepAwake || !state.ws || document.visibilityState !== 'visible') {
        try { await lock.release(); } catch {}
        return;
      }
      state.wakeLock = lock;
      lock.addEventListener('release', () => {
        if (state.wakeLock === lock) state.wakeLock = null;
        if (state.keepAwake && state.ws && document.visibilityState === 'visible') {
          setTimeout(acquireWakeLock, 0);
        }
      });
    } catch {}
  })();
  state.wakeLockPromise = request;
  try {
    await request;
  } finally {
    if (state.wakeLockPromise === request) state.wakeLockPromise = null;
  }
}

function releaseWakeLock() {
  if (state.wakeLock) {
    const lock = state.wakeLock;
    state.wakeLock = null;
    try { lock.release(); } catch {}
  }
}

// ---------- 静音音频保活 ----------

async function startKeepAlive() {
  const audio = $('keepAliveAudio');
  state.keepAliveAudio = audio;
  audio.volume = 0;
  try {
    await audio.play();
    if (state.keepAliveAudio !== audio) {
      audio.pause();
      return;
    }
    log('静音保活音频已启动');
  } catch (err) {
    log('静音保活音频启动失败：' + err.message);
  }
}

function stopKeepAlive() {
  if (!state.keepAliveAudio) return;
  state.keepAliveAudio.pause();
  state.keepAliveAudio.currentTime = 0;
  state.keepAliveAudio = null;
}

// ---------- Media Session ----------

function setupMediaSession() {
  if (!('mediaSession' in navigator)) return;
  try {
    navigator.mediaSession.metadata = new MediaMetadata({
      title: '电脑声音',
      artist: '手机音响',
      album: '无线音频桥',
      artwork: [
        { src: '/static/icons/icon-192.png', sizes: '192x192', type: 'image/png' },
        { src: '/static/icons/icon-512.png', sizes: '512x512', type: 'image/png' },
      ],
    });
    navigator.mediaSession.playbackState = 'playing';

    navigator.mediaSession.setActionHandler('play', () => {
      if (!state.speakerOn) $('spkBtn').click();
    });
    navigator.mediaSession.setActionHandler('pause', () => {
      if (state.speakerOn) $('spkBtn').click();
    });
    navigator.mediaSession.setActionHandler('stop', () => {
      if (state.speakerOn) $('spkBtn').click();
    });
  } catch (err) {
    log('mediaSession 设置失败：' + err.message);
  }
}

function updateMediaSessionState() {
  if (!('mediaSession' in navigator)) return;
  try {
    navigator.mediaSession.playbackState = state.speakerOn ? 'playing' : 'paused';
  } catch {}
}

// ---------- PWA ----------

async function registerServiceWorker() {
  if (!('serviceWorker' in navigator)) {
    log('此浏览器不支持 Service Worker');
    return;
  }
  try {
    const reg = await navigator.serviceWorker.register('/sw.js', { scope: '/' });
    log('Service Worker 已注册：' + reg.scope);
  } catch (err) {
    log('Service Worker 注册失败：' + err.message);
  }
}

function setupInstallPrompt() {
  window.addEventListener('beforeinstallprompt', (event) => {
    event.preventDefault();
    state.deferredInstall = event;
    $('installBar').classList.remove('hidden');
  });

  $('installBtn').addEventListener('click', async () => {
    const prompt = state.deferredInstall;
    if (!prompt) return;
    prompt.prompt();
    try {
      const choice = await prompt.userChoice;
      log('安装选择：' + choice.outcome);
    } catch {}
    state.deferredInstall = null;
    $('installBar').classList.add('hidden');
  });

  window.addEventListener('appinstalled', () => {
    state.deferredInstall = null;
    $('installBar').classList.add('hidden');
    $('installText').textContent = '已安装，可从主屏幕打开。';
    log('已安装到主屏幕');
  });

  const isIOS = /iPad|iPhone|iPod/.test(navigator.userAgent);
  const standalone =
    window.matchMedia('(display-mode: standalone)').matches ||
    window.navigator.standalone === true;
  if (isIOS && !standalone) {
    $('installBar').classList.remove('hidden');
    $('installBtn').classList.add('hidden');
    $('installText').textContent =
      '在 Safari 底部点『分享』按钮，选『添加到主屏幕』，即可全屏运行。';
  }
}

document.addEventListener('visibilitychange', () => {
  if (document.visibilityState !== 'visible') return;
  if (state.ws && state.ws.readyState === WebSocket.OPEN) {
    state.lastMessageAt = performance.now();
    acquireWakeLock();
    resumeAudioContext();
    if (state.speakerOn && (!state.keepAliveAudio || state.keepAliveAudio.paused)) startKeepAlive();
  } else if (resolveToken()) {
    connect();
  }
});

window.addEventListener('online', () => {
  if (!isCurrentSocket(state.ws) && resolveToken()) connect();
});

// ---------- 事件绑定 ----------

$('connectBtn').addEventListener('click', () => connect(true));

$('spkBtn').addEventListener('click', async () => {
  $('spkBtn').disabled = true;
  try {
    if (state.speakerOn) stopSpeaker();
    else await startSpeaker();
  } catch (err) {
    $('spkState').textContent = '启动失败';
    $('spkDot').className = 'feature-dot bad';
    $('hint').textContent = err.message;
  } finally {
    $('spkBtn').disabled = !state.ws || state.ws.readyState !== WebSocket.OPEN;
  }
});

$('micBtn').addEventListener('click', async () => {
  $('micBtn').disabled = true;
  try {
    if (state.micOn) stopMic();
    else await startMic();
  } catch (err) {
    $('micState').textContent = '启动失败';
    $('micDot').className = 'feature-dot bad';
    $('hint').textContent = err.message;
  } finally {
    $('micBtn').disabled = !state.ws || state.ws.readyState !== WebSocket.OPEN;
  }
});

$('mediaBtn').addEventListener('click', () => {
  const ws = state.ws;
  if (!isCurrentSocket(ws)) return;
  $('mediaBtn').disabled = true;
  $('mediaHint').textContent = '正在发送…';
  try {
    ws.send(JSON.stringify({ type: 'media-control', action: 'toggle' }));
  } catch (err) {
    $('mediaHint').textContent = err.message || '指令发送失败';
    ws.close();
  }
  setTimeout(() => {
    $('mediaBtn').disabled = !state.ws || state.ws.readyState !== WebSocket.OPEN;
  }, 500);
});

$('vol').addEventListener('input', (event) => {
  const v = Number(event.target.value);
  $('volVal').textContent = String(v);
  $('volRing').style.background = `conic-gradient(var(--accent) ${v}%, var(--line) ${v}% 100%)`;
  if (state.gain) state.gain.gain.value = v / 100;
});

$('keepAwake').addEventListener('change', (event) => {
  if (state.micOn && !event.target.checked) {
    event.target.checked = true;
    state.keepAwake = true;
    return;
  }
  state.keepAwake = event.target.checked;
  if (state.keepAwake) acquireWakeLock();
  else releaseWakeLock();
});

refreshServerStatus();
setInterval(refreshServerStatus, 3000);

registerServiceWorker();
setupInstallPrompt();

$('volRing').style.background = `conic-gradient(var(--accent) ${$('vol').value}%, var(--line) ${$('vol').value}% 100%)`;

if (resolveToken() && new URLSearchParams(location.search).has('source')) {
  log('从主屏幕启动，自动连接');
  connect();
}
