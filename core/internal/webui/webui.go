// Package webui holds the app page that uniq-core serves at "/".
// index.html is uniq-standalone.html; `node build-standalone.js` refreshes both.
package webui

import _ "embed"

//go:embed index.html
var HTML []byte
