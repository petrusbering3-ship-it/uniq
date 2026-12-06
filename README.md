# Uniq

A home AI cluster with a desktop app. The machines pool their RAM and VRAM with llama.cpp RPC:

- **pc:** dual boot. In Debian it lends its GPU and RAM; in Windows it is gaming and out of the pool.
- **box:** always on, and runs llama-server.
- **laptop:** lends its RAM.
- **mgmt:** the Windows laptop that runs the app and uniq-core.

The model switches on its own. The big one (Qwen3.8 27B) runs when the pc is in Debian; the small one (Qwen3 8B) runs on the box and laptop when the pc is in Windows. It never switches in the middle of an answer.

```
app (HTML)  ──HTTP──>  uniq-core (Go, on mgmt)  ──HTTP──>  llama-server (box)  ──RPC──>  rpc-server (pc GPU, pc RAM, laptop)
                          │  shared memory, tasks, chats
                          └─ ssh ──> commands on pc / box / laptop
```

## What's here

| Path | What it is |
|---|---|
| `uniq.exe` | The Windows app (from `./core/build.sh`, in `dist/`). Tray icon, uniq-core built in, installs itself. |
| `uniq-standalone.html` | The app as one file. Double-click to open it (demo mode unless uniq-core runs). |
| `index.html`, `js/`, `css/`, `assets/` | The app's source. `node build-standalone.js` rebuilds the single file. |
| `core/` | uniq-core, the Go backend. See below. |
| `nodes/setup-node.sh` | Turns a fresh Debian minimal into a cluster node with one command. |
| `tests/` | App tests (`node --test tests/*.test.js`). The Go tests are under `core/`. |

## The Windows app

Double-click `uniq.exe` on the management laptop and answer **Yes** to install. The installer:

- copies it to `%LOCALAPPDATA%\Programs\Uniq`, adds a Start Menu entry, starts it with Windows and lists it in Settings → Apps (uninstall from there)
- makes `~\.ssh\uniq_ed25519`, the key the nodes trust, and points uniq-core at it
- registers the shared memory with Claude Code (`claude mcp add --scope user uniq-memory -- uniq.exe mcp`)
- seeds memory and records the install in it

After that Uniq lives in the tray and runs uniq-core inside it:

- Left-click the icon to open the app in its own window (Edge app mode).
- The menu has the model (Automatic / big / small), Wake for each node with a MAC, Start with Windows, Edit settings (`%APPDATA%\uniq\uniq.json`), Open data folder and Restart.
- Settings → **Setup** in the app shows your public key and the one command to run on each node.

It keeps itself up to date: every push to `main` is built by GitHub Actions into a release, and `uniq.exe` installs new builds when it is idle (tray → Update automatically, or Check for updates).

**Phone:** Settings → Phone → on, then scan the QR code with the phone. The link carries a private token; New link logs old phones out. Setup and the phone settings only work on the laptop. On the iPhone, Share → Add to Home Screen gives a full-screen app with the Uniq icon.

**Away from home:** the always-on Pi with Tailscale relays Uniq. Settings → Phone shows one command to run on the Pi: it installs `uniq-core relay` (forwards to the laptop) and points `tailscale serve` at it on port 8443, so nothing already served on 443 changes. Paste the https address it prints into Settings. The QR code then uses that address: it works anywhere the phone runs Tailscale, and being https, the mic and notifications work too. Give the laptop a fixed IP (DHCP reservation) so the relay keeps finding it.

**Notifications:** Settings → Notifications turns on Web Push for that phone. An answer keeps being written on uniq-core when the page goes away (phone locked, tab closed); the phone gets a notification when it is done, and the page picks the whole answer up when it comes back.

**Backup:** the same Pi command sets a backup token. Once a day the relay fetches a zip of the data folder's JSON files (memory, chats, tasks, settings) from `/api/backup` and keeps the last 14 in `/var/lib/private/uniq-relay`. Check shows when the last one was. `uniq-core restore <zip>` (or `uniq.exe restore <zip>`, with Uniq quit) puts one back and keeps the replaced files as `*.before-restore`.

`uniq.exe` also takes every uniq-core command (`uniq.exe mem context`, `uniq.exe mcp`). Use `--portable` to run it without installing.

## uniq-core

One binary with no runtime to install. Build it for every platform with `./core/build.sh` (output goes to `dist/`).

```bash
uniq-core init            # writes uniq.json: nodes are found as pc.local, box.local, laptop.local
uniq-core serve           # API on 127.0.0.1:7777, cluster controller, task queue
```

