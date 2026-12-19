package main

import (
	"encoding/base64"
	"html"
	"strings"

	qrcode "github.com/skip2/go-qrcode"
)

func renderSetupPage(url, token string) (string, error) {
	png, err := qrcode.Encode(url, qrcode.High, 320)
	if err != nil {
		return "", err
	}
	qrURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	replacer := strings.NewReplacer(
		"__QR__", html.EscapeString(qrURI),
		"__URL__", html.EscapeString(url),
		"__TOKEN__", html.EscapeString(token),
	)
	return replacer.Replace(setupHTML), nil
}

const setupHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>扫码连接手机音响</title>
  <style>
    :root {
      color-scheme: dark;
      --bg: #0b0d12;
      --surface: #151923;
      --surface-2: #1c2230;
      --line: #283044;
      --text: #e8ecf4;
      --muted: #8b94a8;
      --accent: #5b8cff;
      --ok: #4dd58f;
      --warn: #f3b54a;
      --bad: #ff6b72;
    }
    * { box-sizing: border-box; }
    body {
      margin: 0; min-height: 100vh; padding: 24px 0; display: flex; align-items: center; justify-content: center;
      background: radial-gradient(circle at 50% 0, #172131 0, var(--bg) 52%); color: var(--text);
      font: 15px/1.6 -apple-system, "PingFang SC", "Microsoft YaHei", system-ui, sans-serif;
    }
    main {
      width: min(94vw, 900px); padding: 28px; background: rgba(21, 25, 35, .96);
      border: 1px solid var(--line); border-radius: 20px;
      box-shadow: 0 24px 70px rgba(0, 0, 0, .35);
    }
    .page-head {
      display: flex; align-items: flex-start; justify-content: space-between; gap: 18px;
      margin-bottom: 24px;
    }
    h1 { margin: 0 0 4px; font-size: 24px; line-height: 1.3; }
    .sub { color: var(--muted); }
    .page-status {
      flex: none; display: inline-flex; align-items: center; gap: 8px; margin-top: 3px;
      padding: 7px 11px; border: 1px solid var(--line); border-radius: 999px;
      background: var(--surface-2); color: var(--muted); font-size: 13px; white-space: nowrap;
    }
    .dot { width: 8px; height: 8px; border-radius: 50%; background: var(--warn); }
    .page-status.ok .dot { background: var(--ok); box-shadow: 0 0 0 4px rgba(77, 213, 143, .12); }
    .page-status.warn .dot { background: var(--warn); }
    .page-status.bad .dot { background: var(--bad); }
    .layout {
      display: grid; grid-template-columns: minmax(260px, .82fr) minmax(320px, 1.18fr);
      gap: 26px; align-items: start;
    }
    .connect-col { text-align: center; }
    .qr { display: inline-block; padding: 14px; background: #fff; border-radius: 14px; }
    .qr img { display: block; width: min(56vw, 240px); height: auto; }
    .url {
      margin: 16px 0 10px; padding: 11px 12px; background: var(--surface-2); border: 1px solid var(--line);
      border-radius: 10px; text-align: left;
      font-size: 13px; word-break: break-all; user-select: all;
    }
    button {
      width: 100%; padding: 12px; border: 0; border-radius: 10px; background: #5b8cff;
      color: #fff; font-size: 15px; font-weight: 600; cursor: pointer;
    }
    button:hover { background: #6b98ff; }
    .status-panel { min-width: 0; }
    .panel-head {
      display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; margin-bottom: 12px;
    }
    .panel-head h2 { margin: 0; font-size: 18px; }
    .panel-sub { color: var(--muted); font-size: 12px; }
    .refresh { color: var(--muted); font-size: 12px; text-align: right; white-space: nowrap; }
    .device-card {
      margin-top: 12px; padding: 16px; background: var(--surface-2);
      border: 1px solid var(--line); border-radius: 14px;
    }
    .card-head { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
    .card-title { color: var(--muted); font-size: 13px; font-weight: 600; }
    .badge {
      padding: 3px 8px; border-radius: 999px; background: #273045;
      color: var(--muted); font-size: 12px; font-weight: 600;
    }
    .badge.ok { background: rgba(77, 213, 143, .13); color: var(--ok); }
    .badge.warn { background: rgba(243, 181, 74, .13); color: var(--warn); }
    .badge.bad { background: rgba(255, 107, 114, .13); color: var(--bad); }
    .device-name { margin-top: 10px; font-size: 18px; font-weight: 650; word-break: break-word; }
    .device-meta { margin-top: 2px; color: var(--muted); font-size: 13px; word-break: break-all; }
    .device-row {
      display: flex; align-items: flex-start; justify-content: space-between; gap: 16px;
      padding: 11px 0; border-top: 1px solid var(--line);
    }
    .card-head + .device-row { margin-top: 10px; }
    .device-row:last-of-type { padding-bottom: 0; }
    .device-row span { flex: none; color: var(--muted); font-size: 13px; }
    .device-row strong {
      max-width: 64%; color: var(--text); font-size: 13px; font-weight: 600;
      text-align: right; word-break: break-word;
    }
    .device-error {
      margin-top: 12px; padding: 10px 12px; border-radius: 10px;
      background: rgba(255, 107, 114, .1); color: #ffb6ba; font-size: 12px; word-break: break-word;
    }
    .hint {
      margin-top: 24px; padding-top: 18px; border-top: 1px solid var(--line);
      color: var(--muted); font-size: 13px;
    }
    .hint p { margin: 5px 0; }
    .token { font-family: ui-monospace, Consolas, monospace; }
    @media (max-width: 760px) {
      body { align-items: flex-start; }
      main { padding: 22px; }
      .page-head { flex-direction: column; gap: 12px; }
      .layout { grid-template-columns: 1fr; }
      .qr img { width: min(64vw, 240px); }
    }
  </style>
</head>
<body>
  <main>
    <div class="page-head">
      <div>
        <h1>扫码连接手机音响</h1>
        <div class="sub">手机与电脑需在同一个 Wi-Fi / 局域网</div>
      </div>
      <div class="page-status warn" id="overallStatus"><span class="dot"></span><span id="overallText">正在读取设备状态</span></div>
    </div>
    <div class="layout">
      <section class="connect-col">
        <div class="qr"><img src="__QR__" alt="手机扫码连接二维码"></div>
        <div class="url" id="url">__URL__</div>
        <button id="copyBtn">复制网址</button>
      </section>
      <section class="status-panel" aria-live="polite">
        <div class="panel-head">
          <div>
            <h2>设备状态</h2>
            <div class="panel-sub">连接与音频设备每 2 秒自动刷新</div>
          </div>
          <div class="refresh" id="refreshState">正在读取…</div>
        </div>
        <div class="device-card">
          <div class="card-head"><span class="card-title">连接设备</span><span class="badge" id="connectionBadge">等待状态</span></div>
          <div class="device-name" id="clientName">正在读取…</div>
          <div class="device-meta" id="clientAddress">—</div>
        </div>
        <div class="device-card">
          <div class="card-head"><span class="card-title">正在使用设备</span><span class="badge" id="audioBadge">待机</span></div>
          <div class="device-row"><span>电脑声音采集</span><strong id="captureDevice">—</strong></div>
          <div class="device-row"><span>手机麦克风输出</span><strong id="micSink">—</strong></div>
          <div class="device-row"><span>虚拟声卡目标</span><strong id="virtualSpeaker">—</strong></div>
          <div class="device-error" id="deviceError" hidden></div>
        </div>
      </section>
    </div>
    <div class="hint">
      <p>1. 用手机相机或浏览器扫二维码。</p>
      <p>2. 首次打开如提示证书不受信任，点 <b>高级 → 继续前往</b>。</p>
      <p>3. 用完整地址打开一次后，可点页面里的“安装到主屏幕”，以后自动连接。</p>
      <p>4. 本次令牌：<span class="token">__TOKEN__</span></p>
    </div>
  </main>
  <script>
    document.getElementById('copyBtn').addEventListener('click', async () => {
      const text = document.getElementById('url').textContent.trim();
      try {
        await navigator.clipboard.writeText(text);
        document.getElementById('copyBtn').textContent = '已复制';
      } catch (e) {
        document.getElementById('copyBtn').textContent = '请手动复制上方网址';
      }
    });

    const tokenNode = document.querySelector('.token');
    const token = tokenNode ? tokenNode.textContent.trim() : '';
    const $ = (id) => document.getElementById(id);
    let refreshing = false;

    function setOverall(kind, text) {
      $('overallStatus').className = 'page-status ' + kind;
      $('overallText').textContent = text;
    }

    function setBadge(id, kind, text) {
      const node = $(id);
      node.className = 'badge' + (kind ? ' ' + kind : '');
      node.textContent = text;
    }

    function renderStatus(data) {
      const connected = data.connected === true;
      const running = data.audioRunning === true;

      if (connected) {
        setOverall('ok', '手机已连接');
        setBadge('connectionBadge', 'ok', '已连接');
        $('clientName').textContent = data.clientDevice || '手机浏览器';
        $('clientAddress').textContent = data.client ? '设备地址 ' + data.client : '设备地址未知';
      } else {
        setOverall('warn', '等待手机连接');
        setBadge('connectionBadge', '', '未连接');
        $('clientName').textContent = '等待手机扫码连接';
        $('clientAddress').textContent = '连接后会显示设备类型和地址';
      }

      if (!connected) {
        setBadge('audioBadge', '', '未使用');
        $('captureDevice').textContent = '未使用';
        $('micSink').textContent = '未使用';
      } else if (!running) {
        setBadge('audioBadge', 'warn', '启动中');
        $('captureDevice').textContent = '正在启动…';
        $('micSink').textContent = '正在启动…';
      } else {
        setBadge('audioBadge', 'ok', '正在使用');
        $('captureDevice').textContent = data.captureDevice || '默认输出';
        $('micSink').textContent = data.micSink || '仅录音 / 未配置输出';
      }

      if (!data.virtualSpeaker) {
        $('virtualSpeaker').textContent = '未检测到';
      } else if (connected && running) {
        $('virtualSpeaker').textContent = data.virtualSpeaker;
      } else {
        $('virtualSpeaker').textContent = data.virtualSpeaker + '（待机）';
      }

      const errors = [];
      if (data.captureError) errors.push('电脑声音采集：' + data.captureError);
      if (data.micSinkError) errors.push('手机麦克风：' + data.micSinkError);
      $('deviceError').hidden = errors.length === 0;
      $('deviceError').textContent = errors.join('；');
    }

    async function refreshStatus() {
      if (refreshing) return;
      refreshing = true;
      try {
        const response = await fetch('/api/status', {
          headers: { 'X-Bridge-Token': token },
          cache: 'no-store',
        });
        if (!response.ok) throw new Error('HTTP ' + response.status);
        renderStatus(await response.json());
        $('refreshState').textContent = '已更新 ' + new Date().toLocaleTimeString('zh-CN', { hour12: false });
      } catch (error) {
        setOverall('bad', '服务状态不可用');
        $('refreshState').textContent = '刷新失败';
        $('deviceError').hidden = false;
        $('deviceError').textContent = '无法读取设备状态：' + error.message;
      } finally {
        refreshing = false;
      }
    }

    refreshStatus();
    setInterval(refreshStatus, 2000);
  </script>
</body>
</html>
`
