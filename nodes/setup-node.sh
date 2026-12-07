#!/usr/bin/env bash
# setup-node.sh: turns a fresh Debian minimal install into a Uniq cluster node.
# Safe to run again: every step checks before it changes anything.
#
#   sudo ./setup-node.sh --name pc --gpu --dual-boot --mgmt-key "ssh-ed25519 AAAA... uniq@mgmt"
#   sudo ./setup-node.sh --name box --head --mgmt-key "ssh-ed25519 AAAA..."
#   sudo ./setup-node.sh --name laptop --mgmt-key "ssh-ed25519 AAAA..."
#
# What it does:
#   - packages, and the NVIDIA driver + CUDA on --gpu
#   - user "uniq" that the management laptop logs in as (key only)
#   - builds llama.cpp with RPC (and CUDA on --gpu) in /opt/llama.cpp
#   - rpc-server as a service (pc: one for the GPU, one for system RAM)
#   - on --head: llama-server profiles "big" and "small" + uniq-switch
#   - 3 GB swap file as a last resort, low swappiness
#   - Wake-on-LAN on the wired port, kept on across reboots
#   - firewall: the unauthenticated rpc/llama ports only answer the LAN
#   - on --dual-boot: GRUB keeps the Windows entry, clock agrees with Windows
#   - writes /etc/uniq/node.json, which uniq-core reads into shared memory
set -euo pipefail

NAME="" GPU=0 HEAD=0 DUAL=0 MGMT_KEY="" LAN="" LLAMA_REF="master" SWAP_GB=3 PEERS=""
# profile|Hugging Face repo|file|extra llama-server flags. The box downloads them
# all during setup (uniq-models.service), small first, so switching never waits.
#   small  Qwen3 8B, 5.0 GB         big   Qwen3.8 27B abliterated, 16.8 GB
#   gemma  Gemma 4 26B-A4B abliterated (mixture of experts: fast), 16.8 GB
#   fast   Qwen3.8 27B abliterated IQ3_S with MTP draft head, 12.1 GB
MODELS="small|Qwen/Qwen3-8B-GGUF|Qwen3-8B-Q4_K_M.gguf|--spec-default
big|huihui-ai/Huihui-Qwen3.8-27B-abliterated-GGUF|Huihui-Qwen3.8-27B-abliterated-Q4_K.gguf|--spec-default
gemma|mradermacher/Huihui-gemma-4-26B-A4B-it-abliterated-i1-GGUF|Huihui-gemma-4-26B-A4B-it-abliterated.i1-Q4_K_M.gguf|--spec-default
fast|huihui-ai/Huihui-Qwen3.8-27B-abliterated-GGUF|Huihui-Qwen3.8-27B-abliterated-GSQ-RCO-IQ3_S-mtp.gguf|--spec-type draft-mtp"

usage() { sed -n '2,19p' "$0" | sed 's/^# \{0,1\}//'; cat <<EOF

Options:
  --name NAME          pc, box or laptop (required)
  --gpu                NVIDIA GPU node: driver, CUDA build, extra rpc-server for the GPU
  --head               runs llama-server (the box)
  --dual-boot          the pc: keep Windows in GRUB, match the Windows clock
  --mgmt-key KEY       public SSH key of the management laptop (uniq-core logs in with it)
  --lan CIDR           LAN allowed to reach the rpc/llama ports (default: detected)
  --peers LIST         head only: rpc endpoints, e.g. "pc=192.168.1.10,laptop=192.168.1.12"
  --swap-gb N          swap file size (default 3)
  --llama-ref REF      llama.cpp git tag/branch/commit (default master)
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --name) NAME="$2"; shift 2 ;;
    --gpu) GPU=1; shift ;;
    --head) HEAD=1; shift ;;
    --dual-boot) DUAL=1; shift ;;
    --mgmt-key) MGMT_KEY="$2"; shift 2 ;;
    --lan) LAN="$2"; shift 2 ;;
    --peers) PEERS="$2"; shift 2 ;;
    --swap-gb) SWAP_GB="$2"; shift 2 ;;
    --llama-ref) LLAMA_REF="$2"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option $1" >&2; usage; exit 2 ;;
  esac
