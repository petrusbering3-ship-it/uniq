/*
 * Bundles the Uniq app into one self-contained file: uniq-standalone.html.
 * Inlines css/uniq.css (with the woff2 fonts as base64 data URIs) and every
 * <script src>. The result opens anywhere by double-click, no folders needed.
 *
 * Run from the uniq/ folder:  node build-standalone.js
 */
const fs = require('fs');
const path = require('path');
const DIR = __dirname;
const read = (p) => fs.readFileSync(path.join(DIR, p), 'utf8');

// 1. CSS, with fonts inlined as data URIs
let css = read('css/uniq.css');
css = css.replace(/url\(\.\.\/assets\/fonts\/([^)]+\.woff2)\)/g, (_, file) => {
  const b64 = fs.readFileSync(path.join(DIR, 'assets/fonts', file)).toString('base64');
  return `url(data:font/woff2;base64,${b64})`;
});

// 2. index.html -> swap the <link> and <script src> for inline blocks
let html = read('index.html');
html = html.replace(/<link rel="stylesheet" href="css\/uniq\.css">/, `<style>\n${css}\n</style>`);

// scripts in load order (same as index.html)
const scripts = ['js/hands-data.js', 'js/wallpaper.js', 'js/safety.js', 'js/store.js', 'js/graph3d.js', 'js/core.js', 'js/app.js'];
const scriptBlock = scripts.map((s) => {
  // guard against an accidental </script> inside source closing the tag early
  const code = read(s).replace(/<\/script>/g, '<\\/script>');
  return `<script>\n/* ${s} */\n${code}\n</script>`;
}).join('\n');
html = html.replace(/<script src="js\/hands-data\.js"><\/script>[\s\S]*?<script src="js\/app\.js"><\/script>/, scriptBlock);

// mark it as the standalone build in the title comment
html = html.replace('<title>Uniq</title>', '<title>Uniq</title>\n<!-- single-file build: everything is inlined, open it anywhere -->');

const out = path.join(DIR, 'uniq-standalone.html');
fs.writeFileSync(out, html);
const kb = (fs.statSync(out).size / 1024).toFixed(0);
console.log('Wrote uniq-standalone.html (' + kb + ' KB) — ' + scripts.length + ' scripts + css + fonts inlined');
// the same page is built into uniq-core / Uniq.exe, which serve it at http://127.0.0.1:7777/
fs.mkdirSync(path.join(DIR, 'core', 'internal', 'webui'), { recursive: true });
fs.writeFileSync(path.join(DIR, 'core', 'internal', 'webui', 'index.html'), html);
// home-screen app files, served next to the page
fs.mkdirSync(path.join(DIR, 'core', 'internal', 'webui', 'assets', 'icons'), { recursive: true });
fs.copyFileSync(path.join(DIR, 'manifest.webmanifest'), path.join(DIR, 'core', 'internal', 'webui', 'manifest.webmanifest'));
fs.copyFileSync(path.join(DIR, 'sw.js'), path.join(DIR, 'core', 'internal', 'webui', 'sw.js'));
for (const f of ['icon-180.png', 'icon-192.png', 'icon-512.png']) {
  fs.copyFileSync(path.join(DIR, 'assets', 'icons', f), path.join(DIR, 'core', 'internal', 'webui', 'assets', 'icons', f));
}
console.log('Wrote core/internal/webui/index.html (+ manifest, service worker and icons)');
// sanity: no leftover external refs
// assets/icons is fine: uniq-core serves the home-screen icon next to the page
const leftover = (html.match(/(href|src)="(css|js|assets(?!\/icons))\//g) || []);
if (leftover.length) { console.error('WARNING: leftover external refs:', leftover); process.exit(1); }
