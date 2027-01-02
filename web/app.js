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
  droppedAudio: 0,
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
  keepAwake: false,
  browserNS: false,
  echoCancellation: false,
  recordEnabled: true,
  speakerDeviceId: '',
  micDeviceId: '',
  micDeviceSwitching: false,
  connectPromise: null,
  partyConflict: false,
  swFailed: false,
  keepAliveAudio: null,
  contextPromise: null,
  lastMessageAt: 0,
  statusRefreshing: false,
  wakeLockPromise: null,
  rtcPeer: null,
  rtcTransceiver: null,
  rtcRemoteStream: null,
  rtcRemoteSource: null,
  rtcRemoteAnalyser: null,
  rtcMeterGain: null,
  rtcAudio: null,
  rtcConnected: false,
  rtcMicAttached: false,
  rtcDisabled: false,
  rtcFallbackTimer: null,
  wssSpeakerConnected: false,
  rtcMicGeneration: 0,
  rtcMicPending: false,
  rtcFallbackCount: 0,
  rtcFallbackReason: '',
  rtcStats: null,
  rtcStatsAt: 0,
  rtcStatsPending: false,
  manualDisconnect: false,
  disconnectMessage: '',
  pairingRequired: false,
};

const TOKEN_KEY = 'bridge-token';
const BROWSER_NS_KEY = 'bridge-browser-ns';
const ECHO_CANCEL_KEY = 'bridge-echo-cancellation';
const SPEAKER_DEVICE_KEY = 'bridge-speaker-device';
const MIC_DEVICE_KEY = 'bridge-mic-device';
try {
  state.browserNS = localStorage.getItem(BROWSER_NS_KEY) === '1';
  state.echoCancellation = localStorage.getItem(ECHO_CANCEL_KEY) === '1';
  state.speakerDeviceId = localStorage.getItem(SPEAKER_DEVICE_KEY) || '';
  state.micDeviceId = localStorage.getItem(MIC_DEVICE_KEY) || '';
} catch {}
const WS_PING_INTERVAL_MS = 2000;
const WS_SILENCE_TIMEOUT_MS = 15000;
const MAX_WS_BUFFERED_BYTES = 32 * 1024;
const MAX_OPUS_WS_BUFFERED_BYTES = 3 * 1024;
const STATUS_TIMEOUT_MS = 2500;
const OPUS_HEADER_BYTES = 5;
const WEBRTC_JITTER_TARGET_MS = 20;
const WEBRTC_GATHER_TIMEOUT_MS = 2500;
const WEBRTC_DISCONNECT_GRACE_MS = 4500;
const DEFAULT_HINT = '手机和电脑需在同一局域网；使用麦克风时请保持页面在前台并亮屏。';
const MEDIA_HINT = '向电脑发送播放/暂停键（尽力而为）';

if (window.PhoneBridgeMode) {
  window.PhoneBridgeMode.onClaim((claim) => {
    if (claim.mode === 'party' && (state.ws || state.speakerOn || state.micOn)) {
      disconnect('已切换到 Party 模式，单机音频已停止。');
    }
  });
}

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

function setHint(text) {
  $('hint').textContent = text || DEFAULT_HINT;
}

function setPairingHelp(visible) {
  $('pairHelp').classList.toggle('hidden', !visible);
}

function resetFeatureUI() {
  $('spkBtn').textContent = '开始播放';
  $('spkBtn').classList.remove('is-active');
  $('spkBtn').disabled = false;
  $('spkState').textContent = '待机';
  $('spkDot').className = 'feature-dot';
  $('spkMeter').style.width = '0%';
  $('micBtn').textContent = '开始说话';
  $('micBtn').classList.remove('is-active');
  $('micBtn').disabled = false;
  $('micState').textContent = '待机';
  $('micDot').className = 'feature-dot';
  $('micMeter').style.width = '0%';
  $('mediaHint').textContent = MEDIA_HINT;
  $('mediaBtn').disabled = true;
  updateRecordUI();
  syncEchoUI();
}

function showPairingRequired(title = '尚未配对') {
  state.pairingRequired = true;
  setPairingHelp(true);
  setConnectionUI(title, 'bad', '查看配对方法', false);
  setHint('先在电脑上打开二维码页，用手机扫描完整地址完成配对。');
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
  if ($('headerStateText')) {
    $('headerStateText').textContent = cls === 'on' ? '已连接' : cls === 'warn' ? '连接中' : cls === 'bad' ? '未配对/异常' : '未连接';
  }
  setDot($('connDot'), cls);
  $('connectBtn').disabled = disabled;
  if (buttonText) $('connectBtn').textContent = buttonText;
  // 扬声器和麦克风按钮在未连接时也允许点击：点击会在用户手势内自动连接并启动。
  $('spkBtn').disabled = false;
  $('micBtn').disabled = false;
  $('mediaBtn').disabled = cls !== 'on';
}

function sendJSON(payload) {
  const ws = state.ws;
  if (!isCurrentSocket(ws)) return false;
  try {
    ws.send(JSON.stringify(payload));
    return true;
  } catch (err) {
    log('发送控制消息失败：' + (err.message || err));
    return false;
  }
}

function syncSpeakerControl() {
  sendJSON({ type: 'speaker', enabled: Boolean(state.speakerOn) });
}

function syncMicControl() {
  sendJSON({ type: 'mic', enabled: Boolean(state.micOn) });
}

function syncRecordControl() {
  sendJSON({ type: 'record', enabled: Boolean(state.recordEnabled) });
}

function ensureConnected(timeoutMs = 10000) {
  if (isCurrentSocket(state.ws)) return Promise.resolve(true);
  return Promise.race([
    connect(true),
    new Promise((resolve) => {
      setTimeout(() => resolve(isCurrentSocket(state.ws)), timeoutMs);
    }),
  ]);
}

// ---------- 连接 ----------

function connect(manual = false, options = {}) {
  if (isCurrentSocket(state.ws)) return Promise.resolve(true);
  if (state.connectPromise && !options.force) return state.connectPromise;
  const promise = new Promise((resolve) => {
    openBridgeSocket(manual, Boolean(options.force), resolve);
  });
  state.connectPromise = promise;
  promise.then(() => {
    if (state.connectPromise === promise) state.connectPromise = null;
  });
  return promise;
}