done

[ "$(id -u)" -eq 0 ] || { echo "run as root (sudo)" >&2; exit 1; }
[ -n "$NAME" ] || { echo "--name is required" >&2; usage; exit 2; }
case "$NAME" in *[!a-z0-9-]*) echo "--name: lowercase letters, digits and dashes only" >&2; exit 2 ;; esac
grep -qi debian /etc/os-release || { echo "this script is for Debian" >&2; exit 1; }

step() { printf '\n\033[1m== %s\033[0m\n' "$*"; }
ok()   { printf '   ok: %s\n' "$*"; }
note() { printf '   note: %s\n' "$*"; }
REBOOT_NEEDED=0

mkdir -p /etc/uniq /var/lib/uniq

# ---------------------------------------------------------------- network facts
IFACE=$(ip -o route get 1.1.1.1 2>/dev/null | sed -n 's/.* dev \([^ ]*\).*/\1/p')
[ -n "$IFACE" ] || IFACE=$(ip -o link | awk -F': ' '$2!="lo"{print $2; exit}')
MAC=$(cat "/sys/class/net/$IFACE/address" 2>/dev/null || true)
if [ -z "$LAN" ]; then
  LAN=$(ip -o -4 route show dev "$IFACE" scope link 2>/dev/null | awk '{print $1; exit}')
fi
[ -n "$LAN" ] || { echo "could not detect the LAN; pass --lan 192.168.1.0/24" >&2; exit 1; }
ok "interface $IFACE, MAC $MAC, LAN $LAN"

# ---------------------------------------------------------------- packages
step "packages"
export DEBIAN_FRONTEND=noninteractive
if [ "$GPU" = 1 ]; then
  # the NVIDIA driver lives in contrib/non-free
  for f in /etc/apt/sources.list /etc/apt/sources.list.d/debian.sources; do
    [ -f "$f" ] || continue
    if [ "${f##*.}" = "sources" ]; then
      grep -q 'non-free ' "$f" || sed -i 's/^Components: main.*/Components: main contrib non-free non-free-firmware/' "$f"
    else
      grep -Eq '^deb .* main .*non-free( |$)' "$f" || sed -i -E 's/^(deb .* main)( non-free-firmware)?$/\1 contrib non-free non-free-firmware/' "$f"
    fi
  done
fi
apt-get update -qq
if [ "$GPU" = 1 ]; then
  # a --gpu command run on the wrong machine would change its hostname and install a driver for nothing
  apt-get install -y -qq pciutils >/dev/null
  if ! lspci 2>/dev/null | grep -qi nvidia; then
    echo "this machine has no NVIDIA GPU, but node '$NAME' is the GPU node: wrong node picked? Nothing else was changed." >&2; exit 1
  fi
fi
PKGS="build-essential cmake git curl ca-certificates pkg-config libssl-dev ethtool nftables openssh-server sudo pciutils avahi-daemon libnss-mdns"
[ "$GPU" = 1 ] && PKGS="$PKGS linux-headers-$(uname -r) nvidia-driver nvidia-cuda-toolkit nvidia-smi"
[ "$DUAL" = 1 ] && PKGS="$PKGS os-prober"
# shellcheck disable=SC2086
apt-get install -y -qq $PKGS >/dev/null
ok "installed: $PKGS"
if [ "$GPU" = 1 ] && ! nvidia-smi >/dev/null 2>&1; then
  REBOOT_NEEDED=1
  note "NVIDIA driver installed but not loaded yet: reboot, then run this script again"
  note "(with Secure Boot on, the driver must be signed: easiest is Secure Boot off)"
fi

# ---------------------------------------------------------------- name on the LAN
# Every node answers as <name>.local (mDNS), so uniq.json needs no IP addresses.
step "hostname $NAME.local"
if [ "$(hostname)" != "$NAME" ]; then
  hostnamectl set-hostname "$NAME" 2>/dev/null || { echo "$NAME" > /etc/hostname; hostname "$NAME"; }
  sed -i -E "s/^(127\.0\.1\.1[[:space:]]+).*/\1$NAME/" /etc/hosts
  grep -q "^127\.0\.1\.1" /etc/hosts || echo "127.0.1.1 $NAME" >> /etc/hosts
