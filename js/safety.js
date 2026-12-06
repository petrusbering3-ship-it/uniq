/*
 * Uniq safety layer: decides what happens to a command before it runs.
 *
 * Pure functions, no DOM. Loaded by the app as a plain script (window.UniqSafety)
 * and by the tests in Node (module.exports).
 *
 * Verdicts, strongest first:
 *   block        - on the never-run list. Never runs, in any mode.
 *   root-confirm - touches the protected root (/ and its system folders, or
 *                  Windows System32). Needs two separate yeses, in every mode.
 *   ask          - needs one approval card.
 *   run          - runs without asking.
 *
 * The matching is a heuristic over the command text. It is a seatbelt for an
 * AI that proposes commands, not a sandbox against someone trying to sneak past it.
 */
(function (root) {
  'use strict';

  var MODES = ['ask', 'auto', 'bypass'];

  // Never run, whatever the mode. Each entry: [regex source, reason].
  var DEFAULT_NEVER = [
    [':\\(\\)\\s*\\{\\s*:\\s*\\|\\s*:\\s*&\\s*\\}\\s*;\\s*:', 'Fork bomb: freezes the machine'],
    ['\\bmkfs(\\.\\w+)?\\b', 'Formats a disk'],
    ['\\bdd\\b[^\\n]*\\bof=\\/dev\\/(sd|nvme|hd|vd|mmcblk)', 'Writes raw data over a whole disk'],
    ['>\\s*\\/dev\\/(sd|nvme|hd|vd)[a-z0-9]*\\b', 'Overwrites a whole disk'],
    ['\\bformat\\s+[a-z]:', 'Formats a Windows drive'],
    ['\\bdiskpart\\b', 'Repartitions Windows disks'],
    ['\\bwipefs\\b', 'Erases disk signatures'],
    ['\\bshred\\b[^\\n]*\\/dev\\/', 'Shreds a whole disk'],
    ['\\bbcdedit\\b', 'Changes the Windows boot setup']
  ];

  // Linux: "/" itself and the system folders directly under it.
  // Home folders, /tmp, /mnt and /media are not protected.
  var LINUX_PROTECTED = ['bin', 'boot', 'dev', 'etc', 'lib', 'lib32', 'lib64', 'libx32',
    'proc', 'root', 'sbin', 'sys', 'usr', 'var', 'snap', 'srv', 'opt'];

  // Commands that only look and never change anything.
  var READ_ONLY = ['ls', 'dir', 'cat', 'type', 'head', 'tail', 'less', 'more', 'grep', 'rg', 'find',
    'pwd', 'echo', 'whoami', 'id', 'uname', 'hostname', 'date', 'df', 'du', 'free', 'uptime',
    'ps', 'top', 'htop', 'stat', 'file', 'wc', 'sort', 'uniq', 'diff', 'which', 'where',
    'lscpu', 'lsblk', 'ip', 'ifconfig', 'ipconfig', 'ping', 'traceroute', 'tracert', 'dig',
    'nslookup', 'whois', 'nvidia-smi', 'sensors', 'journalctl', 'history', 'tree', 'get-childitem',
    'get-content', 'get-process', 'test', 'true', 'cd', 'python', 'python3', 'node', 'go', 'cargo',
    'npm', 'pip', 'restic', 'git'];

  // Risky: asked about in Auto mode. [regex source, reason].
  var RISKY = [
    ['(^|[\\s;&|(])(sudo|doas|su)\\b', 'Runs as administrator'],
    ['(^|[\\s;&|(])(rm|rmdir|del|erase|rd|remove-item|unlink|trash)\\b', 'Deletes files'],
    ['(^|[\\s;&|(])(mv|move|ren|rename)\\b', 'Moves or renames files'],
    ['\\b(chmod|chown|chgrp|icacls|takeown|attrib)\\b', 'Changes permissions'],
    ['\\bgit\\s+push\\b[^\\n]*(--force|-f\\b|--force-with-lease)', 'Force-pushes and rewrites shared history'],
    ['\\bgit\\s+(reset\\s+--hard|clean\\s+-[a-z]*f|checkout\\s+--\\s|restore\\b|branch\\s+-D)', 'Throws away work'],
    ['\\bgit\\s+push\\b', 'Publishes commits'],
    ['\\b(drop|truncate)\\s+(table|database|schema)\\b', 'Deletes database data'],
    ['\\bdelete\\s+from\\b', 'Deletes database rows'],
    ['\\b(shutdown|reboot|poweroff|halt|restart-computer|stop-computer)\\b', 'Turns a machine off'],
    ['\\b(kill|killall|pkill|taskkill|stop-process)\\b', 'Stops running programs'],
    ['\\b(systemctl|service|sc)\\s+(stop|disable|mask|delete)\\b', 'Stops system services'],
    ['\\b(curl|wget|iwr|invoke-webrequest)\\b[^\\n]*\\|\\s*(sh|bash|zsh|iex|powershell|python3?)\\b', 'Runs a script straight from the internet'],
    ['\\b(apt|apt-get|dnf|yum|pacman|winget|choco|brew|snap)\\s+(install|remove|purge|upgrade|uninstall)\\b', 'Installs or removes software'],
    ['\\bpip3?\\s+(install|uninstall)\\b', 'Installs or removes Python packages'],
    ['\\bnpm\\s+(install|uninstall|i|publish)\\b', 'Installs, removes or publishes npm packages'],
    ['\\b(crontab\\s+-r|reg\\s+(add|delete)|set-itemproperty|new-itemproperty)\\b', 'Changes system settings'],
    ['\\b(iptables|ufw|nft|netsh)\\b', 'Changes the firewall or network'],
    ['\\b(hydra|medusa|ncrack|john|hashcat|crackmapexec|netexec)\\b', 'Attacks passwords'],
    ['\\b(sqlmap|msfconsole|msfvenom|metasploit|responder|bettercap|ettercap|aireplay-ng|mdk4)\\b', 'Runs an exploit or attack tool'],
    ['\\bnmap\\b[^\\n]*(--script|-A\\b|-sU|-T5|--script-args)', 'Runs an intrusive scan'],
    ['\\b(nikto|gobuster|ffuf|feroxbuster|dirb|wfuzz|wpscan)\\b', 'Hammers a web server with requests'],
    ['(^|[^<])>\\s*[^&\\s|]', 'Overwrites a file'],
    ['\\bsed\\s+-i\\b', 'Edits files in place'],
    ['\\btee\\b', 'Writes to a file'],
    ['\\b(truncate|fallocate)\\b', 'Changes file sizes'],
    ['\\bdocker\\s+(rm|rmi|system\\s+prune|volume\\s+rm)\\b', 'Deletes containers or data'],
    ['\\bmigrate\\b', 'Runs a database migration'],
    ['(^|[\\s;&|(])(python3?|node|perl|ruby)\\s+(-c|-e|[^-\\s])', 'Runs a script or inline code'],
    ['\\bfind\\b[^\\n]*\\s-delete\\b', 'Deletes files'],
    ['\\b(npm|pnpm|yarn)\\s+(run|exec|start|test)\\b|\\b(go|cargo)\\s+run\\b', 'Runs a project\'s scripts']
  ];

  function compile(list) {
    return list.map(function (e) { return { re: new RegExp(e[0], 'i'), reason: e[1], source: e[0] }; });
  }

  // Split a command line into tokens, honouring simple quotes.
  function tokenize(cmd) {
    var out = [];
    var re = /"([^"]*)"|'([^']*)'|(\S+)/g;
    var m;
    while ((m = re.exec(cmd)) !== null) out.push(m[1] !== undefined ? m[1] : m[2] !== undefined ? m[2] : m[3]);
    return out;
  }

  // Tokens may glue paths to operators ("/etc;" or ">/etc/x"); peel those off.
  function pathCandidates(cmd) {
    var cands = [];
    tokenize(cmd).forEach(function (t) {
      t.split(/[;&|()<>]+|=/).forEach(function (p) { if (p) cands.push(p); });
    });
    return cands;
  }

  function normalizeWinPath(p) {
    return p.replace(/\//g, '\\').replace(/\\+/g, '\\').toLowerCase();
  }

  // Returns a reason string if the path is inside a protected root, else null.
  function protectedPathReason(p, linuxProtected) {
    if (!p) return null;
    var raw = p.replace(/^["']|["']$/g, '');
    // Windows System32, written any way: C:\Windows\System32, c:/windows/system32,
    // %SystemRoot%\System32, %windir%\system32, \Windows\System32, $env:windir\System32
    var w = normalizeWinPath(raw);
    if (/(^|\\)(%systemroot%|%windir%|\$env:windir|\$env:systemroot|[a-z]:\\windows|\\windows|windows)\\(system32|syswow64|sysnative)(\\|$)/.test(w)) {
      return 'Windows System32';
    }
    // Linux root. Only absolute paths count, plus "/" itself and globs like "/*".
    if (raw.charAt(0) !== '/') return null;
    var clean = raw.replace(/\/+/g, '/');
    if (clean === '/' || clean === '/*' || clean === '/.' || clean === '/..' || /^\/\.\.?\//.test(clean)) return 'the / root folder';
    var first = clean.split('/')[1];
    if (first === '*' || first === '.*') return 'the / root folder';
    if (linuxProtected.indexOf(first) !== -1) return '/' + first + ' (part of the / root folder)';
    return null;
  }

  function firstWord(segment) {
    var t = tokenize(segment.trim());
    while (t.length && /^[A-Za-z_][A-Za-z0-9_]*=/.test(t[0])) t.shift(); // FOO=bar cmd
    return t.length ? t[0].toLowerCase().replace(/^.*[\\/]/, '').replace(/\.exe$/, '') : '';
  }

  function splitSegments(cmd) {
    return cmd.split(/&&|\|\||[;|\n]/).map(function (s) { return s.trim(); }).filter(Boolean);
  }

  /*
   * classify(command, options) -> {
   *   verdict: 'block' | 'root-confirm' | 'ask' | 'run',
   *   reasons: [string], risky: bool, rootReason: string|null, blockedBy: string|null
   * }
   * options.mode: 'ask' | 'auto' | 'bypass' (default 'ask')
   * options.never: custom never-run list ([regex source, reason] pairs)
   * options.allowAlways: list of exact commands the user chose "Always allow" for
   */
  function classify(command, options) {
    options = options || {};
    var mode = MODES.indexOf(options.mode) === -1 ? 'ask' : options.mode;
    var cmd = String(command == null ? '' : command).trim();
    var result = { verdict: 'run', reasons: [], risky: false, rootReason: null, blockedBy: null, mode: mode };
    if (!cmd) { result.verdict = 'block'; result.blockedBy = 'empty'; result.reasons.push('Empty command'); return result; }

    var never = compile(options.never || DEFAULT_NEVER);
    for (var i = 0; i < never.length; i++) {
      if (never[i].re.test(cmd)) {
        result.verdict = 'block';
        result.blockedBy = never[i].source;
        result.reasons.push(never[i].reason);
        return result;
      }
    }

    var linuxProtected = options.linuxProtected || LINUX_PROTECTED;
    var cands = pathCandidates(cmd);
    for (var j = 0; j < cands.length; j++) {
      var r = protectedPathReason(cands[j], linuxProtected);
      if (r) { result.rootReason = r; break; }
    }

    var risky = compile(RISKY);
    risky.forEach(function (rule) {
      if (rule.re.test(cmd) && result.reasons.indexOf(rule.reason) === -1) result.reasons.push(rule.reason);
    });
    // Anything that is not on the read-only list is treated as risky too, so an
    // unknown program never slips through Auto mode silently.
    var unknown = splitSegments(cmd).filter(function (seg) {
      var w = firstWord(seg);
      return w && READ_ONLY.indexOf(w) === -1;
    }).map(firstWord);
    if (unknown.length && result.reasons.length === 0) {
      var known = unknown.filter(function (w) { return ['nmap', 'curl', 'wget', 'ssh', 'scp', 'nc', 'netcat'].indexOf(w) !== -1; });
      result.reasons.push(known.length ? 'Reaches other machines on the network (' + known[0] + ')' : 'Runs a program Uniq has no rule for (' + unknown[0] + ')');
    }
    result.risky = result.reasons.length > 0;

    if (result.rootReason) {
      result.verdict = 'root-confirm';
      result.reasons.unshift('Touches ' + result.rootReason);
      return result;
    }

    var always = options.allowAlways || [];
    if (always.indexOf(cmd) !== -1) { result.verdict = 'run'; result.reasons.push('You chose Always allow for this command'); return result; }

    if (mode === 'ask') result.verdict = 'ask';
    else if (mode === 'auto') result.verdict = result.risky ? 'ask' : 'run';
    else result.verdict = 'run';
    return result;
  }

  /*
   * Root access needs two yeses in two separate menus. This tracks one request.
   * The grant covers this one command only, and expires.
   */
  function RootGate(command, now) {
    this.command = command;
    this.step = 0;           // 0 = nothing yet, 1 = first yes, 2 = granted
    this.createdAt = now == null ? Date.now() : now;
    this.firstMenu = null;
  }
  RootGate.prototype.yes = function (menuId, now) {
    now = now == null ? Date.now() : now;
    if (this.step === 2) return this.step;
    if (now - this.createdAt > 120000) { this.step = -1; return this.step; } // 2 min to answer
    if (this.step === 0) { this.step = 1; this.firstMenu = menuId; return this.step; }
    if (this.step === 1) {
      // The second yes must come from a different menu.
      if (menuId === this.firstMenu) return this.step;
      this.step = 2;
    }
    return this.step;
  };
  RootGate.prototype.no = function () { this.step = -1; return this.step; };
  RootGate.prototype.granted = function () { return this.step === 2; };

  var api = {
    MODES: MODES,
    DEFAULT_NEVER: DEFAULT_NEVER,
    LINUX_PROTECTED: LINUX_PROTECTED,
    classify: classify,
    protectedPathReason: function (p) { return protectedPathReason(p, LINUX_PROTECTED); },
    tokenize: tokenize,
    RootGate: RootGate
  };

  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.UniqSafety = api;
})(typeof window !== 'undefined' ? window : this);
