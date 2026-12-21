// Service Worker：让页面可"添加到主屏幕"并离线打开外壳。
//
// 缓存策略
// --------
// * 静态资源（app.js / worklet.js / 图标）：缓存优先，后台更新。
// * 首页 HTML：网络优先，失败回退缓存，保证改动能及时生效。
// * /api/status、/ws：一律不缓存。状态接口必须拿实时数据，
//   WebSocket 握手更不能被缓存拦截。

const CACHE = 'phone-audio-v10';

const SHELL = [
  '/',
  '/static/app.js',
  '/static/worklet.js',
  '/static/party-sync.js',
  '/static/party.js',
  '/static/party-worklet.js',
  '/static/mode-lock.js',
  '/manifest.json',
  '/static/icons/icon-192.png',
  '/static/icons/icon-512.png',
  '/static/icons/icon-maskable-512.png',
];

// 这些路径永远走网络，不碰缓存
const NEVER_CACHE = ['/api/', '/ws', '/party'];

self.addEventListener('install', (event) => {
  event.waitUntil(
    caches
      .open(CACHE)
      .then((cache) => cache.addAll(SHELL))
      .then(() => self.skipWaiting())
  );
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) =>
        Promise.all(keys.filter((k) => k !== CACHE).map((k) => caches.delete(k)))
      )
      .then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', (event) => {
  const { request } = event;

  // 只处理 GET，其余（WebSocket 升级等）直接放行
  if (request.method !== 'GET') return;

  const url = new URL(request.url);

  // 状态接口和 WebSocket 绝不缓存
  if (NEVER_CACHE.some((p) => url.pathname.startsWith(p))) return;

  // 跨域请求不拦截
  if (url.origin !== self.location.origin) return;

  // 首页：网络优先，离线时回退缓存
  if (url.pathname === '/' || request.mode === 'navigate') {
    event.respondWith(
      fetch(request)
        .then((response) => {
          const copy = response.clone();
          caches.open(CACHE).then((cache) => cache.put('/', copy));
          return response;
        })
        .catch(() => caches.match('/'))
    );
    return;
  }

  // 静态资源：缓存优先，同时后台刷新
  event.respondWith(
    caches.match(request).then((cached) => {
      const fresh = fetch(request)
        .then((response) => {
          if (response && response.status === 200) {
            const copy = response.clone();
            caches.open(CACHE).then((cache) => cache.put(request, copy));
          }
          return response;
        })
        .catch(() => cached);

      return cached || fresh;
    })
  );
});

// 页面可发消息要求立即更新（改了代码后不用手动清缓存）
self.addEventListener('message', (event) => {
  if (event.data && event.data.type === 'skip-waiting') {
    self.skipWaiting();
  }
});