Once it is running, the app's status bar shows **core**. When it isn't, the app runs as a demo.

What uniq-core does:

- **Chat:** streams answers from llama-server. It puts the shared memory into the system prompt and pulls in related notes and old chats.
- **Commands:** runs them on this machine or on a node over SSH. Every command goes through the same safety layer as the app. Go and JS give identical verdicts on all 294 test commands.
  - The never-run list always blocks.
  - `/` and System32 need two yeses from two different menus, and the grant covers that one command, once.
  - Pentest commands only run against the session's authorized scope.
- **Agent loop:** the model asks for a command in a ` ```run <machine> ` block. Uniq runs it (or asks you first) and hands the output back. It runs at most 8 steps in a row before it waits for you.
- **Cluster controller:** checks every node's rpc-server ports, loads the right model profile, and can wake the pc with Wake-on-LAN. Any number of models; one runs at a time.
- **Live stats and layer split:** reads RAM, GPU memory, load and temperature from each node over ssh (shown on the machine cards). From that it splits the model: the pc's GPU first, the rest over RAM in proportion, passed to llama-server as `--rpc`/`--tensor-split`. If the big model cannot fit, it stays on the small one and says why.
- **Tasks:** queue a prompt or a safe command and get a notification when it is done.
- **Security:**
  - It only answers on localhost, unless you set a token.
  - Every request needs an `X-Uniq` header, and only the app and localhost origins are allowed. Other web pages can't trigger it.

### Shared memory for every project

Every agent on your machines reads and writes one memory. This stops three projects from all "enabling Wake-on-LAN": each agent checks first, sees that project X already did it, and skips it.

```bash
uniq-core mem context                     # everything it knows
uniq-core mem check pc wake-on-lan        # exit 3 = nobody did it yet
uniq-core mem save change pc wake-on-lan "enabled on enp3s0" -why "wake from mgmt"
uniq-core mem search graphics card
```

To give Claude Code in **any** project the memory, register it once as an MCP server:

```bash
claude mcp add --scope user uniq-memory -- uniq-core mcp
```

- Its project name is the git repo's folder name.
- It tells the agent to check memory before changing a machine and to save what it did afterwards.
- Synonyms are merged, so `wol` and `wake-on-lan` are the same key.
- If another project already set a different value, saving reports a conflict instead of overwriting.

To share one memory across machines, point the MCP server at the uniq-core on mgmt. That uniq-core needs `"listen": "0.0.0.0:7777"` and a `"token"`.

```bash
claude mcp add --scope user uniq-memory -e UNIQ_CORE_URL=http://<mgmt-ip>:7777 -e UNIQ_TOKEN=<token> -- uniq-core mcp
```

### Trying it without the cluster

`fakellama` stands in for llama-server. Run both of these, then open the app:

```bash
fakellama -addr 127.0.0.1:8080
```

```bash
uniq-core serve
```

## Nodes

Run this on each Debian machine. It is safe to run again.

```bash
sudo ./nodes/setup-node.sh --name pc --gpu --dual-boot --mgmt-key "ssh-ed25519 AAAA..."
sudo ./nodes/setup-node.sh --name laptop --mgmt-key "ssh-ed25519 AAAA..."
sudo ./nodes/setup-node.sh --name box --head --peers "pc=pc.local,laptop=laptop.local" --mgmt-key "ssh-ed25519 AAAA..."
```

It sets up:

- llama.cpp with RPC, plus CUDA on the pc
- the rpc-server services (the pc runs two: one for the GPU, one for its RAM)
- on the box, one profile per model (`small` Qwen3 8B, `big` Qwen3.8 27B, `gemma` Gemma 4 26B-A4B, `fast` Qwen3.8 27B IQ3_S with an MTP draft head), `uniq-switch`, and `uniq-models.service`, which downloads every model in the background during setup, small first (about 51 GB; `uniq-fetch-model --status` shows how far). Pick any model in the tray's Model menu or in Settings; Automatic uses `big` and `small`. Add your own by adding a `/etc/uniq/model-<name>.env` on the box and an entry under `extra` in uniq.json
- a 3 GB last-resort swap file
- Wake-on-LAN
- a firewall rule so the rpc and llama ports only answer the LAN
- GRUB and the clock for dual boot
- `/etc/uniq/node.json`

uniq-core reads `node.json` into shared memory, so the specs of every machine get filled in automatically.

## Tests

```bash
node --test tests/*.test.js
```

```bash
cd core && go test ./...
```

After changing `js/safety.js`, regenerate the test commands the Go port is checked against:

```bash
node tests/make-safety-vectors.js
```
