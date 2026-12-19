// 用无头 Edge + CDP 打开页面，验证 Service Worker 能否真正注册。
//
// 不用 --dump-dom + --virtual-time-budget：Service Worker 注册是真实的
// IPC/网络过程，虚拟时间不会等它，DOM 会在注册完成前就被 dump 出来。
// 这里改用 CDP 连上调试端口，等页面自己跑完再取结果。
//
// 用法：node tools/run_swtest.js [https://127.0.0.1:8443/]
const { spawn } = require('child_process');
const fs = require('fs');
const os = require('os');
const path = require('path');

const EDGE = 'C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe';
const TARGET = process.argv[2] || 'https://127.0.0.1:8443/';
const PORT = 9333;
const profile = path.join(os.tmpdir(), 'edge-swtest-' + Date.now());

const child = spawn(
  EDGE,
  [
    '--headless=new',
    '--disable-gpu',
    '--no-first-run',
    '--ignore-certificate-errors',
    `--remote-debugging-port=${PORT}`,
    `--user-data-dir=${profile}`,
    'about:blank',
  ],
  { stdio: ['ignore', 'pipe', 'pipe'] }
);

let stderr = '';
child.stderr.on('data', (d) => (stderr += d.toString()));

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function getWsUrl() {
  for (let i = 0; i < 40; i++) {
    try {
      const res = await fetch(`http://127.0.0.1:${PORT}/json/list`);
      const list = await res.json();
      const page = list.find((t) => t.type === 'page');
      if (page) return page.webSocketDebuggerUrl;
    } catch {}
    await sleep(250);
  }
  throw new Error('连不上 CDP：' + stderr.slice(0, 500));
}

function cdp(ws) {
  let id = 0;
  const pending = new Map();
  ws.addEventListener('message', (event) => {
    const msg = JSON.parse(event.data);
    if (msg.id && pending.has(msg.id)) {
      const { resolve, reject } = pending.get(msg.id);
      pending.delete(msg.id);
      if (msg.error) reject(new Error(msg.error.message));
      else resolve(msg.result);
    }
  });
  return (method, params = {}) =>
    new Promise((resolve, reject) => {
      const mid = ++id;
      pending.set(mid, { resolve, reject });
      ws.send(JSON.stringify({ id: mid, method, params }));
    });
}

async function main() {
  const wsUrl = await getWsUrl();
  const ws = new WebSocket(wsUrl);
  await new Promise((resolve, reject) => {
    ws.addEventListener('open', resolve);
    ws.addEventListener('error', reject);
  });

  const send = cdp(ws);
  await send('Page.enable');
  await send('Runtime.enable');
  await send('Page.navigate', { url: TARGET });

  // 等页面自己跑到 DONE，最多 30 秒
  let text = '';
  for (let i = 0; i < 60; i++) {
    await sleep(500);
    const res = await send('Runtime.evaluate', {
      expression:
        "(async () => { const r = await navigator.serviceWorker.getRegistration('/'); return r ? 'DONE ' + r.scope : 'WAIT'; })()",
      awaitPromise: true,
      returnByValue: true,
    });
    text = res.result.value || '';
    if (text.includes('DONE')) break;
  }

  console.log(text || '(没有输出)');
  ws.close();
  return text.includes('DONE') && !text.includes('ERROR') ? 0 : 1;
}

main()
  .then((code) => {
    child.kill();
    try {
      fs.rmSync(profile, { recursive: true, force: true });
    } catch {}
    process.exit(code);
  })
  .catch((err) => {
    console.error('失败：', err.message);
    child.kill();
    process.exit(1);
  });
