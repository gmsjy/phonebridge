package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"strings"

	qrcode "github.com/skip2/go-qrcode"
)

type setupAddress struct {
	URL         string
	Label       string
	Interface   string
	Description string
	IP          string
	Kind        string
}

type setupQRItem struct {
	URL string
	QR  string
}

func renderSetupPage(url, token string) (string, error) {
	return renderSetupPageWithAddresses([]setupAddress{{
		URL:   url,
		Label: "当前地址",
		Kind:  "other",
	}}, token)
}

func renderSetupPageWithAddresses(addresses []setupAddress, token string) (string, error) {
	if len(addresses) == 0 {
		return "", fmt.Errorf("没有可用的连接地址")
	}
	items := make([]setupQRItem, 0, len(addresses))
	ips := make([]string, 0, len(addresses))
	for _, address := range addresses {
		png, err := qrcode.Encode(address.URL, qrcode.High, 320)
		if err != nil {
			return "", err
		}
		items = append(items, setupQRItem{
			URL: address.URL,
			QR:  "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
		})
		ips = append(ips, address.IP)
	}
	first := items[0]
	var list strings.Builder
	for i, address := range addresses {
		className := "address-item"
		if i == 0 {
			className += " active"
		}
		label := address.Label
		if label == "" {
			label = networkKindLabel(address.Kind)
		}
		meta := address.IP
		if address.Interface != "" {
			meta = address.Interface + " · " + meta
		}
		if address.Description != "" {
			meta += " · " + address.Description
		}
		fmt.Fprintf(&list,
			`<button type="button" class="%s" data-qr="%s" data-url="%s"><span class="address-kind">%s</span><span class="address-meta">%s</span></button>`,
			className,
			html.EscapeString(items[i].QR),
			html.EscapeString(items[i].URL),
			html.EscapeString(label),
			html.EscapeString(meta),
		)
	}
	networkJSON, err := json.Marshal(ips)
	if err != nil {
		return "", err
	}
	replacer := strings.NewReplacer(
		"__QR__", html.EscapeString(first.QR),
		"__URL__", html.EscapeString(first.URL),
		"__TOKEN__", html.EscapeString(token),
		"__ADDRESS_LIST__", list.String(),
		"__NETWORK_IPS__", string(networkJSON),
	)
	return replacer.Replace(setupHTML), nil
}

const setupHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="theme-color" content="#07110f">
  <title>音频桥 · 扫码连接</title>
  <link rel="icon" type="image/png" href="/static/icons/favicon.png">
  <style>
    body { margin: 0; min-height: 100vh; padding: 28px 20px 36px; }
    .page-shell { width: min(100%, 1040px); margin: 0 auto; }
    .page-status .dot { background: var(--warn); }
    .page-status.ok { color: var(--accent); border-color: rgba(110, 231, 183, .35); }
    .page-status.ok .dot { background: var(--accent); box-shadow: 0 0 10px rgba(110, 231, 183, .7); }
    .page-status.warn { color: #fde68a; }
    .page-status.warn .dot { background: var(--warn); }
    .page-status.bad { color: #fecdd3; border-color: rgba(251, 113, 133, .35); }
    .page-status.bad .dot { background: var(--bad); }
    .layout { display: grid; grid-template-columns: minmax(280px, .88fr) minmax(340px, 1.12fr); gap: 18px; align-items: start; }
    .card, .connect-col {
      background: var(--surface); border: 1px solid var(--line); border-radius: var(--radius-xl);
      padding: 20px; box-shadow: var(--shadow-card);
    }
    .connect-col { text-align: center; }
    .tabs { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; margin-bottom: 14px; }
    .tab-btn {
      background: var(--surface-soft); color: var(--dim); border: 1px solid var(--line-strong);
      border-radius: var(--radius-sm); padding: 10px 8px; font-size: 13px; font-weight: 650;
    }
    .tab-btn.active { color: var(--accent-ink); background: linear-gradient(135deg, var(--accent), var(--accent-2)); border-color: transparent; font-weight: 700; }
    .party-opts { margin: 0 0 12px; text-align: left; }
    .party-opts[hidden] { display: none; }
    .party-opts label { display: block; color: var(--dim); font-size: 12px; margin-bottom: 6px; }
    select { width: 100%; padding: 10px 12px; font-size: 14px; }
    .qr { display: inline-block; padding: 12px; background: #fff; border-radius: var(--radius-md); }
    .qr img { display: block; width: min(56vw, 224px); height: auto; }
    .url {
      margin: 14px 0 10px; padding: 10px 12px; background: var(--surface-soft); border: 1px solid var(--line);
      border-radius: var(--radius-sm); text-align: left; font-size: 12px; word-break: break-all; user-select: all;
    }
    .address-list { display: grid; gap: 8px; margin-top: 12px; text-align: left; max-height: 230px; overflow: auto; }
    .address-item {
      background: var(--surface-soft); border-color: var(--line-strong); color: var(--text);
      padding: 10px 12px; font-size: 13px; font-weight: 400; text-align: left;
    }
    .address-item.active { background: rgba(110, 231, 183, .12); border-color: rgba(110, 231, 183, .6); }
    .address-kind { display: block; font-weight: 650; color: var(--text); }
    .address-meta { display: block; margin-top: 2px; color: var(--muted); font-size: 11px; word-break: break-all; }
    button, .link-btn {
      display: inline-block; width: 100%; padding: 11px 14px; border: 1px solid transparent;
      border-radius: var(--radius-md); background: linear-gradient(135deg, var(--accent), var(--accent-2));
      color: var(--accent-ink); font-size: 14px; font-weight: 700; cursor: pointer; text-align: center; text-decoration: none;
    }
    button:disabled { opacity: .45; cursor: not-allowed; }
    .btn-secondary { background: var(--surface-soft); color: var(--text); border-color: var(--line-strong); font-weight: 650; }
    .btn-row { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; margin-top: 10px; }
    .link-btn { margin-top: 8px; font-size: 13px; }
    .network-notice {
      margin-top: 12px; padding: 10px 12px; border: 1px solid rgba(251, 191, 36, .35);
      border-radius: var(--radius-sm); background: rgba(251, 191, 36, .08); color: #fde68a; font-size: 12px; text-align: left;
    }
    .network-notice button { width: auto; margin: 6px 0 0; padding: 6px 12px; font-size: 12px; }
    .panel-stack { display: grid; gap: 14px; min-width: 0; }
    .panel-head { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
    .panel-head h2 { margin: 0; font-size: 16px; }
    .refresh { color: var(--muted); font-size: 12px; }
    .card-title { color: var(--dim); font-size: 13px; font-weight: 650; }
    .badge { padding: 4px 10px; border-radius: var(--radius-pill); background: var(--surface-soft); color: var(--dim); font-size: 12px; font-weight: 650; }
    .badge.ok { background: rgba(110, 231, 183, .13); color: var(--accent); }
    .badge.warn { background: rgba(251, 191, 36, .14); color: var(--warn); }
    .card-head { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
    .device-name { margin-top: 8px; font-size: 17px; font-weight: 650; word-break: break-word; }
    .device-meta { margin-top: 2px; color: var(--dim); font-size: 12px; word-break: break-all; }
    .device-row { display: flex; align-items: flex-start; justify-content: space-between; gap: 14px; padding: 10px 0; border-top: 1px solid var(--line); }
    .device-row:first-of-type { margin-top: 8px; }
    .device-row span { flex: none; color: var(--dim); font-size: 13px; }
    .device-row strong { max-width: 68%; color: var(--text); font-size: 13px; font-weight: 600; text-align: right; word-break: break-word; }
    .device-error { margin-top: 10px; padding: 9px 11px; border-radius: var(--radius-sm); background: rgba(251, 113, 133, .11); color: #fecdd3; font-size: 12px; word-break: break-word; }
    .control-label { display: block; margin: 12px 0 6px; color: var(--dim); font-size: 12px; }
    .small-note { color: var(--muted); font-size: 12px; line-height: 1.55; margin-top: 10px; }
    .small-note.warn-text { color: #fcd34d; }
    .action-state { color: var(--accent); font-size: 12px; min-height: 18px; margin-top: 6px; }
    .party-device-list { display: grid; gap: 8px; margin-top: 10px; }
    .party-device-row { display: flex; align-items: center; justify-content: space-between; gap: 10px; padding: 9px 12px; border: 1px solid var(--line); border-radius: var(--radius-sm); background: rgba(10, 25, 21, .65); font-size: 12px; }
    .party-device-id { min-width: 0; font-weight: 600; word-break: break-all; }
    .party-device-meta { flex: none; color: var(--dim); text-align: right; }
    .party-device-meta.party-device-dropped { color: var(--warn); }
    .hint { margin-top: 20px; padding: 16px 20px; border: 1px solid var(--line); background: rgba(15, 31, 27, .6); border-radius: var(--radius-lg); color: var(--muted); font-size: 12px; line-height: 1.65; }
    .hint p { margin: 6px 0; }
    .hint p:first-child { margin-top: 0; }
    .hint p:last-child { margin-bottom: 0; }
    .token { font-family: ui-monospace, Consolas, monospace; color: var(--text); }
    .token-inline { display: inline-flex; align-items: center; gap: 8px; }
    .token-inline button { width: auto; padding: 4px 10px; font-size: 12px; }
    @media (max-width: 780px) {
      body { padding: 16px 12px 24px; }
      .page-head { flex-wrap: wrap; }
      .layout { grid-template-columns: 1fr; }
      .qr img { width: min(64vw, 224px); }
    }
  </style>
  <link rel="stylesheet" href="/static/ui.css">
</head>
<body>
  <main class="page-shell">
    <header class="app-header">
      <div class="brand">
        <img class="brand-logo" src="/static/icons/icon-192.png" alt="音频桥">
        <div class="brand-copy">
          <h1 class="brand-title">音频桥</h1>
          <div class="brand-sub">电脑状态页 · 扫码配对与设备控制</div>
        </div>
      </div>
      <div class="page-status warn" id="overallStatus"><span class="dot"></span><span id="overallText">正在读取状态</span></div>
    </header>
    <div class="layout">
      <section class="connect-col">
        <div class="tabs" role="tablist" aria-label="连接模式">
          <button type="button" class="tab-btn active" id="qrModeSingle">单机音箱 / 麦克风</button>
          <button type="button" class="tab-btn" id="qrModeParty">Party 多设备播放</button>
        </div>
        <div class="party-opts" id="partyChannelWrap" hidden>
          <label for="setupPartyChannel">这台手机接收的声道</label>
          <select id="setupPartyChannel">
            <option value="mono">单声道（左右混合）</option>
            <option value="left">左声道</option>
            <option value="right">右声道</option>
          </select>
        </div>
        <div class="qr"><img id="qrImage" src="__QR__" alt="手机扫码连接二维码"></div>
        <div class="url" id="url">__URL__</div>
        <button id="copyBtn" type="button">复制网址</button>
        <a class="link-btn btn-secondary" id="openPartyHost" href="/party">打开电脑 Party 控制页</a>
        <div class="address-list" id="addressList">__ADDRESS_LIST__</div>
        <div class="network-notice" id="networkNotice" hidden>
          检测到网络地址变化，请刷新页面更新二维码。
          <button type="button" class="btn-secondary" id="reloadBtn">刷新地址</button>
        </div>
      </section>
      <section class="panel-stack" aria-live="polite">
        <div class="card">
          <div class="panel-head"><h2>设备状态</h2><div class="refresh" id="refreshState">正在读取…</div></div>
          <div class="card-head" style="margin-top:12px"><span class="card-title">连接设备（单机）</span><span class="badge" id="connectionBadge">等待状态</span></div>
          <div class="device-name" id="clientName">正在读取…</div>
          <div class="device-meta" id="clientAddress">—</div>
        </div>

        <div class="card">
          <div class="card-head"><span class="card-title">正在使用</span><span class="badge" id="audioBadge">未使用</span></div>
          <div class="device-row"><span>电脑声音下行</span><strong id="captureDevice">未开启</strong></div>
          <div class="device-row"><span>手机麦克风上行</span><strong id="micSink">未开启</strong></div>
          <div class="device-row"><span>录音状态</span><strong id="recordState">—</strong></div>
          <div class="device-row"><span>麦克风接入</span><strong id="virtualSpeaker">—</strong></div>
          <div class="device-error" id="deviceError" hidden></div>

          <label class="control-label" for="speakerSelect">电脑采集声源（回环设备）</label>
          <select id="speakerSelect"><option value="">系统默认输出</option></select>

          <label class="control-label" style="margin-top:12px; display:flex; align-items:center; gap:8px; color:var(--text); font-size:13px; font-weight:650;">
            <input type="checkbox" id="localMuteToggle" style="width:auto; accent-color:#34d399;">
            下行时静音本机播放设备（含当前采集扬声器）
          </label>
          <div class="small-note" id="localMuteNote">开启后，手机播放电脑声音期间自动静音本机全部播放设备，电脑不外放、手机正常出声；停止播放后恢复。</div>

          <label class="control-label" for="micSinkSelect" style="margin-top:12px">麦克风接入设备（手机声音落到这里）</label>
          <select id="micSinkSelect"><option value="">未接入播放设备</option></select>
          <div class="small-note">切换后手机麦克风音频立即改道输出到所选设备，WAV 录音不受影响。会议软件请选 <b>CABLE Input</b>，本机音箱实时监听请选扬声器。</div>
          <div class="small-note warn-text" id="micLoopWarn" hidden>注意：当前“麦克风接入设备”与“电脑采集声源”相同，上行和下行同时开启时手机麦克风声音会被回环重新采回手机，形成自回声。会议场景建议接入 CABLE Input。</div>
          <div class="btn-row">
            <button type="button" class="btn-secondary" id="openSoundBtn">打开声音设置</button>
            <button type="button" class="btn-secondary" id="openRecordBtn">打开录音文件夹</button>
          </div>
          <div class="action-state" id="actionState"></div>
          <div class="small-note">
            默认采集“系统默认输出”即可，电脑音乐/视频正常播放（不需要改默认输出到 CABLE Input）。回环采集在扬声器被静音后仍能拿到声音。会议软件请选 <b>CABLE Output</b>（PhoneBridge 写入 <b>CABLE Input</b>）。
          </div>
        </div>

        <div class="card">
          <div class="card-head"><span class="card-title">Party 派对模式</span><span class="badge" id="partyBadge">0 / 4 台</span></div>
          <div class="device-meta" id="partySummary">暂无设备</div>
          <div class="party-device-list" id="partyDevices"></div>
          <div class="btn-row">
            <button type="button" class="btn-secondary" id="partyPauseBtn">暂停 Party 输出</button>
            <button type="button" class="btn-secondary" id="partyPlayBtn">继续 Party 播放</button>
          </div>
          <div class="small-note">这里只暂停/恢复 Party 播放组的输出，不会暂停电脑上的音乐或视频播放器。</div>
        </div>
      </section>
    </div>
    <div class="hint">
      <p>1. 选择上方模式后用手机相机扫码。已配对手机会自动连上电脑，点一次 <b>开始播放</b> 或 <b>开始说话</b> 即可使用。</p>
      <p>2. 首次证书提示：Android Chrome 点“高级 → 继续前往”；iPhone Safari 点“显示详细信息 → 访问此网站”。</p>
      <p>3. 装到主屏幕：若页面没有“安装”按钮，可用浏览器菜单（Android 右上角 ⋮ / iOS 分享按钮）选“添加到主屏幕”；自签证书下部分浏览器不提供一键安装。</p>
      <p>4. USB 网络共享若打不开页面，请把 Windows 上该网络改为“专用网络”或放行防火墙。</p>
      <p>配对令牌：<span class="token-inline"><span class="token" id="tokenText" data-token="__TOKEN__">••••••••</span><button type="button" class="btn-secondary" id="toggleTokenBtn">显示</button></span></p>
    </div>
  </main>
  <script>
    const tokenNode = document.getElementById('tokenText');
    const token = tokenNode ? tokenNode.dataset.token.trim() : '';
    const $ = (id) => document.getElementById(id);
    let refreshing = false;
    let speakerBusy = false;
    let micSinkBusy = false;
    let currentQr = '__QR__';
    let currentBaseUrl = '__URL__';
    let currentQrMode = 'single';
    let qrObjectUrl = '';
    const initialNetworkIPs = __NETWORK_IPS__;
    const partyChannelNames = { mono: '单声道', left: '左声道', right: '右声道' };

    $('openPartyHost').href = '/party?token=' + encodeURIComponent(token);

    async function apiFetch(path, options = {}) {
      const headers = Object.assign({ 'X-Bridge-Token': token }, options.headers || {});
      if (options.body) headers['Content-Type'] = 'application/json';
      const controller = new AbortController();
      const timer = setTimeout(() => controller.abort(), 4000);
      try {
        return await fetch(path, Object.assign({}, options, { headers, signal: controller.signal, cache: 'no-store' }));
      } finally {
        clearTimeout(timer);
      }
    }

    function setActionState(text) {
      $('actionState').textContent = text || '';
    }

    function setOverall(kind, text) {
      $('overallStatus').className = 'page-status ' + kind;
      $('overallText').textContent = text;
    }

    function setBadge(id, kind, text) {
      const node = $(id);
      node.className = 'badge' + (kind ? ' ' + kind : '');
      node.textContent = text;
    }

    function shortDeviceId(id) {
      const text = String(id || '');
      if (text.length <= 14) return text;
      const tail = text.split('-').pop();
      return '…' + (tail || text).slice(0, 8);
    }

    function renderParty(party) {
      const devices = party && Array.isArray(party.devices) ? party.devices : [];
      const maxDevices = party && Number.isFinite(party.maxDevices) ? party.maxDevices : 4;
      const playing = party && party.playing === true;
      setBadge(
        'partyBadge',
        devices.length === 0 ? '' : (playing ? 'ok' : 'warn'),
        devices.length === 0 ? '0 / ' + maxDevices + ' 台' : '已连接 ' + devices.length + ' / ' + maxDevices + ' 台'
      );
      const list = $('partyDevices');
      list.replaceChildren();
      if (devices.length === 0) {
        $('partySummary').textContent = '暂无设备。切到上方“Party 多设备播放”二维码让手机扫码加入。';
        return;
      }
      $('partySummary').textContent = playing
        ? '正在同步播放；服务端已接入 ' + devices.length + ' 台设备。'
        : 'Party 输出已暂停；服务端已接入 ' + devices.length + ' 台设备。';
      const sorted = devices.slice().sort((a, b) => String(a.id || '').localeCompare(String(b.id || '')));
      for (const device of sorted) {
        const row = document.createElement('div');
        row.className = 'party-device-row';
        const id = document.createElement('span');
        id.className = 'party-device-id';
        id.textContent = device.label ? (device.label + ' · ' + shortDeviceId(device.id)) : shortDeviceId(device.id);
        const meta = document.createElement('span');
        meta.className = 'party-device-meta';
        const dropped = Number(device.droppedFrames) || 0;
        meta.textContent = (partyChannelNames[device.channel] || String(device.channel || 'mono')) +
          ' · ' + String(device.codec || 'pcm').toUpperCase() +
          (dropped > 0 ? ' · 丢帧 ' + dropped : '');
        if (dropped > 0) meta.classList.add('party-device-dropped');
        row.appendChild(id);
        row.appendChild(meta);
        list.appendChild(row);
      }
    }

    function computeDisplayUrl() {
      try {
        const u = new URL(currentBaseUrl);
        if (currentQrMode === 'party') {
          u.pathname = '/party';
          u.searchParams.set('channel', $('setupPartyChannel').value);
        } else {
          u.pathname = '/';
          u.searchParams.delete('channel');
        }
        return u.toString();
      } catch {
        return currentBaseUrl;
      }
    }

    async function updateQR() {
      const targetUrl = computeDisplayUrl();
      $('url').textContent = targetUrl;
      if (currentQrMode === 'single') {
        $('qrImage').src = currentQr;
        return;
      }
      try {
        const response = await apiFetch('/setup/qr?text=' + encodeURIComponent(targetUrl));
        if (!response.ok) throw new Error('HTTP ' + response.status);
        const blob = await response.blob();
        const nextObjectUrl = URL.createObjectURL(blob);
        if (qrObjectUrl) URL.revokeObjectURL(qrObjectUrl);
        qrObjectUrl = nextObjectUrl;
        $('qrImage').src = qrObjectUrl;
      } catch (error) {
        setOverall('bad', 'Party 二维码生成失败');
      }
    }

    function setQRMode(mode) {
      currentQrMode = mode === 'party' ? 'party' : 'single';
      $('qrModeSingle').classList.toggle('active', currentQrMode === 'single');
      $('qrModeParty').classList.toggle('active', currentQrMode === 'party');
      $('partyChannelWrap').hidden = currentQrMode !== 'party';
      updateQR();
    }

    $('qrModeSingle').addEventListener('click', () => setQRMode('single'));
    $('qrModeParty').addEventListener('click', () => setQRMode('party'));
    $('setupPartyChannel').addEventListener('change', updateQR);

    $('copyBtn').addEventListener('click', async () => {
      const text = document.getElementById('url').textContent.trim();
      try {
        await navigator.clipboard.writeText(text);
        document.getElementById('copyBtn').textContent = '已复制';
      } catch (e) {
        document.getElementById('copyBtn').textContent = '请手动复制上方网址';
      }
      setTimeout(() => { document.getElementById('copyBtn').textContent = '复制网址'; }, 1600);
    });

    const addressButtons = Array.from(document.querySelectorAll('.address-item'));
    addressButtons.forEach((button) => {
      button.addEventListener('click', () => {
        addressButtons.forEach((item) => item.classList.remove('active'));
        button.classList.add('active');
        currentQr = button.dataset.qr;
        currentBaseUrl = button.dataset.url;
        updateQR();
      });
    });
    $('reloadBtn').addEventListener('click', () => location.reload());
    $('toggleTokenBtn').addEventListener('click', () => {
      const isMasked = tokenNode.textContent !== token;
      tokenNode.textContent = isMasked ? token : '••••••••';
      $('toggleTokenBtn').textContent = isMasked ? '隐藏' : '显示';
    });

    async function loadDevices() {
      try {
        const res = await apiFetch('/api/devices');
        if (!res.ok) return;
        const data = await res.json();
        const names = Array.isArray(data.speakers) ? data.speakers : [];

        const select = $('speakerSelect');
        if (document.activeElement !== select) {
          const current = select.value;
          select.replaceChildren();
          const defaultOpt = document.createElement('option');
          defaultOpt.value = '';
          defaultOpt.textContent = '系统默认输出';
          select.appendChild(defaultOpt);
          const selected = data.selectedSpeaker || current || '';
          const list = names.slice();
          if (selected && !list.includes(selected)) list.push(selected);
          for (const name of list) {
            const opt = document.createElement('option');
            opt.value = name;
            opt.textContent = name;
            select.appendChild(opt);
          }
          select.value = selected;
        }

        const sinkSelect = $('micSinkSelect');
        if (document.activeElement !== sinkSelect) {
          const currentSink = sinkSelect.value;
          sinkSelect.replaceChildren();
          const sinkDefault = document.createElement('option');
          sinkDefault.value = '';
          sinkDefault.textContent = '不接入播放设备（仅录音）';
          sinkSelect.appendChild(sinkDefault);
          const sinkTarget = data.micSinkTarget || currentSink || '';
          const sinkList = names.slice();
          if (sinkTarget && !sinkList.includes(sinkTarget)) sinkList.push(sinkTarget);
          for (const name of sinkList) {
            const opt = document.createElement('option');
            opt.value = name;
            opt.textContent = name;
            sinkSelect.appendChild(opt);
          }
          sinkSelect.value = sinkTarget;
        }
      } catch {}
    }

    $('micSinkSelect').addEventListener('change', async (event) => {
      if (micSinkBusy) return;
      micSinkBusy = true;
      const device = event.target.value;
      setActionState('正在切换麦克风接入设备…');
      try {
        const res = await apiFetch('/api/micsink', { method: 'POST', body: JSON.stringify({ device }) });
        const data = await res.json().catch(() => ({}));
        if (!res.ok || data.ok === false) throw new Error(data.error || ('HTTP ' + res.status));
        setActionState('麦克风接入设备已切换：' + (device || '不接入播放设备'));
        refreshStatus();
      } catch (error) {
        setActionState('切换麦克风接入设备失败：' + error.message);
      } finally {
        micSinkBusy = false;
      }
    });

    $('speakerSelect').addEventListener('change', async (event) => {
      if (speakerBusy) return;
      speakerBusy = true;
      const device = event.target.value;
      setActionState('正在切换采集声源…');
      try {
        const res = await apiFetch('/api/speaker', { method: 'POST', body: JSON.stringify({ device }) });
        if (!res.ok) throw new Error('HTTP ' + res.status);
        setActionState('采集声源已切换：' + (device || '系统默认输出'));
        refreshStatus();
      } catch (error) {
        setActionState('切换采集声源失败：' + error.message);
      } finally {
        speakerBusy = false;
      }
    });

    async function openTarget(target) {
      try {
        const res = await apiFetch('/api/open', { method: 'POST', body: JSON.stringify({ target }) });
        if (!res.ok) throw new Error(await res.text() || ('HTTP ' + res.status));
        setActionState('已打开电脑窗口');
      } catch (error) {
        setActionState('打开失败：' + error.message);
      }
    }
    $('openSoundBtn').addEventListener('click', () => openTarget('sound'));
    $('openRecordBtn').addEventListener('click', () => openTarget('recordings'));

    async function partyControl(action) {
      try {
        const res = await apiFetch('/api/party/control', { method: 'POST', body: JSON.stringify({ action }) });
        const data = await res.json();
        setActionState(data.message || (data.ok ? '操作成功' : '操作失败'));
        refreshStatus();
      } catch (error) {
        setActionState('Party 控制失败：' + error.message);
      }
    }
    $('partyPauseBtn').addEventListener('click', () => partyControl('pause'));
    $('partyPlayBtn').addEventListener('click', () => partyControl('play'));

    function shortFile(path) {
      if (!path) return '';
      const parts = String(path).split(/[\\/]/);
      return parts[parts.length - 1];
    }

    function renderStatus(data) {
      const connected = data.connected === true;
      const speakerActive = data.speakerActive === true;
      const micActive = data.micActive === true;
      const party = data.party && typeof data.party === 'object' ? data.party : {};
      const partyDevices = Array.isArray(party.devices) ? party.devices : [];
      renderParty(party);

      if (connected && partyDevices.length > 0) {
        setOverall('bad', '单机与 Party 同时在线');
      } else if (connected) {
        setOverall('ok', '单机已连接' + (speakerActive || micActive ? ' · 音频开启中' : ''));
      } else if (partyDevices.length > 0) {
        setOverall('ok', 'Party 已连接 ' + partyDevices.length + ' 台');
      } else {
        setOverall('warn', '等待手机连接');
      }

      if (connected) {
        setBadge('connectionBadge', 'ok', '已连接');
        $('clientName').textContent = data.clientDevice || '手机浏览器';
        $('clientAddress').textContent = data.client ? '设备地址 ' + data.client : '设备地址未知';
      } else {
        setBadge('connectionBadge', '', '未连接');
        $('clientName').textContent = '等待手机扫码连接';
        $('clientAddress').textContent = '连接后会显示设备类型和地址';
      }

      if (speakerActive || micActive) {
        setBadge('audioBadge', 'ok', speakerActive && micActive ? '双向开启' : (speakerActive ? '下行开启' : '上行开启'));
      } else {
        setBadge('audioBadge', '', '未使用');
      }
      $('captureDevice').textContent = speakerActive
        ? ((data.captureDevice || '默认输出') + '（播放中）')
        : '未开启';
      $('micSink').textContent = micActive
        ? (data.micSink || '正在启动…')
        : '未开启';
      if (!micActive) {
        $('recordState').textContent = data.recordEnabled ? '录音默认开启（开麦后开始）' : '未开启录音';
      } else if (data.recording) {
        $('recordState').textContent = '正在写入 ' + (shortFile(data.recordFile) || '录音文件');
      } else if (data.recordEnabled) {
        $('recordState').textContent = '准备录音（等待音频帧）';
      } else {
        $('recordState').textContent = '本次未录音（仅落点输出）';
      }

      if (!data.virtualSpeaker) {
        $('virtualSpeaker').textContent = '未检测到';
      } else if (micActive) {
        $('virtualSpeaker').textContent = data.virtualSpeaker;
      } else {
        $('virtualSpeaker').textContent = data.virtualSpeaker + '（待机）';
      }

      const errors = [];
      if (speakerActive && data.captureError) errors.push('电脑声音采集：' + data.captureError);
      if (micActive && data.micSinkError) errors.push('手机麦克风：' + data.micSinkError);
      if (partyDevices.length > 0 && party.captureError) errors.push('Party 采集：' + party.captureError);
      $('deviceError').hidden = errors.length === 0;
      $('deviceError').textContent = errors.join('；');

      $('micLoopWarn').hidden = !data.micLoopWarning;
      renderLocalMute(data, speakerActive);

      const currentIPs = Array.isArray(data.networkIPs) ? data.networkIPs : [];
      if (JSON.stringify(currentIPs) !== JSON.stringify(initialNetworkIPs)) {
        $('networkNotice').hidden = false;
      }
    }

    function renderLocalMute(data, speakerActive) {
      const toggle = $('localMuteToggle');
      const note = $('localMuteNote');
      if (document.activeElement !== toggle && !toggle.dataset.touched) {
        toggle.checked = data.localMute !== false;
      }
      const muted = Array.isArray(data.localMutedDevices) ? data.localMutedDevices : [];
      let text;
      if (data.localMute === false) {
        text = '已关闭。手机播放电脑声音时本机扬声器照常出声（电脑与手机会双重外放）。';
      } else if (speakerActive && muted.length > 0) {
        text = '下行进行中，已静音本机：' + muted.join('、') + '。电脑本机不再外放，手机正常出声；停止播放后自动恢复。';
      } else if (speakerActive) {
        text = '下行进行中，本机播放设备均已静音（含当前采集扬声器）。';
      } else {
        text = '已开启。手机开始播放电脑声音时自动静音本机全部播放设备（含当前采集扬声器），停止后恢复；无需修改系统默认输出。';
      }
      note.classList.remove('warn-text');
      note.textContent = text;
    }

    $('localMuteToggle').addEventListener('change', async (event) => {
      event.target.dataset.touched = '1';
      const enabled = event.target.checked;
      try {
        const res = await apiFetch('/api/localmute', { method: 'POST', body: JSON.stringify({ enabled }) });
        const data = await res.json();
        if (!res.ok || data.ok === false) throw new Error('HTTP ' + res.status);
        setActionState(enabled ? '已开启本机静音（下行时生效）' : '已关闭本机静音');
      } catch (error) {
        setActionState('切换本机静音失败：' + error.message);
        event.target.checked = !enabled;
      } finally {
        event.target.dataset.touched = '';
        refreshStatus();
      }
    });

    async function refreshStatus() {
      if (refreshing) return;
      refreshing = true;
      try {
        const response = await apiFetch('/api/status');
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

    loadDevices();
    refreshStatus();
    setInterval(refreshStatus, 2000);
  </script>
</body>
</html>
`
