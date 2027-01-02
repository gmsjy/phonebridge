package webassets

import "embed"

// Files contains the phone-facing PWA assets bundled into the server binary.
//
//go:embed index.html app.js ui.css worklet.js party.html party.js party-sync.js party-worklet.js mode-lock.js manifest.json sw.js keepalive.wav icons
var Files embed.FS
