// Package webui holds the app page that uniq-core serves at "/", plus the
// home-screen app files (manifest, icons). `node build-standalone.js` refreshes them.
package webui

import "embed"

//go:embed index.html
var HTML []byte

// Files: manifest.webmanifest, sw.js (notifications) and assets/icons/*.png
//
//go:embed manifest.webmanifest sw.js assets/icons/*.png
var Files embed.FS