fi
systemctl enable --now avahi-daemon >/dev/null 2>&1 || true
ok "reachable as $NAME.local"

# ---------------------------------------------------------------- uniq user
step "user uniq"
id uniq >/dev/null 2>&1 || useradd -m -s /bin/bash uniq
install -d -m 700 -o uniq -g uniq /home/uniq/.ssh
touch /home/uniq/.ssh/authorized_keys
chown uniq:uniq /home/uniq/.ssh/authorized_keys; chmod 600 /home/uniq/.ssh/authorized_keys
if [ -n "$MGMT_KEY" ]; then
  grep -qF "$MGMT_KEY" /home/uniq/.ssh/authorized_keys || echo "$MGMT_KEY" >> /home/uniq/.ssh/authorized_keys
  ok "management key installed"
else
  note "no --mgmt-key: uniq-core can't run commands here until you add one to /home/uniq/.ssh/authorized_keys"
fi
# key-only login for uniq
cat > /etc/ssh/sshd_config.d/uniq.conf <<'EOF'
Match User uniq
    PasswordAuthentication no
    KbdInteractiveAuthentication no
EOF
systemctl reload ssh 2>/dev/null || systemctl reload sshd 2>/dev/null || true
ok "uniq logs in with keys only"

# ---------------------------------------------------------------- llama.cpp
step "llama.cpp ($LLAMA_REF)"
LL=/opt/llama.cpp
if [ ! -d "$LL/.git" ]; then
  git clone -q https://github.com/ggml-org/llama.cpp "$LL"
fi
git -C "$LL" fetch -q --depth 1 origin "$LLAMA_REF"
git -C "$LL" checkout -q FETCH_HEAD
REV=$(git -C "$LL" rev-parse --short HEAD)
CUDA_FLAG=OFF
if [ "$GPU" = 1 ] && command -v nvcc >/dev/null; then CUDA_FLAG=ON; fi
# the rpc-server target was renamed ggml-rpc-server in newer llama.cpp
RPC_BIN=rpc-server
grep -q 'ggml-rpc-server' "$LL/tools/rpc/CMakeLists.txt" 2>/dev/null && RPC_BIN=ggml-rpc-server
BUILT_REV=$(cat /var/lib/uniq/llama-rev 2>/dev/null || true)
if [ "$GPU" = 1 ] && [ "${REBOOT_NEEDED:-0}" = 1 ]; then
  # nvcc builds for "the GPU it can see": with no driver loaded it falls back to a generic
  # architecture, and the "already built" marker below would then keep that build forever
  note "skipping the llama.cpp build until the NVIDIA driver is loaded: reboot, then run this script again"
elif [ "$BUILT_REV" != "$REV-cuda$CUDA_FLAG" ] || [ ! -x "$LL/build/bin/$RPC_BIN" ]; then
  # LLAMA_OPENSSL gives llama-server HTTPS for -hf model downloads
  cmake -S "$LL" -B "$LL/build" -DCMAKE_BUILD_TYPE=Release -DGGML_RPC=ON -DGGML_CUDA="$CUDA_FLAG" -DLLAMA_OPENSSL=ON >/dev/null
  cmake --build "$LL/build" -j"$(nproc)" --target "$RPC_BIN" llama-server >/dev/null
  echo "$REV-cuda$CUDA_FLAG" > /var/lib/uniq/llama-rev
  ok "built $REV (CUDA $CUDA_FLAG)"
else
  ok "already built $REV (CUDA $CUDA_FLAG)"
fi
ln -sf "$LL/build/bin/$RPC_BIN" /usr/local/bin/rpc-server
ln -sf "$LL/build/bin/llama-server" /usr/local/bin/llama-server

# ---------------------------------------------------------------- rpc-server
step "rpc-server"
# One unit per port. The env file says which device that port exposes.
cat > /etc/systemd/system/uniq-rpc@.service <<'EOF'
[Unit]
Description=Uniq llama.cpp rpc-server on port %i
After=network-online.target
Wants=network-online.target