function openBridgeSocket(manual, force, finish) {
  let settled = false;
  const resolveOnce = (value) => {
    if (settled) return;
    settled = true;
    finish(Boolean(value));
  };
  if (manual) state.reconnectAttempt = 0;
  state.manualDisconnect = false;
  state.disconnectMessage = '';
  state.partyConflict = false;
  const token = resolveToken();
  if (!token) {
    showPairingRequired('缺少令牌');
    resolveOnce(false);
    return;
  }
  state.pairingRequired = false;
  setPairingHelp(false);

  cancelReconnect();
  if (state.ws && state.ws.readyState !== WebSocket.CLOSED) {
    try { state.ws.close(); } catch {}
  }
  state.ws = null;

  setConnectionUI('正在连接…', 'warn', '连接中…', true);

  const proto = location.protocol === 'https:' ? 'wss' : 'ws';
  const forceQuery = force ? '&force=1' : '';
  const url = `${proto}://${location.host}/ws?token=${encodeURIComponent(token)}${forceQuery}`;

  let ws;
  try {
    ws = new WebSocket(url);
  } catch (err) {
    setConnectionUI('连接失败', 'bad', '重新连接', false);
    $('hint').textContent = err.message;
    resolveOnce(false);
    return;
  }
  ws.binaryType = 'arraybuffer';
  state.ws = ws;
  state.lastMessageAt = 0;
  state.rtcDisabled = false;
  state.rtcFallbackCount = 0;
  state.rtcFallbackReason = '';
  state.rtcStats = null;
  state.rtcStatsAt = 0;
  state.rtcStatsPending = false;
  resetCodecState();
  let gotConfig = false;

  ws.onopen = () => {
    if (state.ws !== ws) return;
    state.reconnectAttempt = 0;
    state.lastMessageAt = performance.now();
    try {
      localStorage.setItem(TOKEN_KEY, token);
    } catch {}
    setConnectionUI('已连接', 'on', '断开连接', false);
    setHint('已连接电脑。点击开始播放或开始说话即可使用。');
    startPing();
    syncWakeLock();
    syncSpeakerControl();
    syncMicControl();
    if (window.PhoneBridgeMode) window.PhoneBridgeMode.claim('single');
    resolveOnce(true);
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
        if (!gotConfig) {
          gotConfig = true;
          state.recordEnabled = msg.recordDefault !== false;
          updateRecordUI();
        }
        syncSpeakerControl();
        syncMicControl();
        syncRecordControl();
        state.opusSupport = { speaker: false, mic: false };
        sendMicDSPSettings(ws);
        log('config ' + JSON.stringify(msg));
        negotiateInitialCodec(ws, msg).catch((err) => {
          log('Opus 能力协商失败：' + (err.message || err));
        });
        startWebRTC(ws).catch((err) => {
          log('WebRTC 启动失败：' + (err.message || err));
        });
      } else if (msg.type === 'negotiated') {
        applyNegotiatedCodec(ws, msg);
      } else if (msg.type === 'webrtc-answer') {
        applyWebRTCAnswer(ws, msg).catch((err) => {
          fallbackToWSS(ws, true, err.message || String(err));
        });
      } else if (msg.type === 'webrtc-ready') {
        activateWebRTC(ws, msg);
      } else if (msg.type === 'webrtc-fallback') {
        fallbackToWSS(ws, false, msg.reason || 'WebRTC 不可用');
      } else if (msg.type === 'mic-dsp') {
        log('电脑端降噪强度已同步：' + msg.denoiseStrength);
      } else if (msg.type === 'record') {
        state.recordEnabled = Boolean(msg.enabled);
        updateRecordUI();
      } else if (msg.type === 'mode-takeover') {
        state.manualDisconnect = true;
        state.disconnectMessage = msg.message || '已切换到其他音频模式';
      } else if (msg.type === 'pong') {
        if (typeof msg.t === 'number') state.rtt = performance.now() - msg.t;
      } else if (msg.type === 'media-control' && msg.action === 'toggle') {
        if (msg.ok === false && msg.message === '媒体控制执行中') {
          $('mediaHint').textContent = '正在发送…';
        } else {
          $('mediaHint').textContent = msg.ok
            ? '已发送按键；电脑是否响应取决于当前播放器'
            : (msg.message || '指令失败');
        }
      }
      return;
    }

    const buf = event.data;
    if (!buf || buf.byteLength < 2) return;
    const kind = new Uint8Array(buf, 0, 1)[0];
    if (state.rtcConnected && (kind === 0x01 || kind === 0x03)) return;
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

  ws.onclose = async (event) => {
    if (state.ws !== ws) {
      resolveOnce(false);
      return;
    }
    const manual = state.manualDisconnect || event.code === 4000;
    const manualMessage = event.reason || state.disconnectMessage;
    state.manualDisconnect = false;
    state.disconnectMessage = '';
    stopPing();
    state.ws = null;
    state.lastMessageAt = 0;
    closeWebRTC();
    resetCodecState();
    teardownAudio();
    resetFeatureUI();
    syncWakeLock();
    if (manual) {
      state.pairingRequired = false;
      setPairingHelp(false);
      setConnectionUI('未连接', '', '连接电脑', false);
      setHint(manualMessage || '已断开连接。');
      resolveOnce(false);
      return;
    }
    const diagnosis = await diagnoseClose();
    if (state.ws) {
      resolveOnce(false);
      return;
    }
    resolveOnce(false);
    if (diagnosis.fatal) {
      state.pairingRequired = true;
      setPairingHelp(true);
      setConnectionUI(diagnosis.reason, 'bad', '查看配对方法', false);
      setHint(diagnosis.reason);
    } else if (diagnosis.conflict === 'party') {
      state.partyConflict = true;
      setConnectionUI('Party 模式占用中', 'warn', '断开 Party 并连接', false);
      setHint('电脑正在被 Party 多设备播放占用。点击上方按钮可退出 Party 并切回单机。');
    } else {
      state.pairingRequired = false;
      setPairingHelp(false);
      setConnectionUI(diagnosis.reason, 'warn', '重新连接', false);
      setHint(diagnosis.reason === '已有其他手机连接'
        ? '请先断开另一台手机，页面会自动重试。'
        : DEFAULT_HINT);
      scheduleReconnect(diagnosis.reason);
    }
  };

  ws.onerror = () => {
    if (state.ws !== ws) return;
    setConnectionUI('连接出错', 'bad', '重新连接', false);
  };
}

function disconnect(message = '') {
  cancelReconnect();
  stopPing();
  const ws = state.ws;
  state.disconnectMessage = message;
  if (!ws || ws.readyState === WebSocket.CLOSED || ws.readyState === WebSocket.CLOSING) {
    state.ws = null;
    closeWebRTC();
    resetCodecState();
    teardownAudio();
    resetFeatureUI();
    state.manualDisconnect = false;
    setConnectionUI('未连接', '', '连接电脑', false);
    setHint(message);
    return;
  }
  state.manualDisconnect = true;
  try {
    ws.close(1000, 'client-disconnect');
  } catch {
    state.manualDisconnect = false;
    state.ws = null;
    closeWebRTC();
    resetCodecState();
    teardownAudio();
    resetFeatureUI();
    setConnectionUI('未连接', '', '连接电脑', false);
    setHint(message);
  }
}

function cancelReconnect() {
  if (state.reconnectTimer) {
    clearTimeout(state.reconnectTimer);
    state.reconnectTimer = null;
  }
}

