/*
 * Uniq app state: chats, memory, files and settings, saved in localStorage.
 * Everything here is demo data until the cluster is connected.
 */
(function () {
  'use strict';
  var KEY = 'uniq.state.v1';
  var DAY = 86400000;

  function uid(p) { return (p || 'id') + '-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 7); }

  function seed() {
    var now = Date.now();
    var ago = function (d, h) { return now - d * DAY - (h || 0) * 3600000; };

    var chats = [
      {
        id: 'c-swap', title: 'Why is the box swapping?', kind: 'chat', created: ago(0, 2), updated: ago(0, 2),
        messages: [
          { id: 'm1', role: 'user', created: ago(0, 2), text: 'The box keeps swapping when the big model runs. Why?' },
          { id: 'm2', role: 'assistant', created: ago(0, 2), blocks: [
            { type: 'text', text: 'It is out of RAM. The box holds 9 of the model\'s layers, and with the chat history that is about 1.4 GB more than it has free, so Linux pushes the rest to disk.\n\nTwo fixes, best first:\n1. Move 2 layers from the box to the PC. The PC has 3 GB free.\n2. Compress the chat memory to 8-bit (`--cache-type-k q8_0`). That frees about 0.8 GB on every machine.' },
            { type: 'terminal', machine: 'box', how: 'Ran automatically', lines: [
              { t: 'uniq@box:~$ free -h', c: 'prompt' },
              { t: '               total        used        free      shared  buff/cache   available' },
              { t: 'Mem:            15Gi        14Gi       212Mi       1.0Mi       804Mi       488Mi' },
              { t: 'Swap:          3.0Gi       1.4Gi       1.6Gi', c: 'warn' }
            ] },
            { type: 'remembered', nodeId: 'f-swap', label: 'The box runs out of RAM with 9 layers' }
          ] }
        ]
      },
      {
        id: 'c-backup', title: 'Refactor nightly backup script', kind: 'agent', created: ago(0, 5), updated: ago(0, 5),
        messages: [
          { id: 'm1', role: 'user', created: ago(0, 5), text: 'Switch backup.sh from tar to restic and keep 14 daily snapshots. Then test a restore.' },
          { id: 'm2', role: 'assistant', created: ago(0, 5), blocks: [
            { type: 'steps', items: [{ text: 'Read backup.sh and crontab', status: 'done' }, { text: 'Changed backup.sh and backup.env', status: 'done' }, { text: 'Test a restore', status: 'done' }] },
            { type: 'text', text: 'I swapped the tar loop for restic and moved the folder list into `backup.env`, so you can change it without touching the script.' },
            { type: 'diff', file: '~/scripts/backup.sh', undone: false, lines: [
              { n: 12, op: ' ', t: 'BACKUP_ROOT=/mnt/vault' },
              { n: 13, op: '-', t: 'for d in home etc srv; do' },
              { n: 14, op: '-', t: '  tar czf $BACKUP_ROOT/$d-$(date +%F).tgz /$d' },
              { n: 13, op: '+', t: 'for d in "${DIRS[@]}"; do' },
              { n: 14, op: '+', t: '  restic -r "$BACKUP_ROOT" backup "/$d" --tag nightly' },
              { n: 15, op: ' ', t: 'done' },
              { n: 16, op: '+', t: 'restic -r "$BACKUP_ROOT" forget --keep-daily 14 --prune' }
            ] },
            { type: 'terminal', machine: 'pc', how: 'Ran automatically', lines: [
              { t: 'uniq@pc:~/scripts$ restic -r /mnt/vault snapshots --latest 3', c: 'prompt' },
              { t: 'ID        Time                 Host  Tags' },
              { t: '4f1a9c2e  ' + new Date(ago(0)).toISOString().slice(0, 10) + ' 03:00:12  pc    nightly' },
              { t: 'b27e0d91  ' + new Date(ago(1)).toISOString().slice(0, 10) + ' 03:00:09  pc    nightly' }
            ] },
            { type: 'text', text: 'Done. A restore of `/home/notes` into `/tmp/restore-test` matched the original, 214 of 214 files. Not tested: a restore after a full disk failure.' }
          ] }
        ]
      },
      {
        id: 'c-nmap', title: 'nmap sweep of the lab VLAN', kind: 'pentest', scope: '192.168.50.0/24', created: ago(1, 3), updated: ago(1, 3),
        messages: [
          { id: 'm1', role: 'user', created: ago(1, 3), text: 'Scan my lab VLAN and tell me what is exposed.' },
          { id: 'm2', role: 'assistant', created: ago(1, 3), blocks: [
            { type: 'steps', items: [{ text: 'Find live hosts', status: 'done' }, { text: 'Scan open ports and services', status: 'done' }, { text: 'Try default logins on the router', status: 'waiting' }] },
            { type: 'terminal', machine: 'laptop', how: 'You approved', lines: [
              { t: 'uniq@laptop:~$ nmap -sV 192.168.50.0/24', c: 'prompt' },
              { t: 'Nmap scan report for router.lab (192.168.50.1)' },
              { t: '22/tcp   open  ssh      OpenSSH 7.4 (old)', c: 'warn' },
              { t: '23/tcp   open  telnet   BusyBox telnetd', c: 'bad' },
              { t: '80/tcp   open  http     lighttpd 1.4.35' },
              { t: 'Nmap scan report for nas.lab (192.168.50.20)' },
              { t: '445/tcp  open  smb      Samba 4.9 (SMBv1 on)', c: 'bad' },
              { t: '8080/tcp open  http     Jenkins 2.150' }
            ] },
            { type: 'findings', items: [
              { sev: 'high', title: 'Telnet open on the router', detail: '192.168.50.1:23. Logins travel in clear text.' },
              { sev: 'high', title: 'SMBv1 enabled on the NAS', detail: '192.168.50.20:445. SMBv1 is what WannaCry spread through.' },
              { sev: 'medium', title: 'Old Jenkins with no login wall', detail: '192.168.50.20:8080. Version 2.150 has known RCE bugs.' },
              { sev: 'low', title: 'OpenSSH 7.4', detail: '192.168.50.1:22. Old, but no easy exploit.' },
              { sev: 'info', title: '6 live hosts', detail: 'router, nas, 3 phones, 1 printer' }
            ] }
          ] }
        ]
      },
      {
        id: 'c-router', title: 'Router firmware audit', kind: 'pentest', scope: '192.168.50.1', created: ago(2, 6), updated: ago(2, 6),
        messages: [
          { id: 'm1', role: 'user', created: ago(2, 6), text: 'Is the router firmware out of date?' },
          { id: 'm2', role: 'assistant', created: ago(2, 6), blocks: [{ type: 'text', text: 'Probably. The web UI reports lighttpd 1.4.35, which shipped around 2014, so the firmware is likely years old. I can\'t confirm the vendor\'s latest version offline; check the vendor\'s support page for your model.' }] }
        ]
      },
      {
        id: 'c-rust', title: 'Rust lifetimes, again', kind: 'chat', created: ago(4, 1), updated: ago(4, 1),
        messages: [
          { id: 'm1', role: 'user', created: ago(4, 1), text: 'Why does this need a lifetime: fn first(a: &str, b: &str) -> &str' },
          { id: 'm2', role: 'assistant', created: ago(4, 1), blocks: [{ type: 'text', text: 'Because the compiler can\'t tell which input the returned reference borrows from. Write `fn first<\'a>(a: &\'a str, b: &\'a str) -> &\'a str` to say the result lives as long as the shorter of the two.' }] }
        ]
      }
    ];

    var N = function (id, label, type, desc, details) { return { id: id, label: label, type: type, desc: desc, details: details || {}, learned: ago(Math.floor(Math.random() * 10)) }; };
    var memory = {
      nodes: [
        N('you', 'You', 'you', 'The person Uniq works for.', { Languages: 'English, Danish' }),
        N('pc', 'PC', 'machine', 'Main AI machine: the GPU and most of the model.', { CPU: 'i5-10400F', RAM: '16 GB DDR4', GPU: 'RTX 2060, 6 GB', OS: 'Windows 11' }),
        N('box', 'box', 'machine', 'ThinkPad box. Lends its RAM to the model.', { OS: 'Debian (no desktop)', Role: 'RAM donor' }),
        N('laptop', 'laptop', 'machine', 'AI laptop. Lends its RAM; runs the small model when the PC is busy.', { OS: 'Debian (no desktop)', Role: 'RAM donor' }),
        N('mgmt', 'control laptop', 'machine', 'The laptop running this app.', { OS: 'Windows 11' }),
        N('model', 'Qwen 27B', 'topic', 'The big model. Runs when the PC is free.', { File: 'Huihui-Qwen3.8-27B-abliterated', Quant: 'Q4_K_M (planned)' }),
        N('small', 'small model', 'topic', 'The fallback model on the box and laptop while the PC is gaming.'),
        N('uniq', 'Uniq', 'project', 'This app: chat, agent and pentest on your own machines.'),
        N('fable', 'Fable Buddy', 'project', 'Pixel-art desktop companion written in Go.'),
        N('playbook', 'Quality playbook', 'topic', 'Your rules for answers: answer first, never guess, run it before saying it works.'),
        N('pentest', 'Pentesting', 'topic', 'Security testing with Kali tools in WSL.'),
        N('kali', 'Kali (WSL)', 'topic', 'Where the hacking tools run, on the control laptop.'),
        N('p-short', 'Prefers short answers', 'preference', 'Blunt and short; more detail only when asked.'),
        N('p-ask', 'Ask before risky steps', 'preference', 'Approval cards for anything that deletes or attacks.'),
        N('f-root', 'Two yeses for / and System32', 'fact', 'Root access needs a yes in two separate menus.'),
        N('f-spill', '3 GB SSD spillover', 'fact', 'Last-resort swap if the model does not fit in RAM.'),
        N('f-swap', 'The box runs out of RAM with 9 layers', 'fact', 'Learned while debugging swapping.'),
        N('f-ram', 'RAM upgrade on hold', 'fact', '16 GB more for the PC is the best upgrade; measuring first.'),
        N('go', 'Go', 'topic', 'Language Fable Buddy is written in.'),
        N('rust', 'Rust', 'topic', 'Asked about lifetimes.'),
        N('restic', 'restic backups', 'topic', 'Nightly snapshots, 14 kept.'),
        N('lab', 'Lab VLAN', 'topic', '192.168.50.0/24, your test network.')
      ],
      links: [
        ['you', 'pc', 'owns'], ['you', 'box', 'owns'], ['you', 'laptop', 'owns'], ['you', 'mgmt', 'uses'],
        ['pc', 'model', 'runs'], ['box', 'model', 'helps run'], ['laptop', 'model', 'helps run'], ['box', 'small', 'runs'], ['laptop', 'small', 'runs'],
        ['mgmt', 'uniq', 'runs'], ['uniq', 'model', 'talks to'], ['uniq', 'playbook', 'follows'], ['you', 'uniq', 'building'], ['you', 'fable', 'made'],
        ['fable', 'go', 'written in'], ['you', 'pentest', 'does'], ['pentest', 'kali', 'uses'], ['kali', 'mgmt', 'lives on'], ['pentest', 'lab', 'target'],
        ['you', 'p-short', 'prefers'], ['you', 'p-ask', 'prefers'], ['uniq', 'f-root', 'rule'], ['pc', 'f-spill', 'setting'], ['box', 'f-swap', ''],
        ['pc', 'f-ram', ''], ['you', 'rust', 'learning'], ['pc', 'restic', 'backs up'], ['uniq', 'p-ask', '']
      ].map(function (l) { return { source: l[0], target: l[1], label: l[2] }; })
    };

    var files = [
      { id: 'f1', name: 'backup.sh', type: 'Shell script', size: 2140, chat: 'c-backup', read: true, added: ago(0, 5) },
      { id: 'f2', name: 'nmap-lab.xml', type: 'Scan results', size: 48211, chat: 'c-nmap', read: true, added: ago(1, 3) },
      { id: 'f3', name: 'quality-playbook.md', type: 'Markdown', size: 61320, chat: null, read: true, added: ago(3) },
      { id: 'f4', name: 'router-config.txt', type: 'Text', size: 9033, chat: 'c-router', read: false, added: ago(2, 6) },
      { id: 'f5', name: 'buddy.go', type: 'Go source', size: 30411, chat: null, read: false, added: ago(5) }
    ];

    return {
      version: 1,
      mode: 'auto',
      sound: true,
      allowAlways: [],
      never: null, // null = the built-in list
      settings: { wallpaper: 0.5, animations: true, autoSwitch: true, pcInUse: false, spilloverGB: 3, think: false, rightPanel: false, learn: false, lastChatFilter: 'all', lastCategory: 'chats', coreUrl: 'http://127.0.0.1:7777', coreToken: '' },
      chats: chats,
      memory: memory,
      files: files
    };
  }

  var state, saveTimer = 0, listeners = [];

  function load() {
    var raw = null;
    try { raw = localStorage.getItem(KEY); } catch (e) { /* storage blocked */ }
    if (!raw) { state = seed(); return { fresh: true }; }
    try {
      var s = JSON.parse(raw);
      if (!s || s.version !== 1 || !Array.isArray(s.chats) || !s.memory || !Array.isArray(s.files)) throw new Error('bad shape');
      var d = seed();
      s.settings = Object.assign({}, d.settings, s.settings || {});
      if (['ask', 'auto', 'bypass'].indexOf(s.mode) === -1) s.mode = 'auto';
      s.allowAlways = Array.isArray(s.allowAlways) ? s.allowAlways : [];
      state = s;
      return { fresh: false };
    } catch (e) {
      try { localStorage.setItem(KEY + '.corrupt', raw); } catch (e2) { /* ignore */ }
      state = seed();
      return { fresh: true, recovered: true };
    }
  }

  function saveNow() {
    clearTimeout(saveTimer);
    try { localStorage.setItem(KEY, JSON.stringify(state)); return true; }
    catch (e) { emit('save-error', e); return false; }
  }
  function save() { clearTimeout(saveTimer); saveTimer = setTimeout(saveNow, 250); }
  function emit(ev, data) { listeners.forEach(function (l) { l(ev, data); }); }

  window.UniqStore = {
    KEY: KEY,
    uid: uid,
    load: load,
    get: function () { return state; },
    save: save,
    saveNow: saveNow,
    on: function (fn) { listeners.push(fn); },
    reset: function () { state = seed(); saveNow(); },
    chat: function (id) { return state.chats.filter(function (c) { return c.id === id; })[0] || null; },
    seed: seed
  };
})();