[Service]
User=uniq
EnvironmentFile=/etc/uniq/rpc-%i.env
ExecStart=/usr/local/bin/rpc-server -H 0.0.0.0 -p %i $RPC_ARGS
Restart=always
RestartSec=3
Nice=-5

[Install]
WantedBy=multi-user.target
EOF
RPC_PORTS="50052"
if [ "$GPU" = 1 ]; then
  RPC_PORTS="50052 50053"
  # 50052 = the GPU (CUDA0), 50053 = system RAM (CPU)
  printf 'RPC_ARGS=-c -d CUDA0\n' > /etc/uniq/rpc-50052.env
  printf 'RPC_ARGS=-c -d CPU\n' > /etc/uniq/rpc-50053.env
else
  printf 'RPC_ARGS=-c\n' > /etc/uniq/rpc-50052.env
fi
systemctl daemon-reload
for p in $RPC_PORTS; do
  systemctl enable -q "uniq-rpc@$p"
  systemctl restart "uniq-rpc@$p" || note "rpc-server on $p did not start yet (check: journalctl -u uniq-rpc@$p)"
done
ok "rpc-server on ports: $RPC_PORTS"

# ---------------------------------------------------------------- head: llama-server
if [ "$HEAD" = 1 ]; then
  step "llama-server profiles (head)"
  rpc_for() { # rpc_for "pc laptop" -> host:port list from --peers
    local out="" n
    for n in $1; do
      local host; host=$(echo "$PEERS" | tr ',' '\n' | sed -n "s/^$n=//p")
      [ -n "$host" ] || continue
      if [ "$n" = pc ]; then out="$out,$host:50052,$host:50053"; else out="$out,$host:50052"; fi
    done
    # the box's own rpc-server, so its RAM holds layers too
    echo "${out#,},127.0.0.1:50052"
  }
  [ -n "$PEERS" ] || note "no --peers given: edit RPC= in /etc/uniq/model-*.env by hand"
  write_profile() { # name repo file rpc [extra]
    local f="/etc/uniq/model-$1.env"
    if [ -f "$f" ] && ! grep -q '^# managed by setup-node.sh' "$f"; then
      ok "$f was edited by hand, left alone"; return
    fi
    cat > "$f" <<EOF
# managed by setup-node.sh (delete this line to keep your own edits)
MODEL_FILE=$3
MODEL_URL=https://huggingface.co/$2/resolve/main/$3
MODEL_ARGS=-m /var/lib/uniq/models/$3
RPC=$4
NGL=99
CTX=16384
EXTRA=--jinja --cache-type-k q8_0 --cache-type-v q8_0 --flash-attn on ${5:-}
EOF
    ok "profile $1 -> $3"
  }
  # --spec-default: speculative decoding from text already in the chat (no extra model)
  echo "$MODELS" | while IFS='|' read -r prof repo file extra; do
    if [ "$prof" = small ]; then peers=laptop; else peers="pc laptop"; fi
    write_profile "$prof" "$repo" "$file" "$(rpc_for "$peers")" "$extra"
  done
  # downloads model files: resumes, one download per file, checks size and free disk
  cat > /usr/local/bin/uniq-fetch-model <<'EOF'
