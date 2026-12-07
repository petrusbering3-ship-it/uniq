# Uniq setup guide

The order: Windows laptop first, then the box (so its model downloads start early), then pc and laptop, then the Pi.

## What to download

| What | Link | Where it goes |
|---|---|---|
| Debian netinst ISO (amd64) | https://cdimage.debian.org/debian-cd/current/amd64/iso-cd/ (take `debian-*-amd64-netinst.iso`) | Ventoy USB |
| Uniq for Windows | https://github.com/petrusbering3-ship-it/uniq/releases/latest/download/uniq.exe | Windows laptop |
| Qwen 8B, small (5 GB) | https://huggingface.co/Qwen/Qwen3-8B-GGUF, file `Qwen3-8B-Q4_K_M.gguf` | **Nothing to do**: the box downloads it |
| Qwen 27B, big (16.8 GB) | https://huggingface.co/huihui-ai/Huihui-Qwen3.8-27B-abliterated-GGUF, file `Huihui-Qwen3.8-27B-abliterated-Q4_K.gguf` | **Nothing to do** |
| Gemma 4 26B, fast MoE (16.8 GB) | https://huggingface.co/mradermacher/Huihui-gemma-4-26B-A4B-it-abliterated-i1-GGUF, file `Huihui-gemma-4-26B-A4B-it-abliterated.i1-Q4_K_M.gguf` | **Nothing to do** |
| Qwen 27B fast (12.1 GB) | same repo as the big one, file `Huihui-Qwen3.8-27B-abliterated-GSQ-RCO-IQ3_S-mtp.gguf` | **Nothing to do** |

You don't download the models by hand. The box's setup starts downloading all four (about 51 GB) into `/var/lib/uniq/models` in the background, small first. See how far it is with `uniq-fetch-model --status` on the box.

**Disk space:** the box needs about 70 GB free. The pc's and laptop's Debian need about 25 GB each.

## 1. Windows laptop

1. Run `uniq.exe` and press **Yes** to install.
   - If SmartScreen warns you, press **More info**, then **Run anyway**. The app isn't code-signed.
2. The app opens on **Settings**.
   - **Setup** shows one command for each node. You'll copy them from here.

## 2. Install Debian (pc, laptop, box)

Boot the Ventoy USB and install Debian. Only these settings matter:

- **Software selection:** untick the desktop and GNOME. Tick only **SSH server** and **standard system utilities**.
- **Hostname:** `pc`, `laptop` or `box`. The setup script sets it anyway.
- **Network:** use a cable if you can.
- **pc only:**
  - Install into free space next to Windows. The script keeps Windows in GRUB and fixes the clock.
  - Turn **Secure Boot off** in the BIOS, or the NVIDIA driver won't load.

## 3. Run the setup command on each node

Do this from the Windows laptop over SSH, so you don't have to type the long key by hand.

1. On the node's screen, log in and run `ip -br a` to see its IP.
2. On the Windows laptop, in PowerShell:

```bash
ssh youruser@<node-ip>
```

3. Become root:

```bash
su -
```

4. Paste that node's command from **Settings → Setup** in Uniq.

**Order:**
1. **box.** Its command has `--head` in it. It starts downloading the models straight away. Its model server keeps retrying until the laptop is set up too; that's normal.
2. **pc.** It installs the NVIDIA driver and then asks you to reboot. Reboot into Debian and paste the same command again. The second run builds llama.cpp with CUDA, which takes about 20–40 minutes.
3. **laptop.**

Each run ends by printing `Node <name> is ready`. You can run the command again at any time; it skips steps that are already done.

## 4. Check

In Uniq, go to **Settings → Check everything**.

- Everything green means you're done.
- For anything red, do what the fix line under it says, then press **Check again**.
- "model server: loading model" just means the download or load is still running.

## 5. Phone

**At home:**
1. In Uniq, go to **Settings → Phone** and turn it on.
2. Scan the QR code.
3. Use **Share → Add to Home Screen**.

**Away from home, through the Pi:**
1. In **Settings → Phone**, under **Away from home**, copy the command in step 1.
2. SSH into the Pi and paste it.
3. It prints an `https://…ts.net:8443` address. Paste it into the address box under it in Uniq and press **Save**.
4. Scan the new QR code. It works both at home and away.

The phone needs the Tailscale app, logged in to the same account.

**Notifications:** in Uniq on the phone (opened from the home screen, through the Pi address), go to **Settings → Notifications → Turn on**, then **Send a test**. You get a ping when an answer or task finishes while the phone is locked.

**Backup:** the Pi command also sets up a nightly backup. The Pi fetches Uniq's memory, chats, tasks and settings from the Windows laptop once a day (the next time it is on) and keeps the last 14 in `/var/lib/private/uniq-relay`. Check shows when the last one was. To put one back: copy the zip to the Windows laptop, quit Uniq from the tray, and run `uniq.exe restore <file>.zip`.

## How it runs day to day

- **pc in Windows (gaming):** Uniq runs the small model on the box and laptop.
- **pc boots Debian:** after a couple of checks Uniq switches to the big model. It never switches mid-answer.
- **Model menu (tray, or the model list in the app):** pick any model, one at a time, or go back to Automatic. The list shows each model's speed once it has been used.
- **Check:** also runs a quick speed test and shows the network delay to each node.
- **When something breaks:** use the **Check** button first.

## 6. Run Uniq on the Pi (open it from any device, even with the laptop off)

On the Pi, as root (Tailscale must already be running there):

```
sudo install -m 755 uniq-core-linux-arm64 /usr/local/bin/uniq-core && sudo uniq-core pi install
```

(use `uniq-core-linux-armv6` on a 32-bit Pi OS; both are on the releases page). It makes a `uniq` user, a config with a random access token and an SSH key, a `uniq-core` service, and publishes it with Tailscale Serve on port 8443. It prints one address like `https://<pi>.ts.net:8443/#token=...`: open that on the Chromebook, phone or laptop. The part after `#` is the token, so keep the link private. If 8443 is taken by the phone relay, add `-https 8444`.

**Setting up nodes from the page:** Settings → Setup shows each node's command, and under it **Install it for me**: pick the node, give its address, the user and password you made during the Debian install (and sudo, or su with the root password). The Pi logs in once, runs the node's command and streams the output. The password is used once and never saved. The Pi's own key is what the nodes trust afterwards.

The laptop can manage the same Uniq: in its Settings → Connection, enter the Pi address and token.