function scheduleReconnect(reason = '连接已断开') {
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
  $('connText').textContent = `${reason}，${seconds} 秒后重试`;
  $('headerDot').className = 'header-dot warn';
  if ($('headerStateText')) $('headerStateText').textContent = '重连中';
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
      const party = data.party && typeof data.party === 'object' ? data.party : {};
      if (!data.connected && Number(party.deviceCount || 0) > 0) {
        return { fatal: false, conflict: 'party', reason: 'Party 模式占用中' };
      }
      if (data.connected) {
        return { fatal: false, conflict: 'single', reason: '已有其他手机连接' };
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

function webRTCSupported() {
  return Boolean(
    state.config.webrtc &&
    state.config.webrtc.enabled &&
    typeof window.RTCPeerConnection === 'function'
  );
}

function isWebRTCMediaActive() {
  return Boolean(
    state.rtcConnected &&
    state.rtcPeer &&
    state.rtcRemoteStream
  );
}

function waitForIceGathering(pc) {
  if (pc.iceGatheringState === 'complete') return Promise.resolve();
  return new Promise((resolve) => {
    let settled = false;
    const finish = () => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      pc.removeEventListener('icegatheringstatechange', onState);
      resolve();
    };
    const onState = () => {
      if (pc.iceGatheringState === 'complete') finish();
    };
    const timer = setTimeout(finish, WEBRTC_GATHER_TIMEOUT_MS);
    pc.addEventListener('icegatheringstatechange', onState);
  });
}

function enableWebRTCNack(sdp) {
  const lines = String(sdp).split(/\r?\n/);
  const rtpmapIndex = lines.findIndex((line) => /^a=rtpmap:\d+ opus\/48000\//i.test(line));
  if (rtpmapIndex < 0) return sdp;
  const payloadType = lines[rtpmapIndex].match(/^a=rtpmap:(\d+) /i);
  if (!payloadType) return sdp;
  const feedback = `a=rtcp-fb:${payloadType[1]} nack`;
  if (lines.some((line) => line.toLowerCase() === feedback.toLowerCase())) return sdp;
  lines.splice(rtpmapIndex + 1, 0, feedback);
  return lines.join('\r\n');
}

async function startWebRTC(ws) {
  if (!webRTCSupported() || state.rtcPeer || state.rtcDisabled) return;
  if (!isCurrentSocket(ws)) return;

  let pc;
  try {
    pc = new RTCPeerConnection({ iceServers: [] });
    state.rtcPeer = pc;
    const transceiver = pc.addTransceiver('audio', { direction: 'sendrecv' });
    const capabilities = RTCRtpReceiver.getCapabilities
      ? RTCRtpReceiver.getCapabilities('audio')
      : null;
    const opusCodecs = capabilities
      ? capabilities.codecs.filter((codec) => codec.mimeType.toLowerCase() === 'audio/opus')
      : [];
    if (opusCodecs.length && typeof transceiver.setCodecPreferences === 'function') {
      transceiver.setCodecPreferences(opusCodecs);
    }

    state.rtcTransceiver = transceiver;
    state.rtcConnected = false;
    state.rtcMicAttached = false;

    pc.addEventListener('track', (event) => {
      if (state.rtcPeer !== pc || event.track.kind !== 'audio') return;
      const stream = event.streams && event.streams[0]
        ? event.streams[0]
        : new MediaStream([event.track]);
      state.rtcRemoteStream = stream;
      createWebRTCAudio(stream);
      if ('jitterBufferTarget' in event.receiver) {
        try {
          event.receiver.jitterBufferTarget = WEBRTC_JITTER_TARGET_MS;
        } catch {}
      }
      applyWebRTCSpeakerRoute();
      log('WebRTC 远端音频轨道已就绪');
    });

    pc.addEventListener('connectionstatechange', () => {
      if (state.rtcPeer !== pc) return;
      setWebRTCFallbackTimer(null);
      log('WebRTC 状态：' + pc.connectionState);
      if (pc.connectionState === 'disconnected') {
        setWebRTCFallbackTimer(() => {
          if (state.rtcPeer === pc && pc.connectionState === 'disconnected') {
            fallbackToWSS(ws, true, 'WebRTC 连接中断');
          }
        }, WEBRTC_DISCONNECT_GRACE_MS);
      } else if (pc.connectionState === 'failed') {
        fallbackToWSS(ws, true, 'WebRTC 连接失败');
      }
    });
    pc.addEventListener('icecandidateerror', (event) => {
      log(`WebRTC ICE 候选失败：${event.errorCode || ''} ${event.errorText || ''}`);
    });

    const offer = await pc.createOffer();
    offer.sdp = enableWebRTCNack(offer.sdp);
    await pc.setLocalDescription(offer);
    await waitForIceGathering(pc);
    if (!isCurrentSocket(ws) || state.rtcPeer !== pc || !pc.localDescription) return;
    ws.send(JSON.stringify({ type: 'webrtc-offer', sdp: pc.localDescription.sdp }));
    log('WebRTC offer 已发送');
  } catch (err) {
    if (state.rtcPeer === pc) {
      closeWebRTC();
      state.rtcFallbackCount++;
      state.rtcFallbackReason = err.message || String(err);
    }
    state.rtcDisabled = true;
    throw err;
  }
}

async function applyWebRTCAnswer(ws, msg) {
  const pc = state.rtcPeer;
  if (!isCurrentSocket(ws) || !pc || typeof msg.sdp !== 'string') return;
  await pc.setRemoteDescription({ type: 'answer', sdp: msg.sdp });
}

function activateWebRTC(ws, msg) {
  if (!isCurrentSocket(ws) || !state.rtcPeer) return;
  state.rtcConnected = true;
  state.rtcDisabled = false;
  applyWebRTCSpeakerRoute();
  attachMicToWebRTC(ws).catch((err) => {
    log('WebRTC 麦克风挂接失败，继续使用 WSS：' + (err.message || err));
  });
  log(`WebRTC 已启用，UDP ${msg.udpPortMin || ''}-${msg.udpPortMax || ''}`);
}

function setWebRTCFallbackTimer(callback, delay = 0) {
  if (state.rtcFallbackTimer) {
    clearTimeout(state.rtcFallbackTimer);
    state.rtcFallbackTimer = null;
  }
  if (callback) state.rtcFallbackTimer = setTimeout(callback, delay);
}

function fallbackToWSS(ws, notifyServer, reason) {
  if (!isCurrentSocket(ws) && state.ws !== ws) return;
  if (!state.rtcPeer && !state.rtcConnected) return;
  log('WebRTC 回退到 WSS：' + reason);
  state.rtcFallbackCount++;
  state.rtcFallbackReason = reason || 'WebRTC 不可用';
  closeWebRTC();
  state.rtcDisabled = true;
  if (notifyServer && isCurrentSocket(ws)) {
    try {
      ws.send(JSON.stringify({ type: 'webrtc-fallback' }));
    } catch {}
  }
}

function createWebRTCAudio(stream) {
  if (state.rtcAudio) {
    state.rtcAudio.srcObject = stream;
    return;
  }
  const audio = new Audio();
  audio.autoplay = true;
  audio.playsInline = true;
  audio.muted = true;
  audio.preload = 'auto';
  audio.volume = Math.max(0, Math.min(1, Number($('vol').value) / 100));
  audio.srcObject = stream;
  state.rtcAudio = audio;
  applySpeakerOutputDevice().catch(() => {});
  const playing = audio.play();
  if (playing && playing.catch) {
    playing.catch((err) => {
      log('WebRTC 音频元素启动失败：' + (err.message || err));
    });
  }
}

function applyWebRTCSpeakerRoute() {
  const active = isWebRTCMediaActive();
  const audible = active && state.speakerOn;
  if (state.rtcAudio) {
    state.rtcAudio.muted = !audible;
    state.rtcAudio.volume = Math.max(0, Math.min(1, Number($('vol').value) / 100));
  }
  if (!audible) {
    releaseWebRTCSpeakerRoute();
    return;
  }
  if (state.rtcRemoteSource) return;
  if (!state.speakerNode || !state.gain || !state.ctx) return;
  if (state.wssSpeakerConnected) {
    try {
      state.speakerNode.disconnect(state.gain);
    } catch {}
    state.wssSpeakerConnected = false;
  }
  try {
    const source = state.ctx.createMediaStreamSource(state.rtcRemoteStream);
    const analyser = state.ctx.createAnalyser();
    analyser.fftSize = 512;
    const meterGain = state.ctx.createGain();
    meterGain.gain.value = 0;
    source.connect(analyser);
    analyser.connect(meterGain).connect(state.ctx.destination);
    state.rtcRemoteSource = source;
    state.rtcRemoteAnalyser = analyser;
    state.rtcMeterGain = meterGain;
    state.buffered = 0;
    state.underruns = 0;
    closeSpeakerDecoder();
    const playing = state.rtcAudio && state.rtcAudio.play();
    if (playing && playing.catch) {
      playing.catch((err) => {
        fallbackToWSS(state.ws, true, `WebRTC 播放失败：${err.message || err}`);
      });
    }
  } catch (err) {
    log('连接 WebRTC 播放节点失败：' + (err.message || err));
    releaseWebRTCSpeakerRoute();
  }
}

function releaseWebRTCSpeakerRoute() {
  if (state.rtcAudio && (!state.rtcConnected || !state.speakerOn)) {
    state.rtcAudio.muted = true;
  }
  if (state.rtcRemoteSource) {
    try {
      state.rtcRemoteSource.disconnect();
    } catch {}
    state.rtcRemoteSource = null;
  }
  if (state.rtcRemoteAnalyser) {
    try {
      state.rtcRemoteAnalyser.disconnect();
    } catch {}
    state.rtcRemoteAnalyser = null;
  }
  if (state.rtcMeterGain) {
    try {
      state.rtcMeterGain.disconnect();
    } catch {}
    state.rtcMeterGain = null;
  }
  if (
    state.speakerOn &&
    state.speakerNode &&
    state.gain &&
    !state.wssSpeakerConnected
  ) {
    try {
      state.speakerNode.port.postMessage({ type: 'reset' });
      state.speakerNode.connect(state.gain);
      state.wssSpeakerConnected = true;
    } catch (err) {
      log('恢复 WSS 播放节点失败：' + (err.message || err));
    }
  }
}

function detachMicFromWebRTC() {
  state.rtcMicGeneration++;
  state.rtcMicPending = false;
  state.rtcMicAttached = false;
  const sender = state.rtcTransceiver && state.rtcTransceiver.sender;
  if (!sender || !sender.track) return;
  try {
    const replacing = sender.replaceTrack(null);
    if (replacing && replacing.catch) replacing.catch(() => {});
  } catch {}
}

async function attachMicToWebRTC(ws) {
  const pc = state.rtcPeer;
  const sender = state.rtcTransceiver && state.rtcTransceiver.sender;
  const stream = state.micStream;
  const track = stream && stream.getAudioTracks()[0];
  if (!isCurrentSocket(ws) || !pc || !sender || !track || !state.rtcConnected) {
    return;
  }
  if (state.rtcMicAttached && sender.track === track) return;

  const generation = ++state.rtcMicGeneration;
  state.rtcMicPending = true;
  try {
    await sender.replaceTrack(track);
  } catch (err) {
    state.rtcMicPending = false;
    throw err;
  }
  if (
    generation !== state.rtcMicGeneration ||
    state.rtcPeer !== pc ||
    state.micStream !== stream ||
    !stream.getAudioTracks().includes(track) ||
    !state.rtcConnected
  ) {
    state.rtcMicPending = false;
    try { await sender.replaceTrack(null); } catch {}
    return;
  }
  state.rtcMicPending = false;
  state.rtcMicAttached = true;
  try {
    const parameters = sender.getParameters();
    if (parameters.encodings && parameters.encodings.length) {
      parameters.encodings[0].maxBitrate = opusSettings().micBitrate;
      await sender.setParameters(parameters);
    }
  } catch (err) {
    log('设置 WebRTC 麦克风码率失败，使用浏览器默认值：' + (err.message || err));
  }
  log('WebRTC 麦克风已挂接');
}

function closeWebRTC() {
  setWebRTCFallbackTimer(null);
  const pc = state.rtcPeer;
  state.rtcConnected = false;
  state.rtcDisabled = false;
  detachMicFromWebRTC();
  releaseWebRTCSpeakerRoute();
  if (state.rtcAudio) {
    state.rtcAudio.muted = true;
    try { state.rtcAudio.pause(); } catch {}
    state.rtcAudio.srcObject = null;
    state.rtcAudio = null;
  }
  state.rtcPeer = null;
  state.rtcTransceiver = null;
  state.rtcRemoteStream = null;
  if (!pc) return;
  pc.onconnectionstatechange = null;
  pc.ontrack = null;
  pc.onicecandidateerror = null;
  try {
    pc.close();
  } catch {}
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
  if (state.rtcConnected && (state.rtcMicAttached || state.rtcMicPending)) return;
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
  const seq = takePendingMicSequence(binding, chunk.timestamp);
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

// WebCodecs 可能把微秒时间戳舍入到相邻整数；按精确键查找会静默丢失帧。
// 在帧长四分之一以内选择最接近的待发送序列，并清理长时间未匹配的陈旧项。
function takePendingMicSequence(binding, timestamp) {
  const pending = binding.pendingSequences;
  const exact = pending.get(timestamp);
  if (exact != null) {
    pending.delete(timestamp);
    return exact;
  }

  const tolerance = Math.max(1000, Math.round(opusFrameDurationUs() / 4));
  let matchedTimestamp = null;
  let matchedDelta = Number.POSITIVE_INFINITY;
  for (const [pendingTimestamp] of pending) {
    const delta = Math.abs(pendingTimestamp - timestamp);
    if (delta <= tolerance && delta < matchedDelta) {
      matchedTimestamp = pendingTimestamp;
      matchedDelta = delta;
    }
  }
  if (matchedTimestamp != null) {
    const seq = pending.get(matchedTimestamp);
    pending.delete(matchedTimestamp);
    return seq;
  }

  const maxAge = opusFrameDurationUs() * 100;
  for (const pendingTimestamp of pending.keys()) {
    if (timestamp - pendingTimestamp > maxAge) pending.delete(pendingTimestamp);
  }
  return null;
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
  // 先利用当前点击手势解锁 AudioContext，再等待 WebSocket 连接。
  const ctxPromise = ensureContext().then(async (ctx) => {
    if (ctx.state === 'suspended') await ctx.resume().catch(() => {});
    return ctx;
  });
  if (!isCurrentSocket(state.ws)) {
    $('spkState').textContent = '连接电脑中…';
    const connected = await ensureConnected(10000);
    if (!connected || !isCurrentSocket(state.ws)) {
      ctxPromise.catch(() => {});
      throw new Error('未能连接到电脑，请检查网络或重新配对');
    }
  }
  const ctx = await ctxPromise;
  if (state.ctx !== ctx) return;
  if (ctx.state === 'suspended') await ctx.resume();
  if (!isCurrentSocket(state.ws) || state.ctx !== ctx) return;
  const ws = state.ws;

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
        targetMs: 40,
      },
    });
    node.port.onmessage = (event) => {
      if (state.speakerNode !== node) return;
      const msg = event.data;
      if (msg.type === 'status') {
        state.buffered = msg.buffered;
        state.underruns = msg.underruns;
        state.droppedAudio = msg.dropped || 0;
      }
    };

    gain = ctx.createGain();
    gain.gain.value = Number($('vol').value) / 100;

    analyser = ctx.createAnalyser();
    analyser.fftSize = 512;

    gain.connect(analyser).connect(ctx.destination);
    if (!(state.rtcConnected && state.rtcRemoteStream)) {
      node.connect(gain);
    }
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
  applySpeakerOutputDevice().catch((err) => {
    log('设置播放输出设备失败：' + (err && err.message ? err.message : err));
  });
  syncSpeakerControl();
  syncWakeLock();
  syncEchoUI();
  state.wssSpeakerConnected = !(state.rtcConnected && state.rtcRemoteStream);
  if (isWebRTCMediaActive()) applyWebRTCSpeakerRoute();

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
  if (state.rtcAudio) state.rtcAudio.muted = true;
  if (state.rtcRemoteSource) {
    try { state.rtcRemoteSource.disconnect(); } catch {}
    state.rtcRemoteSource = null;
  }
  if (state.rtcRemoteAnalyser) {
    try { state.rtcRemoteAnalyser.disconnect(); } catch {}
    state.rtcRemoteAnalyser = null;
  }
  if (state.rtcMeterGain) {
    try { state.rtcMeterGain.disconnect(); } catch {}
    state.rtcMeterGain = null;
  }
  state.wssSpeakerConnected = false;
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
  syncSpeakerControl();
  syncWakeLock();
  syncEchoUI();
  if (!state.micOn && isCurrentSocket(state.ws)) setHint('电脑已连接，当前音频待机。');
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

// ---------- 手机端输入/输出设备切换 ----------

function supportsOutputSelection() {
  const mediaEl = typeof HTMLMediaElement !== 'undefined' && typeof HTMLMediaElement.prototype.setSinkId === 'function';
  const AudioCtx = window.AudioContext || window.webkitAudioContext;
  const audioCtx = Boolean(AudioCtx && typeof AudioCtx.prototype.setSinkId === 'function');
  return mediaEl || audioCtx;
}

function sinkTarget(deviceId) {
  return deviceId || 'default';
}

async function applySpeakerOutputDevice(deviceId = state.speakerDeviceId) {
  const targets = [];
  if (state.rtcAudio && typeof state.rtcAudio.setSinkId === 'function') targets.push(state.rtcAudio);
  if (state.ctx && typeof state.ctx.setSinkId === 'function') targets.push(state.ctx);
  if (!targets.length) return { applied: 0 };

  try {
    for (const target of targets) {
      await target.setSinkId(sinkTarget(deviceId));
    }
    return { applied: targets.length };
  } catch (err) {
    // 保存的设备可能已拔出（蓝牙耳机断开等），回退到系统默认输出。
    if (deviceId && err && (err.name === 'OverconstrainedError' || err.name === 'NotFoundError' || err.name === 'NotReadableError')) {
      state.speakerDeviceId = '';
      try { localStorage.removeItem(SPEAKER_DEVICE_KEY); } catch {}
      for (const target of targets) {
        try { await target.setSinkId('default'); } catch {}
      }
      setHint('所选音频输出设备已不可用，已切回系统默认输出。');
      refreshAudioDevices().catch(() => {});
      return { applied: targets.length, fellBack: true };
    }
    // 部分 WebView 只认空字符串作为“默认设备”。
    if (!deviceId) {
      for (const target of targets) {
        try { await target.setSinkId(''); } catch {}
      }
      return { applied: targets.length };
    }
    throw err;
  }
}

function buildMicAudioConstraints(useDeviceId = true) {
  const audio = {
    channelCount: state.config.micChannels,
    echoCancellation: Boolean(state.echoCancellation),
    noiseSuppression: Boolean(state.browserNS),
    autoGainControl: false,
  };
  if (useDeviceId && state.micDeviceId) audio.deviceId = { exact: state.micDeviceId };
  return audio;
}

function fillDeviceSelect(select, devices, preferredId, defaultLabel, kindLabel) {
  const previousValue = select.value;
  select.innerHTML = '';
  const defaultOption = document.createElement('option');
  defaultOption.value = '';
  defaultOption.textContent = defaultLabel;
  select.appendChild(defaultOption);

  let foundPreferred = !preferredId;
  let visibleIndex = 0;
  const seenIds = new Set(['']);
  for (const device of devices) {
    if (!device.deviceId || seenIds.has(device.deviceId)) continue;
    seenIds.add(device.deviceId);
    visibleIndex += 1;
    const option = document.createElement('option');
    option.value = device.deviceId;
    option.textContent = device.label && device.label.trim() ? device.label.trim() : `${kindLabel} ${visibleIndex}`;
    select.appendChild(option);
    if (device.deviceId === preferredId) foundPreferred = true;
  }

  if (preferredId && !foundPreferred) {
    const missingOption = document.createElement('option');
    missingOption.value = preferredId;
    missingOption.textContent = `${kindLabel}（当前未连接，使用默认设备）`;
    select.appendChild(missingOption);
  }

  const targetValue = preferredId || (previousValue && seenIds.has(previousValue) ? previousValue : '');
  select.value = targetValue;
  if (select.value !== targetValue) select.value = '';
}

let audioDevicesRefreshing = null;
async function refreshAudioDevices(options = {}) {
  if (!navigator.mediaDevices || !navigator.mediaDevices.enumerateDevices) {
    $('speakerDevice').disabled = true;
    $('micDevice').disabled = true;
    $('speakerDeviceHint').textContent = '当前浏览器不支持枚举音频设备。';
    $('micDeviceHint').textContent = '当前浏览器不支持枚举音频设备。';
    return { inputs: [], outputs: [] };
  }
  if (audioDevicesRefreshing) return audioDevicesRefreshing;

  audioDevicesRefreshing = (async () => {
    const all = await navigator.mediaDevices.enumerateDevices();
    const inputs = all.filter((d) => d.kind === 'audioinput');
    const outputs = all.filter((d) => d.kind === 'audiooutput');

    fillDeviceSelect($('micDevice'), inputs, state.micDeviceId, '系统默认麦克风', '麦克风');
    fillDeviceSelect($('speakerDevice'), outputs, state.speakerDeviceId, '跟随系统默认', '输出设备');

    const outSupported = supportsOutputSelection();
    $('speakerDevice').disabled = !outSupported;
    $('speakerRefresh').disabled = !outSupported;
    if (!outSupported) {
      $('speakerDeviceHint').textContent = '当前浏览器不支持网页内指定输出设备（部分 iOS 版本受限），请通过系统控制中心或蓝牙设置切换。';
    } else {
      const hasUnnamed = outputs.some((d) => !d.label);
      $('speakerDeviceHint').textContent = hasUnnamed
        ? '可切换扬声器 / 蓝牙耳机 / 有线耳机；首次授权麦克风权限后会显示完整设备名称。'
        : `检测到 ${outputs.length} 个输出设备，切换后立即作用于电脑声音播放。`;
    }

    $('micDeviceHint').textContent = state.micOn
      ? `检测到 ${inputs.length} 个麦克风；正在说话，切换后自动重开采集并上传新麦克风声音。`
      : `检测到 ${inputs.length} 个麦克风；未显示完整名称时，开启一次麦克风权限即可识别。`;

    if (options.userInitiated) {
      setHint(`已刷新音频设备：${outputs.length} 个输出、${inputs.length} 个输入。`);
    }
    return { inputs, outputs };
  })();

  try {
    return await audioDevicesRefreshing;
  } finally {
    audioDevicesRefreshing = null;
  }
}

async function switchSpeakerDevice(deviceId) {
  state.speakerDeviceId = deviceId || '';
  try {
    if (state.speakerDeviceId) localStorage.setItem(SPEAKER_DEVICE_KEY, state.speakerDeviceId);
    else localStorage.removeItem(SPEAKER_DEVICE_KEY);
  } catch {}
  if (!supportsOutputSelection()) {
    setHint('当前浏览器不支持网页内切换播放设备，请用手机系统控制中心或蓝牙设置切换。');
    return;
  }
  try {
    await applySpeakerOutputDevice();
    const label = $('speakerDevice').selectedOptions[0] ? $('speakerDevice').selectedOptions[0].textContent : '';
    if (state.speakerOn) {
      setHint(`播放输出已切换到：${label}`);
    } else {
      setHint(`已记住播放输出设备（${label}），开始播放时生效。`);
    }
  } catch (err) {
    log('切换播放输出失败：' + (err && err.message ? err.message : err));
    setHint('切换播放设备失败，已保持原输出。');
    refreshAudioDevices().catch(() => {});
  }
}

async function switchMicDevice(deviceId) {
  if (state.micDeviceSwitching) return;
  state.micDeviceId = deviceId || '';
  try {
    if (state.micDeviceId) localStorage.setItem(MIC_DEVICE_KEY, state.micDeviceId);
    else localStorage.removeItem(MIC_DEVICE_KEY);
  } catch {}
  if (!state.micOn) {
    setHint(state.micDeviceId ? '已选择麦克风，点击“开始说话”时使用。' : '将使用系统默认麦克风，点击“开始说话”时生效。');
    return;
  }

  state.micDeviceSwitching = true;
  const requestedId = state.micDeviceId;
  $('micDevice').disabled = true;
  $('micBtn').disabled = true;
  $('micState').textContent = '切换设备中…';
  stopMic();
  try {
    await startMic();
    if (state.micOn && (!requestedId || state.micDeviceId === requestedId)) {
      const label = $('micDevice').selectedOptions[0] ? $('micDevice').selectedOptions[0].textContent : '';
      setHint(`已切换麦克风：${label}`);
    }
  } catch (err) {
    log('切换麦克风后重启失败：' + (err && err.message ? err.message : err));
    setHint('切换麦克风失败，请点击“开始说话”重试。');
  } finally {
    state.micDeviceSwitching = false;
    $('micDevice').disabled = false;
    $('micBtn').disabled = false;
  }
}

function sendMicDSPSettings(ws = state.ws) {
  if (!ws || ws.readyState !== WebSocket.OPEN || ws !== state.ws) return;
  try {
    ws.send(JSON.stringify({ type: 'mic-dsp', noiseSuppression: Boolean(state.browserNS) }));
  } catch (err) {
    log('发送手机端降噪设置失败：' + (err.message || err));
  }
}

async function startMic() {
  if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
    $('micState').textContent = '浏览器不支持';
    $('micDot').className = 'feature-dot bad';
    return;
  }

  let stream;
  try {
    stream = await navigator.mediaDevices.getUserMedia({
      audio: buildMicAudioConstraints(true),
    });
  } catch (err) {
    // 记住的麦克风可能已被拔出或被其他应用独占，回退默认麦克风再试一次。
    if (
      state.micDeviceId &&
      err &&
      (err.name === 'OverconstrainedError' || err.name === 'NotFoundError' || err.name === 'NotReadableError' || err.name === 'AbortError')
    ) {
      log('指定麦克风不可用，回退默认麦克风：' + (err.name || err));
      state.micDeviceId = '';
      try { localStorage.removeItem(MIC_DEVICE_KEY); } catch {}
      try {
        stream = await navigator.mediaDevices.getUserMedia({
          audio: buildMicAudioConstraints(false),
        });
        setHint('所选麦克风不可用，已自动改用系统默认麦克风。');
      } catch (fallbackErr) {
        err = fallbackErr;
      }
    }
    if (!stream) {
      $('micState').textContent = '权限被拒绝';
      $('micDot').className = 'feature-dot bad';
      $('hint').textContent = err && err.name === 'NotAllowedError'
        ? `麦克风权限被拒绝：${err.name}`
        : `无法打开麦克风：${(err && (err.name || err.message)) || '未知错误'}`;
      refreshAudioDevices().catch(() => {});
      return;
    }
  }

  const ctxPromise = ensureContext().then(async (ctx) => {
    if (ctx.state === 'suspended') await ctx.resume().catch(() => {});
    return ctx;
  });
  if (!isCurrentSocket(state.ws)) {
    $('micState').textContent = '连接电脑中…';
    const connected = await ensureConnected(10000);
    if (!connected || !isCurrentSocket(state.ws)) {
      ctxPromise.catch(() => {});
      stopMediaStream(stream);
      throw new Error('未能连接到电脑，麦克风未开启');
    }
  }
  const ws = state.ws;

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
  syncMicControl();
  sendMicDSPSettings(ws);
  syncRecordControl();
  attachMicToWebRTC(ws).catch((err) => {
    log('WebRTC 麦克风挂接失败，继续使用 WSS：' + (err.message || err));
  });
  if (!('wakeLock' in navigator)) {
    $('hint').textContent = '当前浏览器不支持屏幕常亮；使用麦克风时请保持页面在前台并手动关闭自动锁屏。';
  }
  syncWakeLock();
  updateRecordUI();
  syncEchoUI();
  node.port.postMessage({ type: 'enable', value: true });

  const activeTrack = stream.getAudioTracks()[0];
  if (activeTrack) {
    activeTrack.addEventListener('ended', () => {
      if (state.micStream !== stream || !state.micOn) return;
      stopMic();
      state.micDeviceId = '';
      try { localStorage.removeItem(MIC_DEVICE_KEY); } catch {}
      refreshAudioDevices().catch(() => {});
      setHint('当前麦克风已断开（如蓝牙耳机关机或拔出），已停止采集并切回默认麦克风选项。');
    });
  }
  refreshAudioDevices().catch(() => {});

  $('micBtn').textContent = '停止说话';
  $('micBtn').classList.add('is-active');
  $('micDot').className = 'feature-dot on';
  startMeters();
}