#!/bin/sh
# uniq-fetch-model <profile> | --all | --status
set -e
DIR=/var/lib/uniq/models
field() { sed -n "s/^$2=//p" "/etc/uniq/model-$1.env" 2>/dev/null; }
size_of() { curl -sfIL "$1" | tr -d '\r' | awk 'tolower($1)=="content-length:"{n=$2} END{print n}'; }
fetch() {
  [ -f "/etc/uniq/model-$1.env" ] || { echo "no profile $1" >&2; return 1; }
  URL=$(field "$1" MODEL_URL); FILE=$(field "$1" MODEL_FILE)
  [ -n "$URL" ] && [ -n "$FILE" ] || return 0  # a hand-made profile: nothing to fetch
  [ -s "$DIR/$FILE" ] && return 0
  exec 9>"$DIR/.$FILE.lock"; flock 9            # another download of it: wait for that
  [ -s "$DIR/$FILE" ] && return 0
  SIZE=$(size_of "$URL" || true)
  PART="$DIR/$FILE.part"; HAVE=$(stat -c %s "$PART" 2>/dev/null || echo 0)
  if [ -n "$SIZE" ]; then
    FREE=$(df --output=avail -B1 "$DIR" | tail -1)
    if [ $((SIZE - HAVE)) -gt $((FREE - 2000000000)) ]; then
      echo "not enough disk for $FILE: needs $(( (SIZE - HAVE) / 1000000000 )) GB, $(( FREE / 1000000000 )) GB free" >&2
      return 1
    fi
  fi
  if [ -z "$SIZE" ] || [ "$HAVE" != "$SIZE" ]; then
    echo "downloading $FILE"
    curl -fsSL --retry 5 --retry-delay 10 -C - -o "$PART" "$URL" || { echo "download of $FILE failed, will resume" >&2; return 1; }
  fi
  if [ -n "$SIZE" ] && [ "$(stat -c %s "$PART")" != "$SIZE" ]; then
    echo "$FILE is incomplete, will resume" >&2
    return 1
  fi
  mv "$PART" "$DIR/$FILE"
  echo "ready: $FILE"
}
profiles() { for f in /etc/uniq/model-*.env; do [ -f "$f" ] || continue; p=$(basename "$f" .env); echo "${p#model-}"; done; }
case "${1:-}" in
  --all)
    rc=0 seen=" "
    for p in small big gemma fast $(profiles); do  # small first: it is what the box starts with
      case "$seen" in *" $p "*) continue ;; esac
      seen="$seen$p "
      [ -f "/etc/uniq/model-$p.env" ] || continue
      fetch "$p" || rc=1
    done
    exit $rc ;;
  --status)
    for p in $(profiles); do
      FILE=$(field "$p" MODEL_FILE)
      [ -n "$FILE" ] || continue
      if [ -s "$DIR/$FILE" ]; then echo "$p ready"
      elif [ -f "$DIR/$FILE.part" ]; then echo "$p downloading, $(( $(stat -c %s "$DIR/$FILE.part") / 1000000000 )) GB so far"
      else echo "$p waiting"; fi
    done ;;
  ""|-*) echo "usage: uniq-fetch-model <profile> | --all | --status" >&2; exit 2 ;;
  *) fetch "$1" ;;
esac
EOF
  chmod 755 /usr/local/bin/uniq-fetch-model
  cat > /etc/systemd/system/uniq-models.service <<'EOF'
[Unit]
Description=Uniq: download every model profile (resumes after a reboot)
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
User=uniq
ExecStart=/usr/local/bin/uniq-fetch-model --all
Nice=10
Restart=on-failure
RestartSec=120

[Install]
WantedBy=multi-user.target
EOF
  cat > /etc/systemd/system/uniq-llama@.service <<'EOF'
[Unit]
Description=Uniq llama-server, profile %i
After=network-online.target
Wants=network-online.target

[Service]
User=uniq
EnvironmentFile=/etc/uniq/model-%i.env
# uniq-core's layer plan (written by uniq-switch): overrides RPC, adds the split
EnvironmentFile=-/etc/uniq/split-%i.env
Environment=LLAMA_CACHE=/var/lib/uniq/models
ExecStartPre=+/bin/sh -c 'echo %i > /var/lib/uniq/active-profile'
# the file is normally there already (uniq-models.service); if not, get it first
ExecStartPre=/usr/local/bin/uniq-fetch-model %i
ExecStart=/bin/sh -c 'exec /usr/local/bin/llama-server $MODEL_ARGS $${RPC:+--rpc $RPC} $${TS:+--tensor-split $TS} -ngl $NGL -c $CTX --host 0.0.0.0 --port 8080 $EXTRA'
Restart=on-failure
RestartSec=5
TimeoutStartSec=0

[Install]
WantedBy=multi-user.target
EOF
  install -d -o uniq -g uniq /var/lib/uniq/models
  cat > /usr/local/bin/uniq-switch <<'EOF'
