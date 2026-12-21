(function initPhoneBridgeModeLock() {
  'use strict';

  const CHANNEL_NAME = 'phonebridge-mode';
  const STORAGE_KEY = 'phonebridge.mode-claim';
  const TAB_ID = `tab-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`;
  const channel = 'BroadcastChannel' in window ? new BroadcastChannel(CHANNEL_NAME) : null;
  const handlers = [];

  function dispatch(payload) {
    if (!payload || payload.type !== 'mode-claim') return;
    if (!payload.mode || !payload.tabId || payload.tabId === TAB_ID) return;
    for (const handler of handlers) {
      try {
        handler(payload);
      } catch {}
    }
  }

  if (channel) {
    channel.addEventListener('message', (event) => dispatch(event.data));
  } else {
    window.addEventListener('storage', (event) => {
      if (event.key !== STORAGE_KEY || !event.newValue) return;
      try {
        dispatch(JSON.parse(event.newValue));
      } catch {}
    });
  }

  window.PhoneBridgeMode = {
    claim(mode) {
      const payload = {
        type: 'mode-claim',
        mode,
        tabId: TAB_ID,
        at: Date.now(),
      };
      if (channel) {
        channel.postMessage(payload);
        return;
      }
      try {
        localStorage.setItem(STORAGE_KEY, JSON.stringify(payload));
      } catch {}
    },

    onClaim(handler) {
      if (typeof handler === 'function') handlers.push(handler);
    },
  };
}());
