# Uniq

Uniq is a home AI desktop app for a local cluster: a PC, a ThinkPad box and a laptop pool their RAM and VRAM with llama.cpp RPC.

The app has three kinds of session:
- **Chat**
- **Agent**
- **Pentest**, which stays inside the targets you are authorized to test

It also has a 3D memory/chat/file graph, a safety layer (Ask, Auto and Bypass modes, plus a two-step confirmation before anything touches `/` or System32), and an ASCII-hands wallpaper.

## Run

- Open `uniq-standalone.html` by double-clicking it. It is one file with everything inlined.
- Or open `index.html` from this folder. It needs the `css/`, `js/` and `assets/` folders next to it.

## Rebuild the single file

```bash
node build-standalone.js
```

## Tests

```bash
node --test tests/*.test.js
```