#!/bin/sh
# uniq-switch <profile> [--rpc host:port,...] [--split n,n,...]
# Stops the other profiles and starts this one. uniq-core passes the layer split
# it worked out from each node's memory; it lands in /etc/uniq/split-<profile>.env.
set -e
usage() { echo "usage: uniq-switch <profile> [--rpc host:port,...] [--split n,n,...]" >&2; exit 2; }
P="${1:-}"
echo "$P" | grep -Eq '^[a-z0-9-]+$' || usage
[ -f "/etc/uniq/model-$P.env" ] || { echo "no profile $P (/etc/uniq/model-$P.env)" >&2; exit 2; }
shift
RPC_SET="" TS_SET=""
while [ $# -gt 0 ]; do
  case "$1" in
    --rpc) [ $# -ge 2 ] || usage; echo "$2" | grep -Eq '^[A-Za-z0-9.:,-]+$' || usage; RPC_SET="$2"; shift 2 ;;
    --split) [ $# -ge 2 ] || usage; echo "$2" | grep -Eq '^[0-9.,]+$' || usage; TS_SET="$2"; shift 2 ;;
    *) usage ;;
  esac
done
# "--rpc none": this box runs the model alone, straight on its own CPU (no workers).
if [ "$RPC_SET" = none ]; then
  printf '# written by uniq-switch: model runs on this node alone\nRPC=\nTS=\n' > "/etc/uniq/split-$P.env"
elif [ -n "$RPC_SET" ] || [ -n "$TS_SET" ]; then
  {
    echo "# written by uniq-switch from uniq-core's layer plan"
    if [ -n "$RPC_SET" ]; then echo "RPC=$RPC_SET"; fi
    if [ -n "$TS_SET" ]; then echo "TS=$TS_SET"; fi
  } > "/etc/uniq/split-$P.env"
fi
for u in $(systemctl list-units --plain --no-legend --all 'uniq-llama@*' | awk '{print $1}'); do
  [ "$u" = "uniq-llama@$P.service" ] || systemctl stop "$u"
