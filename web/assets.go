package webassets

import "embed"

// Files contains the phone-facing PWA assets bundled into the server binary.
//
//go:embed index.html app.js worklet.js manifest.json sw.js keepalive.wav icons
var Files embed.FS
