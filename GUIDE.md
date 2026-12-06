# Uniq setup guide

The order matters: Windows laptop first, then pc and laptop, then the box last, then the Pi.

## What to download

| What | Link | Where it goes |
|---|---|---|
| Debian netinst ISO (amd64) | https://cdimage.debian.org/debian-cd/current/amd64/iso-cd/ (take `debian-*-amd64-netinst.iso`) | Ventoy USB |
| Uniq for Windows | https://github.com/petrusbering3-ship-it/uniq/releases/latest/download/uniq.exe | Windows laptop |
| Big model (16.8 GB) | https://huggingface.co/huihui-ai/Huihui-Qwen3.8-27B-abliterated-GGUF, file `Huihui-Qwen3.8-27B-abliterated-Q4_K.gguf` | **Nothing to do**: the box downloads it itself |
| Small model (5 GB) | https://huggingface.co/Qwen/Qwen3-8B-GGUF, file `Qwen3-8B-Q4_K_M.gguf` | **Nothing to do**: the box downloads it itself |

You don't download the models by hand. The links are only so you know what runs. The box fetches both into `/var/lib/uniq/models` the first time each one starts.

**Disk space:** the box needs at least 60 GB free. The pc's and laptop's Debian need about 25 GB each.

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
1. **pc.** It installs the NVIDIA driver and then asks you to reboot. Reboot into Debian and paste the same command again. The second run builds llama.cpp with CUDA, which takes about 20–40 minutes.
2. **laptop.**
3. **box, last.** Its command has `--head` in it, so it starts the small model, which needs the laptop to be ready.
   - The first start downloads 5 GB, so give it a while.
   - The big model (16.8 GB) downloads the first time the pc is up in Debian and Uniq switches to it.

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

## How it runs day to day

- **pc in Windows (gaming):** Uniq runs the small model on the box and laptop.
- **pc boots Debian:** after a couple of checks Uniq switches to the big model. It never switches mid-answer.
- **The tray icon's Model menu:** forces the big or small model, or goes back to Automatic.
- **When something breaks:** use the **Check** button first.