function stopMic() {
  detachMicFromWebRTC();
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
  syncMicControl();
  syncWakeLock();
  updateRecordUI();
  syncEchoUI();
  if (!state.speakerOn && isCurrentSocket(state.ws)) setHint('电脑已连接，当前音频待机。');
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

async function refreshWebRTCStats() {
  const pc = state.rtcPeer;
  if (!pc || state.rtcStatsPending || !state.rtcConnected) return;
  state.rtcStatsPending = true;
  try {
    const report = await pc.getStats();
    if (state.rtcPeer !== pc) return;
    let selectedPairId = null;
    let recvPackets = 0;
    let sentPackets = 0;
    let packetsLost = 0;
    let nackCount = 0;
    let retransmittedPacketsSent = 0;
    let concealedFrames = 0;
    let jitterDelay = 0;
    let jitterEmitted = 0;
    const candidatePairs = new Map();
    report.forEach((row) => {
      if (row.type === 'transport' && row.selectedCandidatePairId) {
        selectedPairId = row.selectedCandidatePairId;
      } else if (row.type === 'candidate-pair') {
        candidatePairs.set(row.id, row);
      } else if (row.type === 'inbound-rtp' && row.kind === 'audio') {
        recvPackets += row.packetsReceived || 0;
        packetsLost += row.packetsLost || 0;
        jitterDelay += row.jitterBufferDelay || 0;
        jitterEmitted += row.jitterBufferEmittedCount || 0;
        concealedFrames += (row.concealedSamples || 0) / (state.config.frameFrames * state.config.channels);
      } else if (row.type === 'outbound-rtp' && row.kind === 'audio') {
        sentPackets += row.packetsSent || 0;
        nackCount += row.nackCount || 0;
        retransmittedPacketsSent += row.retransmittedPacketsSent || 0;
      }
    });
    const pair = selectedPairId ? candidatePairs.get(selectedPairId) : null;
    state.rtcStats = {
      recvPackets,
      sentPackets,
      packetsLost,
      nackCount,
      retransmittedPacketsSent,
      concealedFrames: Math.round(concealedFrames),
      bufferMs: jitterEmitted > 0 ? (jitterDelay / jitterEmitted) * 1000 : 0,
      rttMs: pair && typeof pair.currentRoundTripTime === 'number'
        ? pair.currentRoundTripTime * 1000
        : null,
    };
    state.rtcStatsAt = performance.now();
  } catch (err) {
    log('读取 WebRTC 统计失败：' + (err.message || err));
  } finally {
    state.rtcStatsPending = false;
  }
}

function startMeters() {
  if (state.meterRaf) return;
  const tick = () => {
    const speakerAnalyser = state.rtcRemoteAnalyser || state.analyser;
    if (speakerAnalyser) $('spkMeter').style.width = meterValue(speakerAnalyser) + '%';
    if (state.micAnalyser) $('micMeter').style.width = meterValue(state.micAnalyser) + '%';

    if (state.rtcConnected) {
      const now = performance.now();
      if (!state.rtcStats || now - state.rtcStatsAt > 1000) refreshWebRTCStats();
      const stats = state.rtcStats;
      const bufferedMs = stats ? Math.round(stats.bufferMs) : 0;
      $('sBuffered').textContent = state.speakerOn ? `${bufferedMs} ms` : '–';
      $('sUnderrun').textContent = state.speakerOn
        ? String(stats ? stats.concealedFrames : 0)
        : '–';
      $('sRecv').textContent = String(stats ? stats.recvPackets : 0);
      $('sSent').textContent = String(stats ? stats.sentPackets : 0);
      $('sRtt').textContent = stats && stats.rttMs != null
        ? `${Math.round(stats.rttMs)} ms`
        : '–';
    } else {
      const ms = Math.round(state.buffered / state.config.sampleRate * 1000);
      $('sBuffered').textContent = state.speakerOn ? ms + ' ms' : '–';
      $('sUnderrun').textContent = state.speakerOn ? String(state.underruns) : '–';
      $('sRecv').textContent = String(state.recvFrames);
      $('sSent').textContent = String(state.sentFrames);
      $('sRtt').textContent = state.rtt == null ? '–' : Math.round(state.rtt) + ' ms';
    }
    if (state.rtcConnected) {
      $('sCodec').textContent = 'WebRTC/Opus';
    } else {
      const speakerCodec = codecLabel(state.codec.speaker);
      const micCodec = codecLabel(state.codec.mic);
      $('sCodec').textContent =
        speakerCodec === micCodec ? speakerCodec : `${speakerCodec}/${micCodec}`;
    }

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
      $('serverDetail').textContent = '配对令牌无效，请重新扫码配对。';
      if (!state.ws) showPairingRequired('令牌无效');
      return;
    }
    const data = await res.json();
    $('sServer').textContent = data.connected
      ? (data.speakerActive || data.micActive ? '音频开启中' : '已连接·待机')
      : '等待连接';
    const sinkText = String(data.micSink || '');
    const hasVirtual = sinkText.includes('虚拟声卡');
    const hasRecord = sinkText.includes('录音文件');
    $('sSink').textContent = hasVirtual && hasRecord
      ? '声卡+录音'
      : (hasVirtual ? '虚拟声卡' : (hasRecord ? '录音文件' : '–'));
    if (data.speakerActive && data.captureError) {
      $('serverDetail').textContent = '电脑端采集出错：' + data.captureError;
    } else if (data.micActive && data.micSinkError) {
      $('serverDetail').textContent = '电脑端麦克风落点：' + data.micSinkError;
    } else {
      $('serverDetail').textContent = (data.micActive ? '当前麦克风落点：' : '麦克风未开启 · 配置落点：') + (data.micSink || '–');
    }
    if (typeof data.recordEnabled === 'boolean' && !state.micOn) {
      state.recordEnabled = data.recordEnabled;
    }
    updateRecordUI(data);
  } catch {
    $('sServer').textContent = '–';
    $('serverDetail').textContent = '状态读取失败';
  } finally {
    state.statusRefreshing = false;
  }
}

