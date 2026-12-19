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
  config: { sampleRate: 48000, channels: 2, frameFrames: 960, micChannels: 1 },
  pingTimer: null,
  reconnectTimer: null,
  reconnectAttempt: 0,
  meterRaf: null,
  wakeLock: null,
  deferredInstall: null,
  keepAwake: true,
  keepAliveAudio: null,
};

const TOKEN_KEY = 'bridge-token';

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

  ws.onopen = () => {
    if (state.ws !== ws) return;
    state.reconnectAttempt = 0;
    try {
      localStorage.setItem(TOKEN_KEY, token);
    } catch {}
    setConnectionUI('已连接', 'on', '已连接', false);
    startPing();
    acquireWakeLock();
  };

  ws.onmessage = (event) => {
    if (state.ws !== ws) return;
    if (typeof event.data === 'string') {
      let msg;
      try {
        msg = JSON.parse(event.data);
      } catch {
        return;
      }
      if (msg.type === 'config') {
        state.config = msg;
        log('config ' + JSON.stringify(msg));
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
    }
  };

  ws.onclose = async () => {
    if (state.ws !== ws) return;
    stopPing();
    state.ws = null;
    $('spkBtn').disabled = true;
    $('micBtn').disabled = true;
    $('mediaBtn').disabled = true;
    $('mediaHint').textContent = '控制电脑正在播放的音乐或视频';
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
    const res = await fetch('/api/status', {
      headers: { 'X-Bridge-Token': token },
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
    if (state.ws && state.ws.readyState === WebSocket.OPEN) {
      state.ws.send(JSON.stringify({ type: 'ping', t: performance.now() }));
    }
  }, 2000);
}

function stopPing() {
  if (state.pingTimer) {
    clearInterval(state.pingTimer);
    state.pingTimer = null;
  }
}

// ---------- 音频 ----------

async function ensureContext() {
  if (state.ctx) return state.ctx;
  const AudioCtx = window.AudioContext || window.webkitAudioContext;
  const ctx = new AudioCtx({ sampleRate: state.config.sampleRate, latencyHint: 'interactive' });
  await ctx.audioWorklet.addModule('/static/worklet.js');
  state.ctx = ctx;
  return ctx;
}

async function startSpeaker() {
  const ctx = await ensureContext();
  if (ctx.state === 'suspended') await ctx.resume();

  const node = new AudioWorkletNode(ctx, 'speaker-processor', {
    numberOfInputs: 0,
    numberOfOutputs: 1,
    outputChannelCount: [state.config.channels],
    processorOptions: {
      channels: state.config.channels,
      targetMs: 60,
    },
  });
  node.port.onmessage = (event) => {
    const msg = event.data;
    if (msg.type === 'status') {
      state.buffered = msg.buffered;
      state.underruns = msg.underruns;
    }
  };

  const gain = ctx.createGain();
  gain.gain.value = Number($('vol').value) / 100;

  const analyser = ctx.createAnalyser();
  analyser.fftSize = 512;

  node.connect(gain).connect(analyser).connect(ctx.destination);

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

async function startMic() {
  if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
    $('micState').textContent = '浏览器不支持';
    $('micDot').className = 'feature-dot bad';
    return;
  }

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

  const ctx = await ensureContext();
  if (ctx.state === 'suspended') await ctx.resume();

  const source = ctx.createMediaStreamSource(stream);
  const node = new AudioWorkletNode(ctx, 'mic-processor', {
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
    if (msg.type !== 'pcm') return;
    state.sentFrames++;
    if (state.ws && state.ws.readyState === WebSocket.OPEN) {
      const out = new Uint8Array(msg.data.byteLength + 1);
      out[0] = 0x02;
      out.set(new Uint8Array(msg.data.buffer), 1);
      state.ws.send(out.buffer);
    }
  };

  const analyser = ctx.createAnalyser();
  analyser.fftSize = 512;
  source.connect(analyser);
  source.connect(node);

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
  await acquireWakeLock();
  node.port.postMessage({ type: 'enable', value: true });

  $('micBtn').textContent = '停止说话';
  $('micBtn').classList.add('is-active');
  $('micState').textContent = '正在上传';
  $('micDot').className = 'feature-dot on';
  startMeters();
}

function stopMic() {
  if (state.micNode) {
    try {
      state.micNode.port.postMessage({ type: 'enable', value: false });
      state.micNode.disconnect();
    } catch {}
    state.micNode = null;
  }
  if (state.micStream) {
    state.micStream.getTracks().forEach((t) => t.stop());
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
  if (state.ctx) {
    try { state.ctx.close(); } catch {}
    state.ctx = null;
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
  const token = resolveToken();
  if (!token) return;
  try {
    const res = await fetch('/api/status', {
      headers: { 'X-Bridge-Token': token },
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
  }
}

// ---------- 屏幕常亮 ----------

async function acquireWakeLock() {
  if (!state.keepAwake || !('wakeLock' in navigator)) return;
  if (state.wakeLock && !state.wakeLock.released) return;
  try {
    const lock = await navigator.wakeLock.request('screen');
    state.wakeLock = lock;
    lock.addEventListener('release', () => {
      if (state.wakeLock === lock) state.wakeLock = null;
      if (state.keepAwake && state.ws && document.visibilityState === 'visible') {
        setTimeout(acquireWakeLock, 0);
      }
    });
  } catch {}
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
  if (document.visibilityState === 'visible' && state.ws) acquireWakeLock();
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
  if (!state.ws || state.ws.readyState !== WebSocket.OPEN) return;
  $('mediaBtn').disabled = true;
  $('mediaHint').textContent = '正在发送…';
  try {
    state.ws.send(JSON.stringify({ type: 'media-control', action: 'toggle' }));
  } catch (err) {
    $('mediaHint').textContent = err.message || '指令发送失败';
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
