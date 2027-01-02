(function initPartyPage() {
  'use strict';

  const TOKEN_KEY = 'bridge-token';
  const DEVICE_KEY = 'phonebridge.party.device';
  const CALIBRATION_KEY_PREFIX = 'phonebridge.party.calibration.';
  const LABEL_KEY = 'phonebridge.party.label';
  const PING_INTERVAL_MS = 2000;
  const MAX_RECONNECT_MS = 5000;
  const sync = window.PartySync;

  const $ = (id) => document.getElementById(id);
  const elements = {
    channel: $('partyChannel'),
    label: $('partyLabel'),
    deviceId: $('partyDeviceId'),
    testTone: $('partyTestTone'),
    calibration: $('partyCalibration'),
    calibrationValue: $('partyCalibrationValue'),
    join: $('partyJoin'),
    connection: $('partyConnection'),
    playing: $('partyPlaying'),
    rtt: $('partyRTT'),
    offset: $('partyOffset'),
    buffer: $('partyBuffer'),
    transport: $('partyTransport'),
    devices: $('partyDevices'),
    message: $('partyMessage'),
    hostControls: $('partyHostControls'),
    pause: $('partyPause'),
    play: $('partyPlay'),
  };

  let socket = null;
  let audioContext = null;
  let playbackNode = null;
  let timeline = null;
  let opusDecoder = null;
  let opusDecoderEpoch = null;
  let preferredCodec = 'pcm';
  let partyState = null;
  let clockEstimate = null;
  let calibrationMs = Number(elements.calibration.value) || 0;
  let joined = false;
  let reconnectTimer = null;
  let reconnectDelay = 500;
  let pingTimer = null;
  let pingBurst = [];
  let hiddenAt = 0;
  let pendingForceJoin = false;
  let wireOpusFrames = 0;
  let wirePCMFrames = 0;
  let decodedOpusFrames = 0;
  let scheduledPCMFrames = 0;
  const clock = new sync.ClockEstimator(18, 30000);

  if (window.PhoneBridgeMode) {
    window.PhoneBridgeMode.onClaim((claim) => {
      if (claim.mode !== 'single' || !joined) return;
      leave();
      setMessage('已切换到单机模式，Party 已退出。');
    });
  }

  function readToken() {
    const fromUrl = new URLSearchParams(location.search).get('token');
    if (fromUrl) return fromUrl;
    try {
      return localStorage.getItem(TOKEN_KEY) || '';
    } catch {
      return '';
    }
  }

  function getDeviceID() {
    const fromUrl = new URLSearchParams(location.search).get('deviceId');
    if (fromUrl) return fromUrl;
    try {
      let value = localStorage.getItem(DEVICE_KEY);
      if (!value) {
        value = typeof crypto.randomUUID === 'function'
          ? `phone-${crypto.randomUUID()}`
          : `phone-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
        localStorage.setItem(DEVICE_KEY, value);
      }
      return value;
    } catch {
      return `phone-${Date.now().toString(36)}`;
    }
  }

  const channelNames = { mono: '单声道', left: '左声道', right: '右声道' };

  function shortId(id) {
    const text = String(id || '');
    if (text.length <= 14) return text;
    return '…' + (text.split('-').pop() || text).slice(0, 8);
  }

  function getLabel() {
    const fromUrl = new URLSearchParams(location.search).get('label');
    if (fromUrl) return fromUrl.slice(0, 32);
    try {
      const saved = localStorage.getItem(LABEL_KEY);
      if (saved) return saved.slice(0, 32);
    } catch {}
    const suffix = elements.deviceId.value.replace(/[^a-zA-Z0-9]/g, '').slice(-4);
    return suffix ? '手机-' + suffix : '手机';
  }

  function saveLabel() {
    const value = elements.label.value.trim().slice(0, 32);
    try { localStorage.setItem(LABEL_KEY, value); } catch {}
  }

  function setControlsDisabled(disabled) {
    elements.channel.disabled = disabled;
    elements.deviceId.disabled = disabled;
    elements.label.disabled = disabled;
  }

  function clampCalibration(value) {
    const numeric = Math.round(Number(value) || 0);
    return Math.max(-100, Math.min(100, numeric));
  }

  function loadCalibration() {
    let value = 0;
    try {
      const stored = localStorage.getItem(
        CALIBRATION_KEY_PREFIX + elements.deviceId.value.trim(),
      );
      if (stored !== null) value = clampCalibration(stored);
    } catch {
      value = 0;
    }
    calibrationMs = value;
    elements.calibration.value = String(value);
    elements.calibrationValue.textContent = `${value} ms`;
  }

  function saveCalibration() {
    try {
      localStorage.setItem(
        CALIBRATION_KEY_PREFIX + elements.deviceId.value.trim(),
        String(calibrationMs),
      );
    } catch {
    }
  }

  function setConnection(text, state) {
    elements.connection.textContent = text;
    elements.connection.dataset.state = state || '';
  }

  function setMessage(text) {
    elements.message.textContent = text;
  }

  function updateFrameDiagnostics() {
    elements.buffer.dataset.wireOpusFrames = String(wireOpusFrames);
    elements.buffer.dataset.wirePcmFrames = String(wirePCMFrames);
    elements.buffer.dataset.decodedOpusFrames = String(decodedOpusFrames);
    elements.buffer.dataset.scheduledPcmFrames = String(scheduledPCMFrames);
  }

  function updateMetrics() {
    elements.rtt.textContent = clockEstimate
      ? `${clockEstimate.rttMs.toFixed(1)} ms`
      : '--';
    elements.offset.textContent = clockEstimate
      ? `${clockEstimate.offsetMs.toFixed(1)} ms`
      : '--';
    elements.playing.textContent = partyState
      ? (partyState.playing ? '同步播放中' : '已暂停')
      : '等待状态';
    const self = currentDeviceInfo();
    elements.transport.textContent = audioContext
      ? `${audioContext.sampleRate} Hz · ${playbackNode ? 'AudioWorklet' : '初始化中'} · ${(self && self.codec ? self.codec : preferredCodec).toUpperCase()}`
      : '--';
  }

  function currentDeviceInfo() {
    if (!partyState || !Array.isArray(partyState.devices)) return null;
    const deviceId = elements.deviceId.value.trim();
    return partyState.devices.find((device) => device.id === deviceId) || null;
  }

  function updateDeviceList() {
    elements.devices.replaceChildren();
    const devices = partyState && Array.isArray(partyState.devices)
      ? partyState.devices
      : [];
    if (devices.length === 0) {
      const empty = document.createElement('div');
      empty.className = 'party-device-empty';
      empty.textContent = '还没有设备加入';
      elements.devices.appendChild(empty);
      return;
    }
    for (const device of devices) {
      const row = document.createElement('div');
      row.className = 'party-device-row';
      const id = document.createElement('span');
      id.className = 'party-device-name';
      const isSelf = device.id === elements.deviceId.value.trim();
      id.textContent = (device.label || shortId(device.id)) + (isSelf ? '（本机）' : '');
      const channel = document.createElement('span');
      channel.className = 'party-channel-badge';
      channel.textContent = `${channelNames[device.channel] || device.channel} · ${String(device.codec || 'pcm').toUpperCase()}`;
      row.append(id, channel);
      elements.devices.appendChild(row);
    }
  }

  function closePartyOpusDecoder() {
    const decoder = opusDecoder;
    opusDecoder = null;
    opusDecoderEpoch = null;
    if (!decoder) return;
    try {
      if (decoder.state !== 'closed') decoder.close();
    } catch {}
  }

  function resetPlayback(epoch, resetDecoder) {
    if (timeline) timeline.reset(epoch);
    if (playbackNode) {
      playbackNode.port.postMessage({ type: 'reset', epoch });
    }
    if (resetDecoder !== false) closePartyOpusDecoder();
  }

  async function ensureAudio() {
    if (audioContext && playbackNode) {
      if (audioContext.state === 'suspended') await audioContext.resume();
      return;
    }
    const AudioContextClass = window.AudioContext || window.webkitAudioContext;
    if (!AudioContextClass) {
      throw new Error('浏览器不支持 Web Audio');
    }
    try {
      audioContext = new AudioContextClass({
        latencyHint: 'interactive',
        sampleRate: 48000,
      });
    } catch {
      audioContext = new AudioContextClass({ latencyHint: 'interactive' });
    }
    const initialResume = audioContext.state === 'suspended'
      ? audioContext.resume().catch(() => {})
      : Promise.resolve();
    await audioContext.audioWorklet.addModule('/static/party-worklet.js');
    playbackNode = new AudioWorkletNode(audioContext, 'party-playback', {
      numberOfInputs: 0,
      numberOfOutputs: 1,
      outputChannelCount: [1],
      channelCount: 1,
      channelCountMode: 'explicit',
      channelInterpretation: 'speakers',
    });
    playbackNode.port.onmessage = (event) => {
      if (event.data && event.data.type === 'metrics') {
        const receivedSeconds = (event.data.receivedFrames || 0) /
          (audioContext ? audioContext.sampleRate : 48000);
        elements.buffer.textContent = partyState
          ? `${event.data.queuedChunks} 帧块 · 已收 ${receivedSeconds.toFixed(1)}s · 迟到 ${event.data.lateFrames}`
          : '--';
      }
    };
    playbackNode.connect(audioContext.destination);
    timeline = new sync.PlaybackTimeline(audioContext.sampleRate);
    await initialResume;
    if (audioContext.state === 'suspended') await audioContext.resume();
    updateMetrics();
  }

  function partyOpusDecoderConfig() {
    return {
      codec: 'opus',
      sampleRate: 48000,
      numberOfChannels: 1,
    };
  }

  async function detectPartyCodec() {
    if (typeof window.AudioDecoder !== 'function' ||
        typeof window.EncodedAudioChunk !== 'function' ||
        typeof window.AudioDecoder.isConfigSupported !== 'function') {
      return 'pcm';
    }
    try {
      const support = await window.AudioDecoder.isConfigSupported(
        partyOpusDecoderConfig(),
      );
      return support && support.supported ? 'opus' : 'pcm';
    } catch {
      return 'pcm';
    }
  }

  function sendJSON(message) {
    if (!socket || socket.readyState !== WebSocket.OPEN) return false;
    socket.send(JSON.stringify(message));
    return true;
  }

  function sendClockPing() {
    sendJSON({ type: 'clock-ping', t0: performance.now() });
  }

  function startClockPings() {
    stopClockPings();
    for (let i = 0; i < 8; i += 1) {
      pingBurst.push(setTimeout(sendClockPing, i * 35));
    }
    pingTimer = setInterval(sendClockPing, PING_INTERVAL_MS);
  }

  function stopClockPings() {
    for (const timer of pingBurst) clearTimeout(timer);
    pingBurst = [];
    if (pingTimer !== null) clearInterval(pingTimer);
    pingTimer = null;
  }

  function handleState(message) {
    const previousEpoch = partyState ? partyState.epoch : null;
    const previousCodec = currentDeviceInfo() ? currentDeviceInfo().codec : null;
    partyState = message;
    const nextCodec = currentDeviceInfo() ? currentDeviceInfo().codec : null;
    if (previousEpoch !== message.epoch || !message.playing) {
      resetPlayback(message.playing ? message.epoch : null);
    } else if (previousCodec === 'opus' && nextCodec !== 'opus') {
      closePartyOpusDecoder();
    }
    updateDeviceList();
    updateMetrics();
  }

  function handleClockPong(message) {
    const t3 = performance.now();
    const sample = sync.computeClockSample(message.t0, message.t1, message.t2, t3);
    if (!sample) return;
    clockEstimate = clock.add(sample, t3);
    updateMetrics();
  }

  function handleAudioFrame(buffer) {
    if (!partyState || !partyState.playing || !clockEstimate ||
        !audioContext || !playbackNode) {
      return;
    }
    const frame = sync.parsePartyAudioFrame(buffer);
    if (!frame || frame.sampleRate !== 48000) return;
    if (frame.epoch !== partyState.epoch) return;
    if (frame.channel !== elements.channel.value) return;
    if (frame.codec === 'pcm') {
      wirePCMFrames += 1;
      schedulePartyPCM(frame, frame.pcm);
    } else if (preferredCodec === 'opus') {
      wireOpusFrames += 1;
      decodePartyOpusFrame(frame);
    }
    updateFrameDiagnostics();
  }

  function schedulePartyPCM(frame, pcm) {
    if (!partyState || !partyState.playing || !clockEstimate ||
        !audioContext || !playbackNode || !pcm || pcm.length === 0) {
      return;
    }
    const serverNowMs = performance.now() + clockEstimate.offsetMs;
    const startFrame = timeline.schedule(
      frame,
      partyState,
      serverNowMs,
      audioContext.currentTime,
      calibrationMs,
    );
    if (startFrame === null) return;
    scheduledPCMFrames += 1;
    updateFrameDiagnostics();
    if (timeline.lastRebased) {
      playbackNode.port.postMessage({
        type: 'reset',
        epoch: frame.epoch,
      });
    }
    elements.buffer.textContent =
      `${Math.max(0, frame.ptsMs + partyState.leadMs - serverNowMs).toFixed(0)} ms 计划缓冲`;
    playbackNode.port.postMessage({
      type: 'frame',
      epoch: frame.epoch,
      seq: frame.seq,
      startFrame,
      pcm,
    }, [pcm.buffer]);
  }

  function ensurePartyOpusDecoder(epoch) {
    if (opusDecoder && opusDecoderEpoch === epoch) return opusDecoder;
    closePartyOpusDecoder();
    let decoder = null;
    try {
      decoder = new AudioDecoder({
        output: (audioData) => handleDecodedPartyAudio(decoder, epoch, audioData),
        error: (error) => handlePartyDecoderFailure(decoder, error),
      });
      decoder.configure(partyOpusDecoderConfig());
      opusDecoder = decoder;
      opusDecoderEpoch = epoch;
      return decoder;
    } catch (error) {
      if (decoder) {
        try {
          if (decoder.state !== 'closed') decoder.close();
        } catch {}
      }
      handlePartyDecoderFailure(decoder, error);
      return null;
    }
  }

  function decodePartyOpusFrame(frame) {
    const decoder = ensurePartyOpusDecoder(frame.epoch);
    if (!decoder) return;
    try {
      decoder.decode(new EncodedAudioChunk({
        type: 'key',
        timestamp: Math.round(frame.ptsMs * 1000),
        duration: 20000,
        data: frame.payload,
      }));
    } catch (error) {
      handlePartyDecoderFailure(decoder, error);
    }
  }

  function handleDecodedPartyAudio(decoder, epoch, audioData) {
    try {
      if (decoder !== opusDecoder || !partyState || partyState.epoch !== epoch) return;
      const frames = audioData.numberOfFrames;
      if (frames <= 0) return;
      const plane = new Float32Array(frames);
      audioData.copyTo(plane, { planeIndex: 0, format: 'f32-planar' });
      const pcm = new Int16Array(frames);
      for (let i = 0; i < frames; i += 1) {
        const value = Math.max(-1, Math.min(1, plane[i]));
        pcm[i] = value < 0 ? value * 0x8000 : value * 0x7fff;
      }
      decodedOpusFrames += 1;
      updateFrameDiagnostics();
      schedulePartyPCM({
        epoch,
        seq: 0,
        ptsMs: Math.round(audioData.timestamp / 1000),
      }, pcm);
    } catch (error) {
      handlePartyDecoderFailure(decoder, error);
    } finally {
      audioData.close();
    }
  }

  function handlePartyDecoderFailure(decoder, error) {
    if (decoder && decoder !== opusDecoder) return;
    preferredCodec = 'pcm';
    closePartyOpusDecoder();
    sendJSON({ type: 'party-codec', codec: 'pcm' });
    setMessage(`Opus 解码失败，已请求 PCM 回退：${error && error.message ? error.message : error}`);
  }

  function handleSocketMessage(event) {
    if (event.data instanceof ArrayBuffer) {
      handleAudioFrame(event.data);
      return;
    }
    if (typeof event.data !== 'string') return;
    let message;
    try {
      message = JSON.parse(event.data);
    } catch {
      return;
    }
    switch (message.type) {
      case 'party-state':
        handleState(message);
        break;
      case 'clock-pong':
        handleClockPong(message);
        break;
      case 'party-control-result':
        setMessage(message.message || (message.ok ? '操作成功' : '操作失败'));
        break;
      case 'party-codec-result':
        preferredCodec = message.codec === 'opus' ? 'opus' : 'pcm';
        updateMetrics();
        break;
      case 'party-error':
        setMessage(message.message || 'Party 连接被拒绝');
        break;
      default:
        break;
    }
  }

  function openSocket(force = false) {
    if (!joined) return;
    const token = readToken();
    if (!token) {
      setConnection('缺少令牌', 'error');
      setMessage('请从带 ?token= 的地址打开一次，或先连接主页面。');
      joined = false;
      elements.join.textContent = '加入 Party';
      return;
    }
    clearTimeout(reconnectTimer);
    reconnectTimer = null;
    const protocol = location.protocol === 'https:' ? 'wss' : 'ws';
    const query = new URLSearchParams({
      token,
      deviceId: elements.deviceId.value.trim(),
      channel: elements.channel.value,
      codec: preferredCodec,
      label: elements.label.value.trim().slice(0, 32),
    });
    if (force) query.set('force', '1');
    clock.clear();
    clockEstimate = null;
    partyState = null;
    wireOpusFrames = 0;
    wirePCMFrames = 0;
    decodedOpusFrames = 0;
    scheduledPCMFrames = 0;
    updateFrameDiagnostics();
    closePartyOpusDecoder();
    if (timeline) timeline.reset(null);
    if (playbackNode) playbackNode.port.postMessage({ type: 'reset', epoch: null });
    setConnection('连接中…', 'connecting');

    const currentSocket = new WebSocket(`${protocol}://${location.host}/party?${query.toString()}`);
    socket = currentSocket;
    currentSocket.binaryType = 'arraybuffer';
    currentSocket.onopen = () => {
      if (socket !== currentSocket) return;
      reconnectDelay = 500;
      setConnection('已连接', 'connected');
      setMessage('正在校准时钟，随后按统一时间线播放。');
      setControlsDisabled(true);
      elements.join.textContent = '退出 Party';
      if (window.PhoneBridgeMode) window.PhoneBridgeMode.claim('party');
      startClockPings();
    };
    currentSocket.onmessage = (event) => {
      if (socket !== currentSocket) return;
      handleSocketMessage(event);
    };
    currentSocket.onerror = () => {
      if (socket !== currentSocket) return;
      setConnection('连接异常', 'error');
    };
    currentSocket.onclose = (event) => {
      if (socket !== currentSocket) return;
      stopClockPings();
      socket = null;
      setControlsDisabled(false);
      if (event.code === 4000) {
        const reason = event.reason || '已退出 Party（可能被切换到单机模式）';
        leave();
        setConnection('已退出', '');
        setMessage(reason);
        return;
      }
      if (!joined) {
        setConnection('已断开', '');
        return;
      }
      setConnection('检查占用中…', 'connecting');
      fetch(`/api/status?token=${encodeURIComponent(readToken())}`, { cache: 'no-store' })
        .then((resp) => (resp.ok ? resp.json() : null))
        .catch(() => null)
        .then((status) => {
          if (socket || !joined) return;
          if (!force && status && status.connected) {
            joined = false;
            pendingForceJoin = true;
            elements.join.textContent = '断开单机并加入 Party';
            setConnection('单机占用中', 'error');
            setMessage('电脑当前处于单机模式。点击“断开单机并加入 Party”可切换过来。');
            return;
          }
          setConnection('重连中…', 'connecting');
          reconnectTimer = setTimeout(() => {
            reconnectTimer = null;
            openSocket(force);
          }, reconnectDelay);
          reconnectDelay = Math.min(MAX_RECONNECT_MS, reconnectDelay * 2);
        });
    };
  }

  async function join() {
    if (joined) {
      leave();
      return;
    }
    const force = pendingForceJoin;
    pendingForceJoin = false;
    const token = readToken();
    if (!token) {
      setMessage('缺少令牌，请使用电脑端生成并带 token 的地址。');
      return;
    }
    try {
      localStorage.setItem(TOKEN_KEY, token);
    } catch {
      // Storage can be disabled in private browsing; URL token still works.
    }
    try {
      await ensureAudio();
      preferredCodec = await detectPartyCodec();
    } catch (error) {
      setMessage(`音频初始化失败：${error.message || error}`);
      return;
    }
    joined = true;
    elements.join.textContent = '退出 Party';
    saveLabel();
    if (window.PhoneBridgeMode) window.PhoneBridgeMode.claim('party');
    openSocket(force);
  }

  function leave() {
    joined = false;
    clearTimeout(reconnectTimer);
    reconnectTimer = null;
    stopClockPings();
    if (socket) {
      const current = socket;
      socket = null;
      current.close(1000, 'leave');
    }
    partyState = null;
    clock.clear();
    clockEstimate = null;
    resetPlayback(null);
    pendingForceJoin = false;
    elements.join.textContent = '加入 Party';
    setControlsDisabled(false);
    setConnection('未连接', '');
    setMessage('已退出。再次点击加入会重新执行时钟校准。');
    updateMetrics();
    updateDeviceList();
  }

  async function playCalibrationTone() {
    try {
      await ensureAudio();
      if (!audioContext) return;
      if (audioContext.state === 'suspended') await audioContext.resume();
      const baseTime = audioContext.currentTime + 0.25 + calibrationMs / 1000;
      for (let i = 0; i < 3; i += 1) {
        const startAt = baseTime + i * 0.45;
        const osc = audioContext.createOscillator();
        const gain = audioContext.createGain();
        osc.type = 'sine';
        osc.frequency.value = 880;
        gain.gain.setValueAtTime(0.0001, startAt);
        gain.gain.exponentialRampToValueAtTime(0.28, startAt + 0.01);
        gain.gain.exponentialRampToValueAtTime(0.0001, startAt + 0.1);
        osc.connect(gain).connect(audioContext.destination);
        osc.start(startAt);
        osc.stop(startAt + 0.12);
      }
      setMessage('已按当前补偿值播放 3 声提示音；多台手机一起点时，可听是否同时响起。');
    } catch (error) {
      setMessage('播放校准音失败：' + (error.message || error));
    }
  }

  elements.deviceId.value = getDeviceID();
  elements.label.value = getLabel();
  const backLink = document.querySelector('.back');
  if (backLink) {
    const token = readToken();
    backLink.href = token ? '/?token=' + encodeURIComponent(token) : '/';
  }
  const urlChannel = new URLSearchParams(location.search).get('channel');
  if (urlChannel === 'left' || urlChannel === 'right' || urlChannel === 'mono') {
    elements.channel.value = urlChannel;
  }
  loadCalibration();
  elements.deviceId.addEventListener('change', () => {
    loadCalibration();
    resetPlayback(
      partyState && partyState.playing ? partyState.epoch : null,
      false,
    );
  });
  elements.label.addEventListener('change', saveLabel);
  elements.calibration.addEventListener('input', () => {
    calibrationMs = clampCalibration(elements.calibration.value);
    elements.calibrationValue.textContent = `${calibrationMs} ms`;
  });
  elements.calibration.addEventListener('change', saveCalibration);
  elements.testTone.addEventListener('click', playCalibrationTone);
  elements.join.addEventListener('click', join);
  elements.pause.addEventListener('click', () => {
    sendJSON({ type: 'party-control', action: 'pause' });
  });
  elements.play.addEventListener('click', () => {
    sendJSON({ type: 'party-control', action: 'play' });
  });
  elements.hostControls.hidden =
    !['localhost', '127.0.0.1', '::1', '[::1]'].includes(location.hostname);

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      hiddenAt = Date.now();
      return;
    }
    if (hiddenAt && Date.now() - hiddenAt > 1000 && audioContext) {
      audioContext.resume().catch(() => {});
      resetPlayback(partyState && partyState.playing ? partyState.epoch : null);
    }
    hiddenAt = 0;
  });
  window.addEventListener('pagehide', leave);
  updateDeviceList();
  updateMetrics();
}());