// ---------- 屏幕常亮 ----------

function shouldHoldWakeLock() {
  return Boolean(
    isCurrentSocket(state.ws) &&
    (state.keepAwake || state.micOn) &&
    document.visibilityState === 'visible'
  );
}

function syncWakeLock() {
  if (shouldHoldWakeLock()) acquireWakeLock();
  else releaseWakeLock();
}

async function acquireWakeLock() {
  if (!shouldHoldWakeLock() || !('wakeLock' in navigator)) return;
  if (state.wakeLock && !state.wakeLock.released) return;
  if (state.wakeLockPromise) return state.wakeLockPromise;
  const request = (async () => {
    try {
      const lock = await navigator.wakeLock.request('screen');
      if (!shouldHoldWakeLock()) {
        try { await lock.release(); } catch {}
        return;
      }
      state.wakeLock = lock;
      lock.addEventListener('release', () => {
        if (state.wakeLock === lock) state.wakeLock = null;
        if (shouldHoldWakeLock()) setTimeout(syncWakeLock, 0);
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
      title: '音频桥 · 电脑声音',
      artist: '音频桥（锁屏播放/暂停控制电脑）',
      album: '电脑音频桥',
      artwork: [
        { src: '/static/icons/icon-192.png', sizes: '192x192', type: 'image/png' },
        { src: '/static/icons/icon-512.png', sizes: '512x512', type: 'image/png' },
      ],
    });
    navigator.mediaSession.playbackState = 'playing';

    // 锁屏播放/暂停与页面“电脑媒体键”保持一致：控制电脑播放器。
    // 只有 stop 明确表示停止手机端的声音。
    const toggleComputerMedia = () => {
      if (sendMediaToggle()) {
        $('mediaHint').textContent = '已通过锁屏键向电脑发送播放/暂停';
      } else {
        $('mediaHint').textContent = '未连接电脑，无法控制电脑媒体';
      }
    };
    const playPauseHandler = () => {
      if (!isCurrentSocket(state.ws)) {
        if (state.speakerOn) stopSpeaker();
        if ($('mediaHint')) $('mediaHint').textContent = '未连接电脑：已仅停止本机播放；连接电脑后锁屏键可控制电脑播放器。';
        return;
      }
      toggleComputerMedia();
    };
    navigator.mediaSession.setActionHandler('play', playPauseHandler);
    navigator.mediaSession.setActionHandler('pause', playPauseHandler);
    navigator.mediaSession.setActionHandler('stop', () => {
      if (state.speakerOn) stopSpeaker();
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
    state.swFailed = true;
    log('Service Worker 注册失败：' + err.message);
    if (!$('installBar').classList.contains('hidden') || isStandaloneDisplay()) return;
    showManualInstallBar('自签证书下离线缓存/一键安装不可用，但不影响网页使用。可手动添加到主屏幕：' + manualInstallText());
  }
}

function isStandaloneDisplay() {
  return (
    window.matchMedia('(display-mode: standalone)').matches ||
    window.navigator.standalone === true
  );
}

function manualInstallText() {
  if (/iPad|iPhone|iPod/.test(navigator.userAgent)) {
    return '点 Safari 底部“分享”按钮 → 选“添加到主屏幕”。';
  }
  return '点浏览器右上角菜单（⋮）→ 选“添加到主屏幕”或“安装应用”。';
}

function showManualInstallBar(text) {
  if (isStandaloneDisplay()) return;
  if (text) $('installText').textContent = text;
  $('installBtn').textContent = state.deferredInstall ? '安装' : '查看方法';
  $('installBar').classList.remove('hidden');
}

function setupInstallPrompt() {
  window.addEventListener('beforeinstallprompt', (event) => {
    event.preventDefault();
    state.deferredInstall = event;
    showManualInstallBar('下次打开更方便，可从主屏幕一键进入。');
  });

  let manualShown = false;
  $('installBtn').addEventListener('click', async () => {
    const prompt = state.deferredInstall;
    if (!prompt) {
      if (manualShown) {
        $('installBar').classList.add('hidden');
        return;
      }
      manualShown = true;
      $('installText').textContent = manualInstallText() +
        (state.swFailed ? '（当前自签证书下系统可能不提供一键安装）' : '');
      $('installBtn').textContent = '关闭';
      return;
    }
    prompt.prompt();
    try {
      const choice = await prompt.userChoice;
      log('安装选择：' + choice.outcome);
    } catch {}
    state.deferredInstall = null;
    $('installBar').classList.add('hidden');
  });

  $('installClose').addEventListener('click', () => {
    $('installBar').classList.add('hidden');
    try { sessionStorage.setItem('bridge-install-dismissed', '1'); } catch {}
  });

  window.addEventListener('appinstalled', () => {
    state.deferredInstall = null;
    $('installBar').classList.add('hidden');
    $('installText').textContent = '已安装，可从主屏幕打开。';
    log('已安装到主屏幕');
  });

  let dismissed = false;
  try { dismissed = sessionStorage.getItem('bridge-install-dismissed') === '1'; } catch {}
  if (!dismissed && !isStandaloneDisplay()) {
    setTimeout(() => {
      if (!state.deferredInstall) {
        showManualInstallBar('想下次一键打开？' + manualInstallText());
      }
    }, 5000);
  }
}

function sendMediaToggle() {
  const ws = state.ws;
  if (!isCurrentSocket(ws)) return false;
  return sendJSON({ type: 'media-control', action: 'toggle' });
}

function updateRecordUI(serverData) {
  const checkbox = $('recordToFile');
  if (checkbox) checkbox.checked = Boolean(state.recordEnabled);
  const banner = $('recordBanner');
  if (banner) {
    const show = state.micOn && state.recordEnabled;
    banner.classList.toggle('hidden', !show);
    if (show) {
      const path = serverData && serverData.recording ? serverData.recordFile : '';
      const name = path ? String(path).split(/[\\/]/).pop() : '';
      $('recordBannerText').textContent = name
        ? '● 正在录音到电脑：' + name + '（可在上方关闭）'
        : '● 录音已开启：正在将麦克风声音写入电脑 WAV 文件';
    }
  }
  if (state.micOn) {
    $('micState').textContent = state.recordEnabled ? '正在上传 · 录音中' : '正在上传（不录音）';
  }
}

function syncEchoUI() {
  const checkbox = $('echoCancel');
  if (checkbox) checkbox.checked = Boolean(state.echoCancellation);
  const warning = $('echoWarning');
  if (warning) {
    warning.classList.toggle('hidden', !(state.speakerOn && state.micOn && !state.echoCancellation));
  }
}

async function applyEchoCancellation(enabled) {
  state.echoCancellation = Boolean(enabled);
  try { localStorage.setItem(ECHO_CANCEL_KEY, state.echoCancellation ? '1' : '0'); } catch {}
  syncEchoUI();
  if (!state.micOn) return;
  if (!state.echoCancellation && state.speakerOn) {
    setHint('已关闭回声消除；与扬声器同开时请留意回声，建议佩戴耳机。');
  }
  $('echoCancel').disabled = true;
  $('micBtn').disabled = true;
  stopMic();
  try {
    await startMic();
  } catch (err) {
    log('切换回声消除后重启麦克风失败：' + (err.message || err));
    $('hint').textContent = '切换回声消除失败：' + (err.message || err);
  } finally {
    $('echoCancel').disabled = false;
    $('micBtn').disabled = false;
  }
}

function applyManualPairing() {
  const raw = $('pairInput').value.trim();
  if (!raw) {
    setHint('请先粘贴二维码完整网址或配对令牌。');
    $('pairInput').focus();
    return;
  }
  let token = '';
  let targetUrl = null;
  try {
    const normalized = raw.includes('://') ? raw : (raw.startsWith('/') ? location.origin + raw : '');
    if (normalized) {
      const parsed = new URL(normalized);
      token = parsed.searchParams.get('token') || '';
      if (token && parsed.origin !== location.origin) {
        targetUrl = parsed.toString();
      }
    }
  } catch {}
  if (!token) {
    const match = raw.match(/[?&]token=([^&\s]+)/i);
    if (match) {
      token = decodeURIComponent(match[1]);
    } else if (!/\s/.test(raw) && raw.length >= 1) {
      token = raw;
    }
  }
  if (!token) {
    setHint('未能从输入内容识别配对令牌，请检查完整网址。');
    return;
  }
  try { localStorage.setItem(TOKEN_KEY, token); } catch {}
  state.pairingRequired = false;
  setPairingHelp(false);
  if (targetUrl) {
    location.href = targetUrl;
    return;
  }
  setHint('已保存新令牌，正在连接…');
  connect(true);
}

document.addEventListener('visibilitychange', () => {
  if (document.visibilityState !== 'visible') return;
  if (state.ws && state.ws.readyState === WebSocket.OPEN) {
    state.lastMessageAt = performance.now();
    syncWakeLock();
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

$('connectBtn').addEventListener('click', () => {
  if (state.ws && state.ws.readyState === WebSocket.OPEN) {
    disconnect();
    return;
  }
  if (state.partyConflict) {
    connect(true, { force: true });
    return;
  }
  if (state.pairingRequired) {
    setPairingHelp(true);
    $('pairHelp').scrollIntoView({ behavior: 'smooth', block: 'nearest' });
    $('pairInput').focus();
    return;
  }
  connect(true);
});

$('pairSaveBtn').addEventListener('click', applyManualPairing);
$('pairInput').addEventListener('keydown', (event) => {
  if (event.key === 'Enter') {
    event.preventDefault();
    applyManualPairing();
  }
});

$('spkBtn').addEventListener('click', async () => {
  if (!resolveToken()) {
    showPairingRequired('请先扫码配对');
    $('pairInput').focus();
    return;
  }
  $('spkBtn').disabled = true;
  try {
    if (state.speakerOn) stopSpeaker();
    else await startSpeaker();
  } catch (err) {
    $('spkState').textContent = '启动失败';
    $('spkDot').className = 'feature-dot bad';
    $('hint').textContent = err.message;
  } finally {
    $('spkBtn').disabled = false;
  }
});

$('micBtn').addEventListener('click', async () => {
  if (!resolveToken()) {
    showPairingRequired('请先扫码配对');
    $('pairInput').focus();
    return;
  }
  $('micBtn').disabled = true;
  try {
    if (state.micOn) stopMic();
    else await startMic();
  } catch (err) {
    $('micState').textContent = '启动失败';
    $('micDot').className = 'feature-dot bad';
    $('hint').textContent = err.message;
  } finally {
    $('micBtn').disabled = false;
  }
});

$('mediaBtn').addEventListener('click', () => {
  if (!isCurrentSocket(state.ws)) return;
  $('mediaBtn').disabled = true;
  $('mediaHint').textContent = '正在发送…';
  try {
    if (!sendMediaToggle()) return;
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
  if (state.rtcAudio) state.rtcAudio.volume = v / 100;
});

$('browserNS').checked = Boolean(state.browserNS);
$('browserNS').addEventListener('change', async (event) => {
  state.browserNS = event.target.checked;
  try { localStorage.setItem(BROWSER_NS_KEY, state.browserNS ? '1' : '0'); } catch {}
  const ws = state.ws;
  if (!state.micOn) {
    sendMicDSPSettings(ws);
    return;
  }
  // 采集约束变化需要重建音轨，短暂重启麦克风以应用新设置。
  event.target.disabled = true;
  $('micBtn').disabled = true;
  stopMic();
  try {
    await startMic();
  } catch (err) {
    log('切换手机端降噪后重启麦克风失败：' + (err.message || err));
    $('hint').textContent = '切换手机端降噪失败：' + (err.message || err);
  } finally {
    event.target.disabled = false;
    $('micBtn').disabled = false;
  }
});

$('keepAwake').addEventListener('change', (event) => {
  state.keepAwake = event.target.checked;
  if (state.micOn && !state.keepAwake) {
    setHint('使用麦克风期间仍会保持屏幕常亮；停止说话后按此开关释放。');
  }
  syncWakeLock();
});

$('recordToFile').addEventListener('change', (event) => {
  state.recordEnabled = event.target.checked;
  syncRecordControl();
  updateRecordUI();
});

$('echoCancel').addEventListener('change', (event) => {
  applyEchoCancellation(event.target.checked).catch((err) => {
    log('应用回声消除设置失败：' + (err.message || err));
  });
});

$('enableEchoBtn').addEventListener('click', () => {
  applyEchoCancellation(true).catch((err) => {
    log('一键开启回声消除失败：' + (err.message || err));
  });
});

$('speakerDevice').addEventListener('change', (event) => {
  switchSpeakerDevice(event.target.value).catch((err) => {
    log('切换输出设备异常：' + (err && err.message ? err.message : err));
  });
});

$('micDevice').addEventListener('change', (event) => {
  switchMicDevice(event.target.value).catch((err) => {
    log('切换麦克风异常：' + (err && err.message ? err.message : err));
  });
});

$('speakerRefresh').addEventListener('click', () => {
  refreshAudioDevices({ userInitiated: true }).catch((err) => {
    log('刷新音频设备失败：' + (err && err.message ? err.message : err));
  });
});
$('micRefresh').addEventListener('click', () => {
  refreshAudioDevices({ userInitiated: true }).catch((err) => {
    log('刷新音频设备失败：' + (err && err.message ? err.message : err));
  });
});

if (navigator.mediaDevices && typeof navigator.mediaDevices.addEventListener === 'function') {
  navigator.mediaDevices.addEventListener('devicechange', () => {
    refreshAudioDevices().catch(() => {});
  });
}

refreshServerStatus();
setInterval(refreshServerStatus, 3000);

registerServiceWorker();
setupInstallPrompt();

$('volRing').style.background = `conic-gradient(var(--accent) ${$('vol').value}%, var(--line) ${$('vol').value}% 100%)`;

const partyToken = resolveToken();
if (partyToken) {
  $('partyLink').href = `/party?token=${encodeURIComponent(partyToken)}`;
}

const initialToken = resolveToken();
if (initialToken) {
  // 已配对设备无论从主屏幕、书签还是普通刷新进入，都自动建立信令连接。
  // 连接本身不启动电脑采集或录音，由用户点击播放/麦克风按需开启。
  setConnectionUI('已配对，正在自动连接…', 'warn', '连接中…', true);
  setHint('已保存配对信息，正在自动连接电脑…');
  connect();
} else {
  showPairingRequired();
}
updateRecordUI();
syncEchoUI();
refreshAudioDevices().catch((err) => {
  log('初始枚举音频设备失败：' + (err && err.message ? err.message : err));
});