done
for f in /etc/uniq/model-*.env; do
  n=$(basename "$f" .env); n=${n#model-}
  [ "$n" = "$P" ] || systemctl disable -q "uniq-llama@$n" 2>/dev/null || true
done
systemctl enable -q "uniq-llama@$P"
# --no-block: the first start may still be downloading; uniq-core watches the result
systemctl restart --no-block "uniq-llama@$P"
echo "loading $P"
EOF
  chmod 755 /usr/local/bin/uniq-switch
  echo 'uniq ALL=(root) NOPASSWD: /usr/local/bin/uniq-switch' > /etc/sudoers.d/uniq
  chmod 440 /etc/sudoers.d/uniq
  visudo -cq
  systemctl daemon-reload
  systemctl enable -q uniq-models
  systemctl start --no-block uniq-models
  ok "downloading every model in the background (uniq-fetch-model --status shows how far)"
  # boot with the small model; uniq-core moves to big once the pc is up
  [ -f /var/lib/uniq/active-profile ] || /usr/local/bin/uniq-switch small >/dev/null || note "small profile did not start yet (model downloads on first start)"
  ok "uniq-switch installed; uniq may run only that with sudo"
fi

# ---------------------------------------------------------------- swap
step "swap (${SWAP_GB} GB, last resort)"
SWAPF=/swapfile-uniq
if ! swapon --show=NAME --noheadings | grep -qx "$SWAPF"; then
  if [ ! -f "$SWAPF" ]; then
    fallocate -l "${SWAP_GB}G" "$SWAPF" 2>/dev/null || dd if=/dev/zero of="$SWAPF" bs=1M count=$((SWAP_GB*1024)) status=none
    chmod 600 "$SWAPF"; mkswap -q "$SWAPF"
  fi
  swapon "$SWAPF"
fi
grep -q "^$SWAPF " /etc/fstab || echo "$SWAPF none swap sw,pri=-2 0 0" >> /etc/fstab
echo 'vm.swappiness=10' > /etc/sysctl.d/90-uniq.conf
sysctl -q -p /etc/sysctl.d/90-uniq.conf
ok "swap on $SWAPF, swappiness 10"

# ---------------------------------------------------------------- wake-on-lan
step "Wake-on-LAN on $IFACE"
WOL="not supported by $IFACE"
if ethtool "$IFACE" 2>/dev/null | grep -q 'Supports Wake-on:.*g'; then
  cat > /etc/systemd/system/uniq-wol.service <<EOF
[Unit]
Description=Uniq: keep Wake-on-LAN on for $IFACE
After=network.target

[Service]
Type=oneshot
ExecStart=/usr/sbin/ethtool -s $IFACE wol g

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable -q --now uniq-wol
  WOL="enabled on $IFACE (magic packet)"
  ok "$WOL. Also needs Wake-on-LAN / 'Power on by PCI-E' in the BIOS"
else
  note "$WOL (check the BIOS, or the NIC can't do it)"
fi

# ---------------------------------------------------------------- firewall
step "firewall for the cluster ports"
# rpc-server and llama-server have no authentication: only the LAN may reach them.
cat > /etc/uniq/firewall.nft <<EOF
table inet uniq
delete table inet uniq
table inet uniq {
  chain input {
    type filter hook input priority -10; policy accept;
    # the head's llama-server uses its own rpc-server over loopback
    iifname "lo" accept
    tcp dport { 50052, 50053, 8080 } ip saddr != $LAN drop
    tcp dport { 50052, 50053, 8080 } meta nfproto ipv6 drop
  }
}
EOF
cat > /etc/systemd/system/uniq-firewall.service <<'EOF'
[Unit]
Description=Uniq: cluster ports only from the LAN
Before=network-pre.target
Wants=network-pre.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/nft -f /etc/uniq/firewall.nft

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable -q uniq-firewall
systemctl restart uniq-firewall
ok "ports 50052, 50053, 8080 only from $LAN"

# ---------------------------------------------------------------- dual boot
if [ "$DUAL" = 1 ]; then
  step "dual boot"
  if grep -q '^GRUB_DISABLE_OS_PROBER=' /etc/default/grub; then
    sed -i 's/^GRUB_DISABLE_OS_PROBER=.*/GRUB_DISABLE_OS_PROBER=false/' /etc/default/grub
  else
    echo 'GRUB_DISABLE_OS_PROBER=false' >> /etc/default/grub
  fi
  update-grub >/dev/null 2>&1 && ok "GRUB keeps the Windows entry; Debian stays the default (Wake-on-LAN boots into the cluster)"
  timedatectl set-local-rtc 1 --adjust-system-clock 2>/dev/null && ok "clock uses local time like Windows"
fi

# ---------------------------------------------------------------- node.json
step "node.json"
CPU=$(lscpu | sed -n 's/^Model name: *//p' | head -1)
RAM_GB=$(awk '/MemTotal/{printf "%.0f", $2/1024/1024}' /proc/meminfo)
GPUN=""
if command -v nvidia-smi >/dev/null && nvidia-smi >/dev/null 2>&1; then
  GPUN=$(nvidia-smi --query-gpu=name,memory.total --format=csv,noheader | head -1)
else
  GPUN=$(lspci 2>/dev/null | sed -n 's/.*VGA compatible controller: //p' | head -1)
fi
OSN=$(. /etc/os-release; echo "$PRETTY_NAME")
json() { printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'; }
cat > /etc/uniq/node.json <<EOF
{
  "name": "$(json "$NAME")",
  "cpu": "$(json "$CPU")",
  "ramGB": $RAM_GB,
  "gpu": "$(json "$GPUN")",
  "os": "$(json "$OSN")",
  "swapGB": $SWAP_GB,
  "wol": "$(json "$WOL")",
  "mac": "$(json "$MAC")",
  "ip": "$(ip -o -4 addr show dev "$IFACE" | awk '{print $4}' | cut -d/ -f1 | head -1)",
  "rpcPorts": "$(echo "$RPC_PORTS" | tr ' ' ',')",
  "head": $([ "$HEAD" = 1 ] && echo true || echo false),
  "llama": "$(cat /var/lib/uniq/llama-rev)",
  "setupAt": "$(date -Iseconds)"
}
EOF
chmod 644 /etc/uniq/node.json
ok "wrote /etc/uniq/node.json"
cat /etc/uniq/node.json

echo
if [ "$REBOOT_NEEDED" = 1 ]; then
  echo "Reboot, then run this script again to finish (the GPU build needs the loaded driver)."
else
  echo "Node $NAME is ready. uniq-core finds it as $NAME.local."
fi
