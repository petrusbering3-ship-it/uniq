/*
 * Uniq app: ties the store, safety layer, 3D graph and wallpaper into one UI.
 * No framework. A tiny hash router swaps screens into #content and the composer.
 *
 * The AI here is a local stand-in: it streams canned answers and runs proposed
 * commands through UniqSafety so the approval / block / root-confirm flow is real
 * and testable before the cluster exists.
 */
(function () {
  'use strict';
  var S = window.UniqStore, Safety = window.UniqSafety, WP = window.UniqWallpaper, Core = window.UniqCore;
  var $ = function (s, r) { return (r || document).querySelector(s); };
  var state;

  // ---- small helpers ----
  function el(tag, attrs, kids) {
    var e = document.createElement(tag);
    if (attrs) Object.keys(attrs).forEach(function (k) {
      if (k === 'class') e.className = attrs[k];
      else if (k === 'html') e.innerHTML = attrs[k];
      else if (k === 'text') e.textContent = attrs[k];
      else if (k.slice(0, 2) === 'on' && typeof attrs[k] === 'function') e.addEventListener(k.slice(2), attrs[k]);
      else if (attrs[k] != null && attrs[k] !== false) e.setAttribute(k, attrs[k] === true ? '' : attrs[k]);
    });
    (Array.isArray(kids) ? kids : kids != null ? [kids] : []).forEach(function (k) {
      if (k == null) return;
      e.appendChild(typeof k === 'string' ? document.createTextNode(k) : k);
    });
    return e;
  }
  function clear(n) { while (n && n.firstChild) n.removeChild(n.firstChild); return n; }
  function esc(s) { return String(s == null ? '' : s).replace(/[&<>"]/g, function (c) { return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]; }); }
  function fmtBytes(n) { if (n < 1024) return n + ' B'; if (n < 1048576) return (n / 1024).toFixed(1) + ' KB'; return (n / 1048576).toFixed(1) + ' MB'; }
  function ago(ts) {
    var d = Date.now() - ts, m = 60000, h = 3600000, day = 86400000;
    if (d < m) return 'just now';
    if (d < h) return Math.floor(d / m) + 'm ago';
    if (d < day) return Math.floor(d / h) + 'h ago';
    if (d < 7 * day) return Math.floor(d / day) + 'd ago';
    return new Date(ts).toLocaleDateString();
  }
  function dayLabel(ts) {
    var t = new Date(ts); t.setHours(0, 0, 0, 0);
    var today = new Date(); today.setHours(0, 0, 0, 0);
    var diff = Math.round((today - t) / 86400000);
    if (diff <= 0) return 'today';
    if (diff === 1) return 'yesterday';
    if (diff < 7) return diff + ' days ago';
    return new Date(ts).toLocaleDateString(undefined, { month: 'short', day: 'numeric' });
  }

  // simple safe markdown-ish: paragraphs, `code`, **bold**, 1. / - lists
  function renderText(t) {
    var wrap = el('div');
    String(t).split(/\n{2,}/).forEach(function (blockRaw) {
      var block = blockRaw.replace(/\n/g, '\n');
      var lines = block.split('\n');
      var isOl = lines.every(function (l) { return /^\s*\d+\.\s/.test(l) || !l.trim(); });
      var isUl = lines.every(function (l) { return /^\s*[-*]\s/.test(l) || !l.trim(); });
      if (isOl && lines.some(function (l) { return l.trim(); })) {
        var ol = el('ol');
        lines.forEach(function (l) { if (l.trim()) ol.appendChild(el('li', { html: inline(l.replace(/^\s*\d+\.\s/, '')) })); });
        wrap.appendChild(ol);
      } else if (isUl && lines.some(function (l) { return l.trim(); })) {
        var ul = el('ul');
        lines.forEach(function (l) { if (l.trim()) ul.appendChild(el('li', { html: inline(l.replace(/^\s*[-*]\s/, '')) })); });
        wrap.appendChild(ul);
      } else {
        wrap.appendChild(el('p', { html: inline(block) }));
      }
    });
    return wrap;
  }
  function inline(s) {
    return esc(s)
      .replace(/`([^`]+)`/g, '<code>$1</code>')
      .replace(/\*\*([^*]+)\*\*/g, '<b>$1</b>')
      .replace(/\n/g, '<br>');
  }

  // ---- toasts ----
  function toast(msg, opts) {
    opts = opts || {};
    var box = $('#toasts');
    var t = el('div', { class: 'toast' + (opts.bad ? ' bad' : '') });
    t.appendChild(el('span', { text: msg }));
    if (opts.action) t.appendChild(el('button', { text: opts.action, onclick: function () { opts.onAction && opts.onAction(); close(); } }));
    box.appendChild(t);
    var timer = setTimeout(close, opts.ms || 3600);
    function close() { clearTimeout(timer); t.classList.add('leave'); setTimeout(function () { t.remove(); }, 220); }
    t.addEventListener('click', function (e) { if (e.target.tagName !== 'BUTTON') close(); });
    return close;
  }

  // ---- overlays: dialog + root sheet ----
  function dialog(opts) {
    var ov = $('#overlays');
    var scrim = el('div', { class: 'scrim' });
    var d = el('div', { class: 'dialog' + (opts.danger ? ' danger' : ''), role: 'dialog', 'aria-modal': 'true' });
    d.appendChild(el('h2', { text: opts.title }));
    if (opts.body) d.appendChild(typeof opts.body === 'string' ? el('p', { text: opts.body }) : opts.body);
    var actions = el('div', { class: 'actions' });
    (opts.buttons || [{ label: 'OK' }]).forEach(function (b) {
      actions.appendChild(el('button', { class: 'btn ' + (b.kind || ''), text: b.label, onclick: function () { close(); b.onClick && b.onClick(); } }));
    });
    d.appendChild(actions);
    scrim.appendChild(d); ov.appendChild(scrim);
    function close() { scrim.remove(); document.removeEventListener('keydown', onKey); }
    function onKey(e) { if (e.key === 'Escape') close(); }
    scrim.addEventListener('click', function (e) { if (e.target === scrim && !opts.sticky) close(); });
    document.addEventListener('keydown', onKey);
    var f = d.querySelector('button'); f && f.focus();
    return close;
  }

  // ---- model identity (demo cluster) ----
  function machines() {
    if (Core.online && Core.cluster && Core.cluster.nodes) {
      return Core.cluster.nodes.map(function (n) {
        return { id: n.name, name: n.name, status: n.state === 'up' ? 'online' : n.state === 'windows' ? 'windows' : n.state === 'partial' ? 'partial' : 'offline' };
      });
    }
    var pcBusy = state.settings.pcInUse;
    return [
      { id: 'pc', name: 'pc', status: pcBusy ? 'gaming' : 'online' },
      { id: 'box', name: 'box', status: 'online' },
      { id: 'laptop', name: 'laptop', status: pcBusy ? 'online' : 'online' }
    ];
  }
  function activeModel() {
    if (Core.online) {
      var c = Core.cluster || {};
      return { name: c.model || (c.switching ? 'switching…' : 'no model loaded'), note: c.pcInWindows ? 'PC in Windows' : '' };
    }
    return state.settings.pcInUse && state.settings.autoSwitch
      ? { name: 'small model', note: 'PC busy' }
      : { name: 'Qwen 27B', note: '' };
  }

  // =====================================================================
  //  COMPOSER
  // =====================================================================
  var composerText = '';
  var running = null; // the in-flight generation, or null

  function buildComposer(opts) {
    opts = opts || {};
    var wrap = clear($('#composer-wrap'));
    if (opts.hidden) return;
    var composer = el('div', { class: 'composer' });

    // plus menu
    var plus = el('button', { class: 'plus-btn', 'aria-label': 'Add', 'aria-expanded': 'false', 'aria-haspopup': 'menu',
      html: '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M12 5v14M5 12h14"/></svg>' });
    plus.addEventListener('click', function (e) { e.stopPropagation(); togglePlusMenu(composer, plus); });

    var ta = el('textarea', { rows: '1', 'aria-label': 'Message', placeholder: opts.placeholder || 'Ask, or give it a job' });
    ta.value = composerText;
    ta.addEventListener('input', function () { composerText = ta.value; autosize(ta); updateSend(); });
    ta.addEventListener('keydown', function (e) {
      if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); doSend(opts); }
    });

    var mic = el('button', { class: 'icon-btn', 'aria-label': 'Voice input', title: 'Voice input (demo)',
      html: '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><rect x="9" y="2" width="6" height="12" rx="3"/><path d="M5 10a7 7 0 0 0 14 0M12 17v4"/></svg>',
      onclick: function () { toast('Voice input is a later phase (local Whisper).'); } });

    var stop = el('button', { class: 'stop-btn', 'aria-label': 'Stop', disabled: running ? null : true,
      html: '<i></i><span>Stop</span>', onclick: stopRun });

    var send = el('button', { class: 'send-btn', id: 'send-btn', 'aria-label': 'Send',
      html: '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M12 19V5M5 12l7-7 7 7"/></svg>',
      onclick: function () { doSend(opts); } });

    var row = el('div', { class: 'composer-row' }, [plus, ta, mic, stop, send]);

    // attachments row
    var attachRow = el('div', { class: 'attach-row', id: 'attach-row' });

    // foot: mode pill + toggles + context meter
    var modePill = el('button', { class: 'mode-pill', 'aria-label': 'Change mode',
      text: cap(state.mode) + ' mode', onclick: function (e) { e.stopPropagation(); togglePlusMenu(composer, plus, true); } });
    var think = el('button', { class: 'toggle-chip', 'aria-pressed': String(!!state.settings.think), text: 'Think',
      title: 'Show the model\'s reasoning before the answer',
      onclick: function () { state.settings.think = !state.settings.think; think.setAttribute('aria-pressed', String(state.settings.think)); S.save(); } });
    var learn = el('button', { class: 'toggle-chip', 'aria-pressed': String(!!state.settings.learn), text: 'Learn',
      title: 'Explain each step as it works',
      onclick: function () { state.settings.learn = !state.settings.learn; learn.setAttribute('aria-pressed', String(state.settings.learn)); S.save(); } });

    var used = opts.chat ? contextUsed(opts.chat) : 12;
    var meter = el('div', { class: 'ctx-meter' + (used > 90 ? ' full' : used > 70 ? ' warn' : ''), title: 'How full the model\'s memory is' }, [
      el('span', { text: Math.round(used * 1.28) + 'k of 128k' }),
      el('div', { class: 'bar' }, el('i', { style: 'width:' + used + '%' }))
    ]);

    var foot = el('div', { class: 'composer-foot' }, [modePill, think, learn, meter]);
    composer.appendChild(attachRow);
    composer.appendChild(row);
    composer.appendChild(foot);
    wrap.appendChild(composer);

    // drag & drop files
    composer.addEventListener('dragover', function (e) { e.preventDefault(); composer.classList.add('drop'); });
    composer.addEventListener('dragleave', function () { composer.classList.remove('drop'); });
    composer.addEventListener('drop', function (e) {
      e.preventDefault(); composer.classList.remove('drop');
      var names = [].map.call(e.dataTransfer.files, function (f) { return f.name; });
      names.forEach(addAttachment);
      if (names.length) toast(names.length + ' file' + (names.length > 1 ? 's' : '') + ' attached (demo: not uploaded)');
    });

    autosize(ta); updateSend();
    if (opts.focus !== false) setTimeout(function () { ta.focus(); }, 30);
  }
  function cap(s) { return s.charAt(0).toUpperCase() + s.slice(1); }
  function autosize(ta) { ta.style.height = 'auto'; ta.style.height = Math.min(220, ta.scrollHeight) + 'px'; }
  function updateSend() { var b = $('#send-btn'); if (b) b.disabled = !composerText.trim() || !!running; }
  var attachments = [];
  function addAttachment(name) {
    attachments.push(name);
    var row = $('#attach-row'); if (!row) return;
    var chip = el('span', { class: 'chip' }, [name,
      el('button', { 'aria-label': 'Remove ' + name, html: '&times;', onclick: function () { attachments = attachments.filter(function (n) { return n !== name; }); chip.remove(); } })]);
    row.appendChild(chip);
  }
  function contextUsed(chat) {
    if (!chat) return 12;
    var n = chat.messages.reduce(function (a, m) { return a + (m.text ? m.text.length : 0) + (m.blocks ? JSON.stringify(m.blocks).length : 0); }, 0);
    return Math.max(6, Math.min(96, Math.round(n / 220)));
  }

  function togglePlusMenu(composer, plus, modeOnly) {
    var existing = composer.querySelector('.menu');
    if (existing) { existing.remove(); plus.setAttribute('aria-expanded', 'false'); return; }
    plus.setAttribute('aria-expanded', 'true');
    var menu = el('div', { class: 'menu', role: 'menu' });
    if (!modeOnly) {
      menu.appendChild(el('button', { class: 'menu-item', role: 'menuitem', html: '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" style="margin-top:2px"><path d="M21 15V5a2 2 0 0 0-2-2H5a2 2 0 0 0-2 2v14l4-4h12a2 2 0 0 0 2-2z"/></svg><span><b>Attach files</b><small>Add files for this message</small></span>',
        onclick: function () { close(); fakePickFiles(); } }));
      menu.appendChild(el('div', { class: 'sep' }));
    }
    menu.appendChild(el('div', { class: 'label', text: 'Mode' }));
    [['ask', 'Ask', 'You approve every command.'],
     ['auto', 'Auto', 'Asks only before risky commands.'],
     ['bypass', 'Bypass', 'Runs everything. Still blocked: the never-run list and the / and System32 guard.']
    ].forEach(function (m) {
      var item = el('button', { class: 'menu-item' + (m[0] === 'bypass' ? ' bypass' : ''), role: 'menuitemradio',
        'aria-checked': String(state.mode === m[0]),
        html: '<span class="dot"></span><span><b>' + m[1] + '</b><small>' + esc(m[2]) + '</small></span>',
        onclick: function () { setMode(m[0]); close(); } });
      menu.appendChild(item);
    });
    composer.appendChild(menu);
    function close() { menu.remove(); plus.setAttribute('aria-expanded', 'false'); document.removeEventListener('click', onDoc); document.removeEventListener('keydown', onKey); }
    function onDoc(e) { if (!menu.contains(e.target) && e.target !== plus) close(); }
    function onKey(e) { if (e.key === 'Escape') close(); }
    setTimeout(function () { document.addEventListener('click', onDoc); document.addEventListener('keydown', onKey); }, 0);
  }
  function fakePickFiles() {
    ['notes.md', 'main.go', 'scan.xml'][Math.floor(Math.random() * 3)].split().forEach(addAttachment);
    toast('Attached a demo file. Real file picking comes with the desktop build.');
  }

  function setMode(mode) {
    if (Safety.MODES.indexOf(mode) === -1) return;
    var apply = function () { state.mode = mode; document.body.dataset.mode = mode; S.save(); renderStatusbar(); buildCurrentComposer(); renderBypassStrip(); };
    if (mode === 'bypass') {
      dialog({
        danger: true, title: 'Turn on Bypass?',
        body: 'Bypass runs every command with no approval card. The never-run list and the two-menu guard on / and System32 still apply, and the pentest scope still applies. Use it only when you are watching.',
        buttons: [{ label: 'Cancel' }, { label: 'Turn on Bypass', kind: 'danger', onClick: apply }]
      });
    } else apply();
  }
  function renderBypassStrip() {
    var main = $('#main');
    var strip = $('#bypass-strip');
    if (state.mode === 'bypass') {
      if (!strip) {
        strip = el('div', { class: 'bypass-strip', id: 'bypass-strip' }, [
          el('span', { html: '&#9888; Bypass is on. Every command runs without asking, including deletes.' }),
          el('button', { class: 'btn', text: 'Switch to Auto', onclick: function () { setMode('auto'); } })
        ]);
        main.insertBefore(strip, $('#body'));
      }
    } else if (strip) strip.remove();
  }

  // =====================================================================
  //  AI STAND-IN (streams a canned reply, runs commands through Safety)
  // =====================================================================
  function stopRun() {
    if (!running) return;
    running.stopped = true;
    clearInterval(running.timer);
    if (running.msg && running.msg.answerId && Core.online) Core.post('/api/chat/stop', { id: running.msg.answerId });
    if (running.abort) running.abort.abort();
    WP && WP.setSpark(0.25);
    var b = $('.stop-btn'); if (b) b.disabled = true;
    $('#top-stop') && ($('#top-stop').hidden = true);
    toast('Stopped.');
    running = null;
    renderStatusbar();
  }

  // Pick a canned response plan from the prompt.
  function planFor(text, kind) {
    var t = text.toLowerCase();
    if (kind === 'pentest' || /\bnmap|scan|port|vuln|exploit|pentest\b/.test(t)) {
      return { kind: 'pentest', reply: 'I\'ll start with a service scan of the authorized target, then summarise what\'s exposed. Nothing beyond the scope list runs.',
        command: 'nmap -sV ' + (currentScope() || '192.168.50.0/24'), why: 'A version scan to see which services are open.' };
    }
    if (/\b(delete|remove|rm |clean|wipe)\b/.test(t)) {
      return { kind: 'agent', reply: 'I can do that. Here\'s the command I\'d run first.', command: 'rm -rf ~/scratch/old-builds', why: 'Removes the old build folder you pointed at.' };
    }
    if (/\b(run|build|test|install|fix|refactor|script|commit|push)\b/.test(t)) {
      return { kind: 'agent', reply: 'Plan: read the file, make the change, run the tests, report back.', command: 'python3 -m pytest -q', why: 'Runs the test suite to check the change.' };
    }
    return { kind: 'chat', reply: cannedChat(t) };
  }
  function currentScope() {
    var c = activeChat(); return c && c.scope ? c.scope : null;
  }
  function cannedChat(t) {
    if (/\bhello|hi|hey|yo\b/.test(t)) return 'Hey. Ask me something, or switch to agent mode and give me a job.';
    if (/\bram|memory|swap|cluster\b/.test(t)) return 'The cluster splits the model across the machines\' RAM. The PC holds the most and the GPU layers; the box and laptop lend the rest. When the PC is gaming, I drop to the small model on the box and laptop so you keep answering.\n\nWant the numbers? Open the cluster view in Settings.';
    if (/\bwho are you|what are you|uniq\b/.test(t)) return 'I\'m Uniq: a local assistant running on your own machines. Chat, an agent that edits files and runs commands, and a pentester for your own lab. Nothing leaves the house.';
    return 'Running locally on your cluster. This is the demo stand-in, so the answer is canned, but the whole flow around it, modes, approvals, memory, is real.';
  }

  function doSend(opts) {
    var text = composerText.trim();
    if (!text || running) return;
    var chat = opts.chat;
    if (!chat) { chat = newChat(opts.kind || 'chat'); }
    // push user message
    chat.messages.push({ id: S.uid('m'), role: 'user', created: Date.now(), text: text, attachments: attachments.slice() });
    chat.updated = Date.now();
    if (chat.messages.length === 1 || chat.title === 'New session') chat.title = text.slice(0, 48) + (text.length > 48 ? '…' : '');
    composerText = ''; attachments = [];
    S.save();
    if (location.hash !== '#/chat/' + chat.id) { location.hash = '#/chat/' + chat.id; }
    else { renderChat(chat); }
    chat.autoSteps = 0;
    syncChat(chat);
    if (Core.online) streamReal(chat);
    else streamReply(chat, planFor(text, chat.kind));
  }

  function streamReply(chat, plan) {
    var msg = { id: S.uid('m'), role: 'assistant', created: Date.now(), blocks: [], streaming: true };
    chat.messages.push(msg);
    var thinking = state.settings.think;
    var queue = [];
    if (thinking) queue.push({ type: 'thinking', text: 'The user asked about "' + chat.title + '". I\'ll answer first, keep it short, and only propose a command if it helps.' });
    queue.push({ type: 'text', text: plan.reply });
    if (plan.command) queue.push({ type: 'command-step', command: plan.command, why: plan.why, kind: plan.kind, scope: chat.scope });

    renderChat(chat);
    WP && WP.setSpark(0.95);
    $('.stop-btn') && ($('.stop-btn').disabled = false);
    var top = $('#top-stop'); if (top) top.hidden = false;
    renderStatusbar();

    var qi = 0, block = null, chars = 0;
    running = { chat: chat, msg: msg, stopped: false };
    running.timer = setInterval(function () {
      if (running.stopped) return;
      if (!block) {
        if (qi >= queue.length) return finish();
        var spec = queue[qi++];
        if (spec.type === 'command-step') { placeCommand(chat, msg, spec); block = null; chars = 0; renderChat(chat, true); return; }
        block = { type: spec.type === 'thinking' ? 'thinking' : 'text', text: '', full: spec.text };
        msg.blocks.push(block); chars = 0;
      }
      chars += 3 + Math.floor(Math.random() * 4);
      block.text = block.full.slice(0, chars);
      if (chars >= block.full.length) { block.text = block.full; block = null; }
      renderChat(chat, true);
    }, 24);

    function finish() {
      clearInterval(running.timer);
      msg.streaming = false;
      // maybe remember something
      if (/\b(remember|save this|husk|gem det)\b/i.test(lastUser(chat))) {
        msg.blocks.push({ type: 'remembered', label: 'Saved to memory', nodeId: null });
      }
      WP && WP.setSpark(0.25);
      $('.stop-btn') && ($('.stop-btn').disabled = true);
      if (top) top.hidden = true;
      running = null;
      chat.updated = Date.now();
      S.save(); renderChat(chat); renderRecent(); renderStatusbar();
    }
  }
  function lastUser(chat) { for (var i = chat.messages.length - 1; i >= 0; i--) if (chat.messages[i].role === 'user') return chat.messages[i].text || ''; return ''; }

  // Decide what happens to a proposed command and render the right block.
  function placeCommand(chat, msg, spec) {
    var machine = spec.machine || (spec.kind === 'pentest' ? 'laptop' : 'pc');
    // pentest scope check first (uniq-core checks it properly when connected)
    if (spec.kind === 'pentest' && !Core.online && !scopeAllows(spec.command, chat)) {
      msg.blocks.push({ type: 'blocked', reason: 'Target is outside this session\'s authorized scope (' + (chat.scope || 'none set') + '). Add it to the scope to run.', command: spec.command });
      return;
    }
    var verdict = Safety.classify(spec.command, { mode: state.mode, allowAlways: state.allowAlways });
    if (verdict.verdict === 'block') {
      msg.blocks.push({ type: 'blocked', reason: verdict.reasons[0] || 'On the never-run list.', command: spec.command });
    } else if (verdict.verdict === 'root-confirm') {
      msg.blocks.push({ type: 'root', command: spec.command, reasons: verdict.reasons, machine: machine, state: 'pending' });
    } else if (verdict.verdict === 'ask') {
      msg.blocks.push({ type: 'approval', command: spec.command, why: spec.why, reasons: verdict.reasons, machine: machine, state: 'pending' });
    } else {
      execBlock(chat, msg, null, spec.command, machine, 'Ran automatically', {});
    }
  }
  function scopeAllows(cmd, chat) {
    if (!chat.scope) return false;
    // crude: does any scope token appear in the command, or is it the scope range?
    var ip = (cmd.match(/\d+\.\d+\.\d+\.\d+(\/\d+)?/) || [])[0];
    if (!ip) return true; // non-network command in a pentest chat (e.g. a report)
    var base = chat.scope.split('/')[0].split('.').slice(0, 3).join('.');
    return ip.indexOf(base) === 0;
  }
  function fakeRun(cmd, machine) {
    var p = 'uniq@' + machine + ':~$ ' + cmd;
    if (/pytest/.test(cmd)) return [{ t: p, c: 'prompt' }, { t: '........' }, { t: '8 passed in 0.42s', c: '' }];
    if (/nmap/.test(cmd)) return [{ t: p, c: 'prompt' }, { t: '22/tcp open ssh' }, { t: '80/tcp open http' }, { t: 'Scan done: 1 host up' }];
    if (/rm /.test(cmd)) return [{ t: p, c: 'prompt' }, { t: 'removed 24 files', c: 'dim' }];
    return [{ t: p, c: 'prompt' }, { t: 'done', c: 'dim' }];
  }

  // =====================================================================
  //  REAL MODEL (uniq-core): streaming answers, real commands, agent loop
  // =====================================================================
  var lastTps = 0;
  var MAX_AUTO_STEPS = 8; // agent steps in a row before it waits for you

  // The chat as the model sees it: command output goes back as a user turn.
  function toLLM(chat) {
    var out = [];
    function push(role, content) {
      if (!content) return;
      var last = out[out.length - 1];
      if (last && last.role === role) last.content += '\n\n' + content; else out.push({ role: role, content: content });
    }
    chat.messages.forEach(function (m) {
      if (m.role === 'user') {
        push('user', (m.text || '') + (m.attachments && m.attachments.length ? '\n[attached: ' + m.attachments.join(', ') + ']' : ''));
        return;
      }
      if (m.streaming) return;
      var said = [], results = [];
      (m.blocks || []).forEach(function (b) {
        if (b.type === 'text') said.push(b.text);
        else if (b.type === 'terminal') {
          var lines = (b.lines || []).filter(function (l) { return l.c !== 'prompt'; }).map(function (l) { return l.t; });
          if (lines.length > 80) lines = lines.slice(0, 20).concat(['… (' + (lines.length - 60) + ' lines cut) …']).concat(lines.slice(-40));
          said.push('```run ' + b.machine + '\n' + b.command + '\n```');
          results.push('[output of `' + b.command + '` on ' + b.machine + (b.exit != null ? ', exit ' + b.exit : '') + ']\n' + lines.join('\n'));
        } else if (b.type === 'approval' || b.type === 'root') {
          if (b.state === 'ran') return; // the terminal block that follows tells the story
          said.push('```run ' + b.machine + '\n' + b.command + '\n```');
          results.push(b.state === 'denied' ? '[the user said no to `' + b.command + '`]' : '[waiting for the user to approve `' + b.command + '`]');
        } else if (b.type === 'blocked' && b.command) {
          said.push('```run\n' + b.command + '\n```');
          results.push('[Uniq refused `' + b.command + '`: ' + b.reason + ']');
        }
      });
      push('assistant', said.join('\n\n'));
      push('user', results.join('\n\n'));
    });
    return out;
  }

  function streamReal(chat) {
    var messages = toLLM(chat);
    var msg = { id: S.uid('m'), role: 'assistant', created: Date.now(), blocks: [], streaming: true };
    msg.answerId = msg.id; // uniq-core writes the answer under this name, so the page can come back to it
    chat.messages.push(msg);
    renderChat(chat);
    followAnswer(chat, msg, { chatId: chat.id, answerId: msg.answerId, kind: chat.kind, scope: chat.scope || '', think: !!state.settings.think, messages: messages });
  }

  // followAnswer streams an answer into msg: a new one (body has messages) or
  // one already being written on uniq-core (body is just {answerId}), from the start.
  function followAnswer(chat, msg, body) {
    WP && WP.setSpark(0.95);
    $('.stop-btn') && ($('.stop-btn').disabled = false);
    var top = $('#top-stop'); if (top) top.hidden = false;
    var ctrl = new AbortController();
    running = { chat: chat, msg: msg, stopped: false, abort: ctrl };
    msg.detached = false;
    renderStatusbar();
    var think = null, text = null, queued = false, serverStopped = false;
    function draw() {
      if (queued) return; queued = true;
      requestAnimationFrame(function () { queued = false; if (activeChat() === chat) renderChat(chat, true); });
    }
    Core.stream('/api/chat', body, function (ev) {
      if (ev.type === 'answer') { msg.blocks = []; think = null; text = null; draw(); } // the whole answer comes again from the start
      else if (ev.type === 'think') { if (!think) { think = { type: 'thinking', text: '' }; msg.blocks.push(think); } think.text += ev.text; draw(); }
      else if (ev.type === 'token') { if (!text) { text = { type: 'text', text: '' }; msg.blocks.push(text); } text.text += ev.text; draw(); }
      else if (ev.type === 'memory') { msg.blocks.push({ type: 'remembered', label: 'Saved to memory', nodeId: ev.entry && ev.entry.id }); draw(); }
      else if (ev.type === 'done') { if (ev.stopped) serverStopped = true; msg.model = ev.model; if (ev.usage && ev.usage.tokens_per_second) lastTps = ev.usage.tokens_per_second; msg.finished = true; }
      else if (ev.type === 'error') { msg.blocks.push({ type: 'error', text: ev.error }); msg.finished = true; draw(); }
    }, ctrl.signal).then(function (r) {
      var stopped = serverStopped || r.aborted || (running && running.msg === msg ? running.stopped : true);
      // the connection dropped mid-answer (phone locked, Wi-Fi blip): uniq-core keeps writing; pick it up later
      if (!stopped && !msg.finished && msg.answerId && (r.status === 0 || r.ok)) {
        msg.detached = true;
        if (running && running.msg === msg) running = null;
        WP && WP.setSpark(0.25);
        $('.stop-btn') && ($('.stop-btn').disabled = true);
        var t0 = $('#top-stop'); if (t0) t0.hidden = true;
        S.save(); renderStatusbar();
        if (!document.hidden) setTimeout(function () { resumeAnswers(); }, 3000);
        return;
      }
      if (!r.ok) msg.blocks.push({ type: 'error', text: (r.data && r.data.error) || 'uniq-core did not answer' });
      msg.streaming = false; msg.detached = false; delete msg.finished;
      var cmd = null;
      if (text && (chat.kind === 'agent' || chat.kind === 'pentest')) {
        var parsed = Core.parseRunBlocks(text.text);
        if (parsed.blocks.length) {
          text.text = parsed.text;
          if (!text.text) msg.blocks.splice(msg.blocks.indexOf(text), 1);
          cmd = parsed.blocks[0];
        }
      }
      if (!msg.blocks.length) msg.blocks.push({ type: 'text', text: stopped ? '(stopped)' : '(no answer)' });
      if (running && running.msg === msg) running = null;
      WP && WP.setSpark(0.25);
      $('.stop-btn') && ($('.stop-btn').disabled = true);
      var t = $('#top-stop'); if (t) t.hidden = true;
      chat.updated = Date.now();
      if (cmd && !stopped) placeCommand(chat, msg, { command: cmd.command, machine: cmd.machine, kind: chat.kind === 'pentest' ? 'pentest' : 'agent', why: '' });
      S.save(); if (activeChat() === chat) renderChat(chat); renderRecent(); renderStatusbar();
      syncChat(chat);
    });
  }

  // resumeAnswers picks up every answer the page lost track of (after a lock, a reload, a crash).
  function resumeAnswers() {
    if (!Core.online || running) return;
    state.chats.some(function (c) {
      return c.messages.some(function (m) {
        if (m.role === 'assistant' && m.streaming && m.answerId) { followAnswer(c, m, { answerId: m.answerId }); return true; }
        return false;
      });
    });
  }

  // tell uniq-core when the page is hidden, so a finished answer becomes a notification
  document.addEventListener('visibilitychange', function () {
    if (!Core.online) return;
    if (running && running.msg && running.msg.answerId) Core.post('/api/chat/away', { id: running.msg.answerId, away: document.hidden });
    if (!document.hidden) resumeAnswers();
  });

  // Run a command (real on uniq-core, simulated in demo mode) and show it as a terminal block.
  function execBlock(chat, m, after, command, machine, how, opts) {
    opts = opts || {};
    var term = { type: 'terminal', machine: machine, how: how, command: command, lines: [] };
    var at = after ? m.blocks.indexOf(after) + 1 : m.blocks.length;
    m.blocks.splice(at, 0, term);
    if (!Core.online) { term.lines = fakeRun(command, machine); S.save(); renderChat(chat, true); return; }
    term.lines.push({ t: 'uniq@' + machine + ':~$ ' + command, c: 'prompt' });
    term.running = true;
    S.save(); renderChat(chat, true);
    var ctrl = new AbortController();
    running = { chat: chat, msg: m, stopped: false, abort: ctrl };
    WP && WP.setSpark(0.7);
    var top = $('#top-stop'); if (top) top.hidden = false;
    var queued = false;
    function draw() { if (queued) return; queued = true; requestAnimationFrame(function () { queued = false; if (activeChat() === chat) renderChat(chat, true); }); }
    Core.stream('/api/run', {
      command: command, machine: machine, mode: state.mode, approved: !!opts.approved, gate: opts.gate || '',
      pentest: chat.kind === 'pentest', scope: chat.scope || '', allowAlways: state.allowAlways
    }, function (ev) {
      if (ev.type === 'line') { term.lines.push({ t: ev.text, c: ev.stream === 'err' ? 'err' : '' }); if (term.lines.length > 3000) term.lines.splice(1, 1000, { t: '… (earlier output cut) …', c: 'dim' }); draw(); }
      else if (ev.type === 'exit') { term.exit = ev.code; term.lines.push({ t: ev.error ? ev.error : 'exit ' + ev.code + ' · ' + (ev.seconds || 0).toFixed(1) + 's', c: ev.code === 0 && !ev.error ? 'dim' : 'err' }); }
    }, ctrl.signal).then(function (r) {
      var stopped = r.aborted || !running || running.abort !== ctrl || running.stopped;
      if (running && running.abort === ctrl) running = null;
      term.running = false;
      WP && WP.setSpark(0.25);
      var t = $('#top-stop'); if (t) t.hidden = true;
      if (!r.ok) {
        // uniq-core said no: show why, as the right kind of card
        var d = r.data || {}, i = m.blocks.indexOf(term);
        var reasons = (d.verdict && d.verdict.reasons && d.verdict.reasons.length) ? d.verdict.reasons : [d.reason || d.error];
        if (d.need === 'approval') m.blocks.splice(i, 1, { type: 'approval', command: command, why: '', reasons: reasons, machine: machine, state: 'pending' });
        else if (d.need === 'root') m.blocks.splice(i, 1, { type: 'root', command: command, reasons: reasons, machine: machine, state: 'pending' });
        else m.blocks.splice(i, 1, { type: 'blocked', reason: d.reason || d.error || 'uniq-core refused', command: command });
        S.save(); renderChat(chat, true); return;
      }
      if (stopped && term.exit == null) term.lines.push({ t: 'stopped', c: 'err' });
      chat.updated = Date.now();
      S.save(); if (activeChat() === chat) renderChat(chat, true); renderStatusbar();
      syncChat(chat);
      // agent loop: hand the output back to the model
      if (!stopped && (chat.kind === 'agent' || chat.kind === 'pentest')) {
        chat.autoSteps = (chat.autoSteps || 0) + 1;
        if (chat.autoSteps <= MAX_AUTO_STEPS) streamReal(chat);
        else toast('Paused after ' + MAX_AUTO_STEPS + ' steps in a row. Reply to let it continue.');
      }
    });
  }

  // Keep uniq-core's copy of the chat current (for search across devices).
  var syncTimers = {};
  function syncChat(chat) {
    if (!Core.online || !chat) return;
    clearTimeout(syncTimers[chat.id]);
    syncTimers[chat.id] = setTimeout(function () {
      Core.put('/api/chats', {
        id: chat.id, title: chat.title, kind: chat.kind, scope: chat.scope || '', updated: chat.updated,
        messages: chat.messages.map(function (m) { return { role: m.role, text: m.role === 'user' ? m.text : plain(m), created: m.created }; })
      });
    }, 600);
  }

  // =====================================================================
  //  CHAT RENDERING
  // =====================================================================
  function activeChat() {
    var m = location.hash.match(/#\/chat\/(.+)$/) || location.hash.match(/#\/pentest\/(.+)$/);
    return m ? S.chat(m[1]) : null;
  }
  function newChat(kind) {
    var c = { id: S.uid('c'), title: 'New session', kind: kind || 'chat', created: Date.now(), updated: Date.now(), messages: [] };
    if (kind === 'pentest') c.scope = '192.168.50.0/24';
    state.chats.unshift(c); S.save(); renderRecent();
    return c;
  }

  function renderChat(chat, keepScroll) {
    if (!chat) return;
    var content = $('#content');
    var atBottom = content.scrollHeight - content.scrollTop - content.clientHeight < 80;
    var inner = clear(content); inner.className = 'content';
    var box = el('div', { class: 'content-inner' });
    var msgs = el('div', { class: 'msgs' });
    chat.messages.forEach(function (m) { msgs.appendChild(renderMessage(chat, m)); });
    box.appendChild(msgs);
    inner.appendChild(box);
    setSessionName(chat.title);
    setBadges(chat);
    if (!keepScroll || atBottom) content.scrollTop = content.scrollHeight;
  }

  function renderMessage(chat, m) {
    if (m.role === 'user') {
      var wrap = el('div', { class: 'msg msg-user-wrap' });
      wrap.appendChild(el('div', { class: 'msg-user', text: m.text }));
      if (m.attachments && m.attachments.length) {
        var chips = el('div', { class: 'chips' });
        m.attachments.forEach(function (a) { chips.appendChild(el('span', { class: 'chip', text: a })); });
        wrap.appendChild(chips);
      }
      return wrap;
    }
    var msg = el('div', { class: 'msg' });
    var body = el('div', { class: 'msg-assistant' });
    (m.blocks || []).forEach(function (b) { body.appendChild(renderBlock(chat, m, b)); });
    if (m.streaming && (!m.blocks.length || m.blocks[m.blocks.length - 1].type === 'text' || m.blocks[m.blocks.length - 1].type === 'thinking')) {
      var last = body.lastChild; (last || body).appendChild(el('span', { class: 'cursor' }));
    }
    msg.appendChild(body);
    if (!m.streaming) {
      msg.appendChild(el('div', { class: 'msg-tools' }, [
        iconBtn('copy', 'Copy', function () { copyText(plain(m)); toast('Copied'); }),
        iconBtn('redo', 'Regenerate', function () { regenerate(chat, m); }),
        iconBtn('branch', 'Branch from here', function () { branchFrom(chat, m); })
      ]));
    }
    return msg;
  }
  function plain(m) { return (m.blocks || []).map(function (b) { return b.type === 'text' ? b.text : b.command || ''; }).join('\n'); }

  function renderBlock(chat, m, b) {
    switch (b.type) {
      case 'text': return renderText(b.text);
      case 'thinking':
        var d = el('details', { class: 'thinking', open: true });
        d.appendChild(el('summary', { text: 'Thinking' }));
        d.appendChild(el('div', { text: b.text }));
        return d;
      case 'steps':
        var s = el('div', { class: 'steps' });
        b.items.forEach(function (it) {
          s.appendChild(el('div', { class: 'step ' + it.status }, [
            el('span', { class: 'st', text: it.status === 'done' ? '✓' : it.status === 'waiting' ? '…' : it.status === 'failed' ? '!' : '' }),
            el('span', { text: it.text })
          ]));
        });
        return s;
      case 'diff': return renderDiff(b);
      case 'terminal': return renderTerm(b);
      case 'findings': return renderFindings(b);
      case 'approval': return renderApproval(chat, m, b);
      case 'root': return renderRootBlock(chat, m, b);
      case 'blocked':
        return el('div', { class: 'blocked' }, [el('b', { text: 'Blocked. ' }), document.createTextNode(b.reason + ' '),
          b.command ? el('code', { text: b.command, style: 'display:block;margin-top:8px;font-size:12px;color:var(--muted)' }) : null]);
      case 'error':
        return el('div', { class: 'blocked' }, [el('b', { text: 'Error. ' }), document.createTextNode(b.text)]);
      case 'remembered':
        return el('a', { class: 'chip mem', href: '#/memory' + (b.nodeId ? '?n=' + b.nodeId : ''), html: '&#9733; ' + esc(b.label) + ' &rarr;' });
      default: return el('div');
    }
  }
  function renderDiff(b) {
    var card = el('div', { class: 'card diff' + (b.undone ? ' undone' : '') });
    var add = b.lines.filter(function (l) { return l.op === '+'; }).length;
    var del = b.lines.filter(function (l) { return l.op === '-'; }).length;
    var head = el('div', { class: 'card-head' }, [
      el('b', { text: b.file }),
      el('span', { class: 'add-n', text: '+' + add }), el('span', { class: 'del-n', text: '−' + del }),
      el('span', { class: 'spacer' }),
      el('button', { class: 'btn sm', text: b.undone ? 'Undone' : 'Undo', 'aria-disabled': b.undone ? 'true' : null,
        onclick: function () { if (b.undone) return; b.undone = true; S.save(); renderChat(activeChat(), true); toast('Change undone (demo)'); } })
    ]);
    card.appendChild(head);
    var scroll = el('div', { class: 'scroll' });
    var table = el('table');
    b.lines.forEach(function (l) {
      table.appendChild(el('tr', { class: l.op === '+' ? 'add' : l.op === '-' ? 'del' : '' }, [
        el('td', { class: 'n', text: l.n }), el('td', { class: 'op', text: l.op }), el('td', { text: l.t })
      ]));
    });
    scroll.appendChild(table); card.appendChild(scroll);
    return card;
  }
  function renderTerm(b) {
    var term = el('div', { class: 'term' });
    term.appendChild(el('div', { class: 'term-head' }, [el('span', { class: 'dot' + (b.running ? ' live' : '') }), el('b', { text: b.machine }), el('span', { class: 'spacer' }),
      el('span', { text: b.running ? 'running…' : b.how + (b.exit != null && b.exit !== 0 ? ' · exit ' + b.exit : '') })]));
    var pre = el('pre');
    b.lines.forEach(function (l) { pre.appendChild(el('span', { class: l.c || '', text: l.t + '\n' })); });
    term.appendChild(pre);
    return term;
  }
  function renderFindings(b) {
    var card = el('div', { class: 'card findings' });
    card.appendChild(el('div', { class: 'card-head' }, [el('b', { text: 'Findings' }), el('span', { class: 'spacer' }),
      el('button', { class: 'btn sm', text: 'Write report', onclick: function () { toast('Report drafted to Files (demo)'); } })]));
    b.items.forEach(function (f) {
      card.appendChild(el('div', { class: 'f' }, [
        el('span', { class: 'sev ' + f.sev, text: f.sev }),
        el('div', {}, [el('b', { text: f.title }), el('small', { text: f.detail })])
      ]));
    });
    return card;
  }
  function renderApproval(chat, m, b) {
    var card = el('div', { class: 'approval' + (b.state !== 'pending' ? ' done' : '') });
    card.appendChild(el('div', { class: 't' }, [el('span', { html: '&#9888;' }), document.createTextNode(b.state === 'pending' ? 'Approval needed on ' + b.machine : b.state === 'ran' ? 'You ran this' : 'You denied this')]));
    card.appendChild(el('code', { class: 'cmd', text: b.command }));
    if (b.reasons && b.reasons.length) { var ul = el('ul'); b.reasons.forEach(function (r) { ul.appendChild(el('li', { text: r })); }); card.appendChild(ul); }
    if (b.state === 'pending') {
      card.appendChild(el('div', { class: 'actions' }, [
        el('button', { class: 'btn primary', text: 'Run once', onclick: function () { b.state = 'ran'; runApproved(chat, m, b); } }),
        el('button', { class: 'btn', text: 'Always allow on ' + b.machine, onclick: function () { if (state.allowAlways.indexOf(b.command) === -1) state.allowAlways.push(b.command); b.state = 'ran'; runApproved(chat, m, b); toast('Added to Always allow'); } }),
        el('button', { class: 'btn danger-outline', text: 'Deny', onclick: function () { b.state = 'denied'; S.save(); renderChat(chat, true); } })
      ]));
    }
    return card;
  }
  function runApproved(chat, m, b) {
    execBlock(chat, m, b, b.command, b.machine, 'You approved', { approved: true });
  }
  function renderRootBlock(chat, m, b) {
    var card = el('div', { class: 'approval root' + (b.state !== 'pending' ? ' done' : '') });
    card.appendChild(el('div', { class: 't' }, [el('span', { html: '&#9888;' }), document.createTextNode('Protected area: ' + (b.reasons[0] || 'root'))]));
    card.appendChild(el('code', { class: 'cmd', text: b.command }));
    card.appendChild(el('p', { style: 'margin:0;color:var(--muted);font-size:13px', text: 'This touches a protected area. It needs two confirmations in two separate menus.' }));
    if (b.state === 'pending') {
      card.appendChild(el('div', { class: 'actions' }, [
        el('button', { class: 'btn danger-outline', text: 'Review root access', onclick: function () { rootFlow(chat, m, b); } }),
        el('button', { class: 'btn', text: 'Cancel', onclick: function () { b.state = 'denied'; S.save(); renderChat(chat, true); } })
      ]));
    }
    return card;
  }
  // The two-menu gate: a dialog (menu 1), then a side sheet (menu 2).
  function rootFlow(chat, m, b) {
    var gate = new Safety.RootGate(b.command);
    dialog({
      danger: true, sticky: true, title: 'Allow access to a protected area?',
      body: (function () {
        var w = el('div');
        w.appendChild(el('p', { text: 'The command below touches ' + (b.reasons[0] || 'a protected area') + '. This is the first of two confirmations.' }));
        w.appendChild(el('code', { class: 'cmd', text: b.command }));
        return w;
      })(),
      buttons: [
        { label: 'Cancel', onClick: function () { b.state = 'denied'; S.save(); renderChat(chat, true); } },
        { label: 'Yes, continue', kind: 'danger', onClick: function () {
          gate.yes('dialog');
          if (Core.online) {
            // the same two-menu rule, enforced by uniq-core: request, then yes from this dialog
            Core.post('/api/root/request', { command: b.command }).then(function (r) {
              if (!r.ok) { toast(r.data.error || 'uniq-core refused', { bad: true }); return; }
              gate.serverId = r.data.id;
              return Core.post('/api/root/yes', { id: r.data.id, menu: 'dialog' });
            });
          }
          rootSheet(chat, m, b, gate);
        } }
      ]
    });
  }
  function rootSheet(chat, m, b, gate) {
    var ov = $('#overlays');
    var sheet = el('div', { class: 'sheet', role: 'dialog', 'aria-modal': 'true' });
    var checked = false;
    sheet.appendChild(el('span', { class: 'step-no', text: 'Confirmation 2 of 2 — a separate menu' }));
    sheet.appendChild(el('h2', { text: 'Are you sure?' }));
    sheet.appendChild(el('p', { style: 'color:var(--muted)', text: 'This lets Uniq change files in a protected area. On your real machines this can break the system.' }));
    sheet.appendChild(el('code', { class: 'cmd', text: b.command }));
    var chk = el('label', {}, [ (function () { var c = el('input', { type: 'checkbox' }); c.addEventListener('change', function () { checked = c.checked; go.disabled = !checked; }); return c; })(),
      el('span', { text: 'I understand this can damage the system, and I want to allow it this once.' }) ]);
    sheet.appendChild(chk);
    var go = el('button', { class: 'btn danger', text: 'Allow and run', disabled: true, onclick: function () {
      gate.yes('sheet');
      close();
      if (!gate.granted()) return;
      b.state = 'ran';
      if (Core.online && gate.serverId) {
        Core.post('/api/root/yes', { id: gate.serverId, menu: 'sheet' }).then(function (r) {
          if (!r.ok || !r.data.granted) { toast('uniq-core did not grant it (expired?). Try again.', { bad: true }); b.state = 'pending'; renderChat(chat, true); return; }
          execBlock(chat, m, b, b.command, b.machine, 'You allowed root access', { approved: true, gate: gate.serverId });
          toast('Allowed once.');
        });
        return;
      }
      execBlock(chat, m, b, b.command, b.machine, 'You allowed root access', { approved: true });
      toast('Allowed once.');
    } });
    sheet.appendChild(el('div', { class: 'actions' }, [go, el('button', { class: 'btn', text: 'Cancel', onclick: function () { b.state = 'denied'; close(); S.save(); renderChat(chat, true); } })]));
    ov.appendChild(sheet);
    function close() { sheet.remove(); }
  }

  function iconBtn(kind, label, onClick) {
    var paths = {
      copy: '<rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/>',
      redo: '<path d="M21 2v6h-6"/><path d="M3 12a9 9 0 0 1 15-6.7L21 8"/>',
      branch: '<circle cx="6" cy="6" r="3"/><circle cx="6" cy="18" r="3"/><circle cx="18" cy="8" r="3"/><path d="M18 11a6 6 0 0 1-6 6H6"/>'
    };
    return el('button', { class: 'icon-btn', 'aria-label': label, title: label, onclick: onClick,
      html: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">' + paths[kind] + '</svg>' });
  }
  function copyText(t) { try { navigator.clipboard.writeText(t); } catch (e) { /* ignore */ } }
  function regenerate(chat, m) {
    var i = chat.messages.indexOf(m);
    var prevUser = null; for (var j = i - 1; j >= 0; j--) if (chat.messages[j].role === 'user') { prevUser = chat.messages[j]; break; }
    if (!prevUser) return;
    chat.messages = chat.messages.slice(0, i);
    S.save(); renderChat(chat);
    streamReply(chat, planFor(prevUser.text, chat.kind));
  }
  function branchFrom(chat, m) {
    var i = chat.messages.indexOf(m);
    var copy = JSON.parse(JSON.stringify(chat));
    copy.id = S.uid('c'); copy.title = chat.title + ' (branch)'; copy.created = copy.updated = Date.now();
    copy.messages = copy.messages.slice(0, i + 1);
    state.chats.unshift(copy); S.save(); renderRecent();
    location.hash = '#/chat/' + copy.id;
    toast('Branched into a new chat');
  }

  // =====================================================================
  //  SCREENS
  // =====================================================================
  function setSessionName(name) { $('#session-name').querySelector('span').textContent = name; }
  function setBadges(chat) {
    var box = clear($('#badges'));
    if (!chat) return;
    if (chat.kind === 'agent') box.appendChild(el('span', { class: 'badge on', text: 'Agent mode' }));
    if (chat.kind === 'pentest') { box.appendChild(el('span', { class: 'badge on', text: 'Pentest' })); if (chat.scope) box.appendChild(el('span', { class: 'badge scope', text: 'scope ' + chat.scope })); }
  }

  function screenHome() {
    setSessionName('New session'); clear($('#badges'));
    var content = clear($('#content'));
    var home = el('div', { class: 'home' });
    home.appendChild(el('h1', { class: 'wordmark', id: 'wordmark', text: 'uniq' }));
    home.appendChild(el('p', { class: 'tagline', text: homeKind === 'pentest'
      ? 'New pentest. Name a target you are allowed to test, I keep every command inside that scope and ask before anything loud.'
      : 'Tell me the task. I plan it, run it on your own machines, and ask before anything risky. Nothing leaves the house.' }));
    var kinds = el('div', { class: 'kind-switch', role: 'group', 'aria-label': 'Session type' });
    [['chat', 'Chat'], ['agent', 'Agent'], ['pentest', 'Pentest']].forEach(function (k) {
      kinds.appendChild(el('button', { 'aria-pressed': String(homeKind === k[0]), text: k[1], onclick: function () { homeKind = k[0]; setCategory(k[0] === 'pentest' ? 'pentest' : 'chats'); screenHome(); buildCurrentComposer(); highlightNav(); } }));
    });
    home.appendChild(kinds);
    var suggest = el('div', { class: 'suggest' });
    var ideas = homeKind === 'pentest'
      ? ['Scan my lab VLAN', 'Check the router for default logins', 'List what\'s exposed on the NAS']
      : homeKind === 'agent'
        ? ['Refactor my backup script to restic', 'Add a test for the parser', 'Find and fix the off-by-one']
        : ['Explain Rust lifetimes', 'Why is the box swapping?', 'What can you do?'];
    ideas.forEach(function (s) { suggest.appendChild(el('button', { class: 'chip-btn', text: s, onclick: function () { composerText = s; buildCurrentComposer(); setTimeout(function () { doSend({ kind: homeKind }); }, 10); } })); });
    home.appendChild(suggest);
    content.appendChild(home);
    renderWordmark();
  }
  var homeKind = 'chat';

  // big ASCII wordmark sized to fit
  function renderWordmark() {
    var wm = $('#wordmark'); if (!wm) return;
    wm.textContent = 'uniq';
    var w = Math.min(window.innerWidth * 0.5, 520);
    wm.style.setProperty('--wm-size', '1px');
    wm.style.font = '800 ' + Math.max(48, w / 3.1) + 'px/0.9 var(--font-ui)';
    wm.style.whiteSpace = 'normal';
    wm.style.letterSpacing = '-2px';
  }

  function screenChats(filter) {
    setSessionName(filter === 'pentest' ? 'Pentest' : 'Chats'); clear($('#badges'));
    var content = clear($('#content'));
    var inner = el('div', { class: 'content-inner' });
    inner.appendChild(el('h1', { class: 'page-title', text: filter === 'pentest' ? 'Pentest' : 'Chats' }));
    if (filter === 'pentest') inner.appendChild(el('p', { class: 'page-sub', text: 'Security testing on targets you\'re authorized to test: your machines, your lab, CTF boxes. Each session carries its own scope.' }));

    var q = '';
    var toolbar = el('div', { class: 'toolbar' });
    var search = el('div', { class: 'search' }, [
      el('span', { html: '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="11" cy="11" r="7"/><path d="m21 21-4.3-4.3"/></svg>' }),
      (function () { var i = el('input', { type: 'search', placeholder: 'Search all chats', 'aria-label': 'Search chats' }); i.addEventListener('input', function () { q = i.value.toLowerCase(); draw(); }); return i; })()
    ]);
    toolbar.appendChild(search);
    if (filter !== 'pentest') {
      var fbox = el('div', { class: 'filters' });
      ['all', 'chat', 'agent'].forEach(function (f) {
        fbox.appendChild(el('button', { 'aria-pressed': String((listFilter || 'all') === f), text: cap(f), onclick: function () { listFilter = f; state.settings.lastChatFilter = f; S.save(); screenChats(); } }));
      });
      toolbar.appendChild(fbox);
    }
    toolbar.appendChild(el('button', { class: 'btn primary', html: '+ New' + (filter === 'pentest' ? ' pentest' : ''), onclick: function () { location.hash = filter === 'pentest' ? '#/pentest/new' : '#/newchat'; } }));
    inner.appendChild(toolbar);
    var listWrap = el('div', { id: 'chat-list' });
    inner.appendChild(listWrap);
    content.appendChild(inner);

    function draw() {
      var list = clear(listWrap);
      var items = state.chats.filter(function (c) {
        if (filter === 'pentest') return c.kind === 'pentest';
        if (listFilter && listFilter !== 'all') return c.kind === listFilter;
        return c.kind !== 'pentest'; // Chats never shows pentest sessions; those live under Pentest
      }).filter(function (c) {
        if (!q) return true;
        return (c.title + ' ' + c.messages.map(function (m) { return m.text || plain(m); }).join(' ')).toLowerCase().indexOf(q) !== -1;
      }).sort(function (a, b) { return b.updated - a.updated; });

      if (!items.length) { list.appendChild(el('div', { class: 'empty', html: '<pre>  (\\_/)\n  ( ·_·)\n  / >' + (q ? '?' : ' ') + '</pre>No chats' + (q ? ' match "' + esc(q) + '"' : ' yet. Start one from New session.') })); return; }
      var lastDay = null;
      items.forEach(function (c) {
        var d = dayLabel(c.updated);
        if (d !== lastDay) { list.appendChild(el('div', { class: 'day', text: d })); lastDay = d; }
        var snippet = (c.messages[0] && c.messages[0].text) || '';
        list.appendChild(el('a', { class: 'row', href: '#/' + (c.kind === 'pentest' ? 'pentest' : 'chat') + '/' + c.id }, [
          el('span', { class: 'kind-glyph', text: c.kind === 'agent' ? '>' : c.kind === 'pentest' ? '#' : '~' }),
          el('div', { class: 't' }, [el('b', { html: hl(c.title, q) }), el('small', { html: hl(snippet, q) })]),
          c.kind !== 'chat' ? el('span', { class: 'tag ' + c.kind, text: c.kind }) : null,
          el('span', { class: 'when', text: ago(c.updated) }),
          el('button', { class: 'icon-btn row-del', type: 'button', title: 'Delete this chat', 'aria-label': 'Delete ' + c.title,
            html: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M3 6h18M8 6V4h8v2M6 6l1 14h10l1-14"/></svg>',
            onclick: function (e) { e.preventDefault(); e.stopPropagation(); deleteChat(c, draw); } })
        ]));
      });
    }
    draw();
  }
  function deleteChat(c, after) {
    dialog({ danger: true, title: 'Delete "' + c.title + '"?', body: 'This chat is removed for good, here and on uniq-core.',
      buttons: [{ label: 'Cancel' }, { label: 'Delete', kind: 'danger', onClick: function () {
        state.chats = state.chats.filter(function (x) { return x.id !== c.id; });
        S.save(); renderRecent();
        if (Core.online) Core.post('/api/chats/delete', { id: c.id });
        if (after) after();
        toast('Chat deleted');
      } }] });
  }
  var listFilter = 'all';
  function hl(text, q) { text = esc(text || ''); if (!q) return text; var i = text.toLowerCase().indexOf(q); if (i === -1) return text; return text.slice(0, i) + '<mark>' + text.slice(i, i + q.length) + '</mark>' + text.slice(i + q.length); }

  function screenFiles() {
    setSessionName('Files'); clear($('#badges'));
    var content = clear($('#content'));
    var inner = el('div', { class: 'content-inner' });
    inner.appendChild(el('h1', { class: 'page-title', text: 'Files' }));
    inner.appendChild(el('p', { class: 'page-sub', text: 'Files you\'ve shared with Uniq. It reads them into the file graph so it can answer about them.' }));
    var toolbar = el('div', { class: 'toolbar' });
    var q = '';
    toolbar.appendChild((function () { var s = el('div', { class: 'search' }, [el('span', { html: '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="11" cy="11" r="7"/><path d="m21 21-4.3-4.3"/></svg>' }), (function () { var i = el('input', { type: 'search', placeholder: 'Search files' }); i.addEventListener('input', function () { q = i.value.toLowerCase(); draw(); }); return i; })()]); return s; })());
    toolbar.appendChild(el('button', { class: 'btn primary', text: 'Upload', onclick: function () { addFile(); } }));
    inner.appendChild(toolbar);
    var dz = el('div', { class: 'dropzone', text: 'Drop files here, or click Upload' });
    dz.addEventListener('click', addFile);
    dz.addEventListener('dragover', function (e) { e.preventDefault(); dz.classList.add('over'); });
    dz.addEventListener('dragleave', function () { dz.classList.remove('over'); });
    dz.addEventListener('drop', function (e) { e.preventDefault(); dz.classList.remove('over'); [].forEach.call(e.dataTransfer.files, function (f) { addFile(f.name, f.size); }); });
    inner.appendChild(dz);
    var tableWrap = el('div', { class: 'table-wrap', id: 'files-table' });
    inner.appendChild(tableWrap);
    content.appendChild(inner);

    function addFile(name, size) {
      name = typeof name === 'string' ? name : 'upload-' + (state.files.length + 1) + '.txt';
      state.files.unshift({ id: S.uid('f'), name: name, type: 'Text', size: size || Math.floor(Math.random() * 40000) + 500, chat: null, read: false, added: Date.now() });
      S.save(); draw(); toast('Added ' + name + ' (demo)');
    }
    function draw() {
      var wrap = clear(tableWrap);
      var items = state.files.filter(function (f) { return !q || f.name.toLowerCase().indexOf(q) !== -1; });
      if (!items.length) { wrap.appendChild(el('div', { class: 'empty', text: 'No files' + (q ? ' match' : '') })); return; }
      var table = el('table', { class: 'table' });
      table.appendChild(el('tr', {}, [el('th', { text: 'name' }), el('th', { class: 'hide-sm', text: 'type' }), el('th', { text: 'size' }), el('th', { class: 'hide-sm', text: 'used in' }), el('th', { text: 'read' }), el('th', { text: '' })]));
      items.forEach(function (f) {
        var chat = f.chat ? S.chat(f.chat) : null;
        table.appendChild(el('tr', {}, [
          el('td', { class: 'name', text: f.name }),
          el('td', { class: 'hide-sm', text: f.type }),
          el('td', { text: fmtBytes(f.size) }),
          el('td', { class: 'hide-sm' }, chat ? el('a', { class: 'chip', href: '#/chat/' + chat.id, text: chat.title.slice(0, 20) }) : el('span', { style: 'color:var(--faint)', text: '—' })),
          el('td', {}, el('span', { class: f.read ? 'read-yes' : 'read-no', text: f.read ? '✓' : '—' })),
          el('td', {}, el('div', { class: 'acts' }, el('button', { class: 'icon-btn', 'aria-label': 'Delete ' + f.name, html: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M3 6h18M8 6V4h8v2M6 6l1 14h10l1-14"/></svg>',
            onclick: function () { dialog({ danger: true, title: 'Delete ' + f.name + '?', body: 'Uniq will forget this file.', buttons: [{ label: 'Cancel' }, { label: 'Delete', kind: 'danger', onClick: function () { state.files = state.files.filter(function (x) { return x.id !== f.id; }); S.save(); draw(); } }] }); } })))
        ]));
      });
      wrap.appendChild(table);
    }
    draw();
  }

  // ---- memory graph ----
  var graph = null, graphTab = 'memory', coreGraph = null;
  function isCoreNode(node) { return Core.online && graphTab === 'memory' && coreGraph && node && node.details && node.details.kind; }
  function graphData(tab) {
    if (tab === 'memory') return state.memory;
    if (tab === 'chats') {
      var nodes = [{ id: 'you', label: 'You', type: 'you', desc: 'The person Uniq works for.' }];
      var links = [];
      state.chats.forEach(function (c) {
        nodes.push({ id: c.id, label: c.title.slice(0, 22), type: c.kind === 'pentest' ? 'target' : 'chat', desc: (c.messages[0] && c.messages[0].text || '').slice(0, 80) });
        links.push({ source: 'you', target: c.id, label: c.kind });
      });
      // link chats that share words in the title (toy similarity)
      for (var i = 0; i < state.chats.length; i++) for (var j = i + 1; j < state.chats.length; j++) {
        var a = state.chats[i].title.toLowerCase().split(/\W+/), b = state.chats[j].title.toLowerCase().split(/\W+/);
        if (a.some(function (w) { return w.length > 3 && b.indexOf(w) !== -1; })) links.push({ source: state.chats[i].id, target: state.chats[j].id, label: '' });
      }
      return { nodes: nodes, links: links };
    }
    // files
    var fn = [{ id: 'root', label: 'files', type: 'folder', desc: 'Everything Uniq has read.' }];
    var fl = [];
    state.files.forEach(function (f) { fn.push({ id: f.id, label: f.name, type: 'file', desc: f.type + ', ' + fmtBytes(f.size) + (f.read ? ', read' : ', not read yet') }); fl.push({ source: 'root', target: f.id, label: '' }); if (f.chat) { fn.push({ id: 'c_' + f.chat, label: (S.chat(f.chat) || {}).title || 'chat', type: 'chat', desc: 'A chat that used this file.' }); fl.push({ source: f.id, target: 'c_' + f.chat, label: 'used in' }); } });
    // dedupe chat nodes
    var seen = {}; fn = fn.filter(function (n) { if (seen[n.id]) return false; seen[n.id] = 1; return true; });
    return { nodes: fn, links: fl };
  }

  function screenMemory() {
    setSessionName(graphTab === 'memory' ? 'Memory graph' : graphTab === 'chats' ? 'Chat graph' : 'File graph');
    clear($('#badges'));
    var body = clear($('#body'));
    body.className = 'body';
    var screen = el('div', { class: 'graph-screen' });
    var stage = el('div', { class: 'graph-stage', id: 'graph-stage' });
    screen.appendChild(stage);
    body.appendChild(screen);

    var data = graphData(graphTab);
    // top controls
    var top = el('div', { class: 'graph-top' });
    var tabs = el('div', { class: 'graph-tabs', role: 'group', 'aria-label': 'Graph type' });
    [['memory', 'Memory'], ['chats', 'Chats'], ['files', 'Files']].forEach(function (t) {
      tabs.appendChild(el('button', { 'aria-pressed': String(graphTab === t[0]), text: t[1], onclick: function () { graphTab = t[0]; screenMemory(); } }));
    });
    var searchWrap = el('div', { class: 'search' });
    var sres = el('div', { class: 'search-results', hidden: true });
    var sin = el('input', { type: 'search', placeholder: 'Find something Uniq knows', 'aria-label': 'Search the graph' });
    searchWrap.appendChild(el('span', { html: '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="11" cy="11" r="7"/><path d="m21 21-4.3-4.3"/></svg>' }));
    searchWrap.appendChild(sin); searchWrap.appendChild(sres);
    sin.addEventListener('input', function () {
      var q = sin.value.toLowerCase(); clear(sres);
      if (!q) { sres.hidden = true; return; }
      var hits = data.nodes.filter(function (n) { return (n.label + ' ' + (n.desc || '')).toLowerCase().indexOf(q) !== -1; }).slice(0, 8);
      sres.hidden = !hits.length;
      hits.forEach(function (n) { sres.appendChild(el('button', {}, [el('b', { text: n.label }), el('small', { text: n.desc || n.type })])); sres.lastChild.addEventListener('click', function () { graph.focus(n.id); sin.value = ''; sres.hidden = true; }); });
    });
    top.appendChild(tabs); top.appendChild(searchWrap);
    var count = el('span', { class: 'badge', style: 'align-self:center', text: data.nodes.length + ' nodes · ' + data.links.length + ' links' });
    top.appendChild(count);
    stage.appendChild(top);

    // controls bottom-left
    var ctrl = el('div', { class: 'graph-ctrl' }, [
      el('button', { class: 'icon-btn', 'aria-label': 'Reset view', title: 'Reset', html: '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M3 12a9 9 0 1 0 3-6.7L3 8"/><path d="M3 3v5h5"/></svg>', onclick: function () { graph.reset(); } }),
      el('button', { class: 'icon-btn', 'aria-label': 'Zoom in', title: 'Zoom in', html: '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="11" cy="11" r="7"/><path d="M11 8v6M8 11h6M21 21l-4.3-4.3"/></svg>', onclick: function () { graph.zoom(0.8); } }),
      el('button', { class: 'icon-btn', 'aria-label': 'Zoom out', title: 'Zoom out', html: '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="11" cy="11" r="7"/><path d="M8 11h6M21 21l-4.3-4.3"/></svg>', onclick: function () { graph.zoom(1.25); } })
    ]);
    stage.appendChild(ctrl);

    // legend
    var legend = el('div', { class: 'graph-legend' });
    var types = {};
    data.nodes.forEach(function (n) { types[n.type] = 1; });
    Object.keys(types).forEach(function (t) {
      var st = (window.Graph3D.STYLE[t]) || { stroke: '#bbb' };
      legend.appendChild(el('span', {}, [el('i', { style: 'background:' + (st.fill || 'transparent') + ';border:1px solid ' + st.stroke }), t]));
    });
    stage.appendChild(legend);

    // the graph
    if (graph) graph.destroy();
    graph = new window.Graph3D(stage, {
      onSelect: function (node) { showNodePanel(node, screen); },
      onFocus: function (node) { if (node) showFocusPill(stage, node); else { var p = $('.focus-pill'); p && p.remove(); } }
    });
    graph.setData(data.nodes, data.links);
    if (Core.online && graphTab === 'memory') {
      // the shared memory every project writes to
      Core.get('/api/memory/graph').then(function (r) {
        if (!r.ok || !graph || graphTab !== 'memory' || !$('#graph-stage')) return;
        coreGraph = r.data;
        data.nodes = r.data.nodes; data.links = r.data.links;
        graph.setData(r.data.nodes, r.data.links);
        count.textContent = r.data.nodes.length + ' nodes · ' + r.data.links.length + ' links · shared';
        clear(legend);
        var ty = {}; r.data.nodes.forEach(function (n) { ty[n.type] = 1; });
        Object.keys(ty).forEach(function (t) { var st = (window.Graph3D.STYLE[t]) || { stroke: '#bbb' }; legend.appendChild(el('span', {}, [el('i', { style: 'background:' + (st.fill || 'transparent') + ';border:1px solid ' + st.stroke }), t])); });
        var mm = location.hash.match(/\?n=([^&]+)/);
        if (mm) setTimeout(function () { graph.focus(decodeURIComponent(mm[1])); }, 300);
      });
    }

    // deep link ?n=
    var m = location.hash.match(/\?n=([^&]+)/);
    if (m) setTimeout(function () { graph.focus(decodeURIComponent(m[1])); }, 300);

    buildComposer({ hidden: true });
  }
  function showFocusPill(stage, node) {
    var old = $('.focus-pill'); if (old) old.remove();
    var pill = el('div', { class: 'focus-pill' }, [document.createTextNode('Focused: ' + node.label),
      el('button', { class: 'icon-btn', 'aria-label': 'Clear focus', html: '&times;', onclick: function () { graph.clearFocus(); } })]);
    stage.appendChild(pill);
  }
  function showNodePanel(node, screen) {
    var old = $('.node-panel'); if (old) old.remove();
    if (!node) return;
    var panel = el('div', { class: 'node-panel' });
    var inner = el('div', { class: 'inner' });
    inner.appendChild(el('div', { class: 'type', text: node.type }));
    inner.appendChild(el('h2', { text: node.label }));
    inner.appendChild(el('p', { class: 'desc', text: node.desc || 'No description yet.' }));
    if (node.details && Object.keys(node.details).length) {
      var dl = el('dl');
      Object.keys(node.details).forEach(function (k) { dl.appendChild(el('dt', { text: k })); dl.appendChild(el('dd', { text: node.details[k] })); });
      inner.appendChild(dl);
    }
    // neighbours
    var nb = graph.neighbours(node.id);
    var ids = Object.keys(nb);
    if (ids.length) {
      inner.appendChild(el('h4', { text: 'connected to' }));
      var links = el('div', { class: 'links' });
      ids.slice(0, 12).forEach(function (id) { var n = graph.byId[id]; if (!n) return; links.appendChild(el('button', { text: n.label, onclick: function () { graph.focus(id); } })); });
      inner.appendChild(links);
    }
    panel.appendChild(inner);
    panel.appendChild(el('div', { class: 'foot' }, [
      el('button', { class: 'btn', text: 'Edit', onclick: function () { editNode(node, panel); } }),
      el('button', { class: 'btn danger-outline', text: 'Forget', onclick: function () {
        dialog({ danger: true, title: 'Forget "' + node.label + '"?', body: 'Uniq will drop this and its links.', buttons: [{ label: 'Cancel' }, { label: 'Forget', kind: 'danger', onClick: function () { forgetNode(node.id); } }] });
      } })
    ]));
    screen.appendChild(panel);
  }
  function editNode(node, panel) {
    var inner = clear(panel.querySelector('.inner'));
    inner.appendChild(el('div', { class: 'type', text: 'editing ' + node.type }));
    var form = el('div', { class: 'edit-form' });
    var label = inputField('Name', node.label);
    var desc = textField(isCoreNode(node) ? 'Value' : 'Short description', node.desc || '');
    if (isCoreNode(node)) label.input.disabled = true;
    form.appendChild(label.field); form.appendChild(desc.field);
    inner.appendChild(form);
    panel.querySelector('.foot').replaceWith(el('div', { class: 'foot' }, [
      el('button', { class: 'btn primary', text: 'Save', onclick: function () {
        if (isCoreNode(node)) {
          var d = node.details;
          var save = d.key
            ? Core.post('/api/memory', { kind: d.kind, subject: d.subject, key: d.key, value: desc.input.value, why: d.why || '', project: 'uniq-app', force: true })
            : Core.post('/api/memory/forget', { id: node.id }).then(function () { return Core.post('/api/memory', { kind: d.kind, subject: d.subject, value: desc.input.value, project: 'uniq-app' }); });
          save.then(function (r) { if (r && r.ok === false) toast(r.data.error || 'Could not save', { bad: true }); else { toast('Saved to shared memory'); screenMemory(); } });
          return;
        }
        var real = state.memory.nodes.filter(function (n) { return n.id === node.id; })[0];
        if (real) { real.label = label.input.value; real.desc = desc.input.value; }
        node.label = label.input.value; node.desc = desc.input.value;
        S.save(); toast('Saved'); graph.setData.apply(graph, [graphData(graphTab).nodes, graphData(graphTab).links]); showNodePanel(node, $('.graph-screen')); graph.select(node.id, true);
      } }),
      el('button', { class: 'btn', text: 'Cancel', onclick: function () { showNodePanel(node, $('.graph-screen')); } })
    ]));
  }
  function inputField(label, val) { var input = el('input', { value: val }); return { field: el('label', { class: 'field' }, [label, input]), input: input }; }
  function textField(label, val) { var input = el('textarea', { text: val }); input.value = val; return { field: el('label', { class: 'field' }, [label, input]), input: input }; }
  function forgetNode(id) {
    if (graphTab !== 'memory') { toast('Only memory nodes can be forgotten here.'); return; }
    if (Core.online && coreGraph) {
      Core.post('/api/memory/forget', { id: id }).then(function (r) { if (!r.ok) { toast(r.data.error || 'Could not forget that', { bad: true }); return; } toast('Forgotten'); screenMemory(); });
      return;
    }
    state.memory.nodes = state.memory.nodes.filter(function (n) { return n.id !== id; });
    state.memory.links = state.memory.links.filter(function (l) { return l.source !== id && l.target !== id; });
    S.save();
    var old = $('.node-panel'); if (old) old.remove();
    graph.setData(state.memory.nodes, state.memory.links);
    toast('Forgotten');
  }

  // ---- tasks: give it a job, get told when it's done ----
  var taskKind = 'prompt';
  function screenTasks() {
    setSessionName('Tasks'); clear($('#badges'));
    var content = clear($('#content'));
    var inner = el('div', { class: 'content-inner' });
    inner.appendChild(el('h1', { class: 'page-title', text: 'Tasks' }));
    inner.appendChild(el('p', { class: 'hint', text: 'Queue a job and close the app. Jobs run one at a time on uniq-core, and you get a notification when each one is done.' }));
    if (!Core.online) {
      inner.appendChild(el('div', { class: 'empty', html: '<pre>offline</pre>Tasks run on uniq-core, which isn\'t connected. <a href="#/settings" style="color:var(--text)">Connect it in Settings</a>.' }));
      content.appendChild(inner); buildComposer({ hidden: true }); return;
    }
    var form = el('div', { class: 'task-form' });
    var kinds = el('div', { class: 'kind-switch', role: 'group', 'aria-label': 'Task type', style: 'margin-top:0' });
    [['prompt', 'Ask the model'], ['command', 'Run a command']].forEach(function (k) {
      kinds.appendChild(el('button', { 'aria-pressed': String(taskKind === k[0]), text: k[1], onclick: function () { taskKind = k[0]; screenTasks(); } }));
    });
    form.appendChild(kinds);
    var ta = el('textarea', { class: 'text-in', rows: 3, placeholder: taskKind === 'prompt' ? 'e.g. Summarise what changed on the box this week' : 'e.g. df -h', 'aria-label': 'Task' });
    form.appendChild(ta);
    var row = el('div', { class: 'task-row' });
    var mach = el('select', { 'aria-label': 'Machine' });
    if (taskKind === 'command') {
      ['local'].concat(((Core.cluster && Core.cluster.nodes) || []).map(function (n) { return n.name; })).forEach(function (n) { mach.appendChild(el('option', { value: n, text: n === 'local' ? 'this laptop' : n })); });
      row.appendChild(mach);
      row.appendChild(el('small', { class: 'hint', style: 'margin:0', text: 'Only commands Auto mode runs without asking can be queued.' }));
    }
    row.appendChild(el('span', { class: 'spacer' }));
    row.appendChild(el('button', { class: 'btn primary', text: 'Queue', onclick: function () {
      var v = ta.value.trim(); if (!v) { ta.focus(); return; }
      var body = taskKind === 'prompt' ? { kind: 'prompt', prompt: v } : { kind: 'command', command: v, machine: mach.value };
      Core.post('/api/tasks', body).then(function (r) {
        if (!r.ok) { toast(r.data.error || 'Could not queue that', { bad: true, ms: 6000 }); return; }
        toast('Queued'); ta.value = '';
        if (window.Notification && Notification.permission === 'default') Notification.requestPermission();
        drawTaskList();
      });
    } }));
    form.appendChild(row);
    inner.appendChild(form);
    inner.appendChild(el('div', { class: 'task-list', id: 'task-list' }));
    content.appendChild(inner);
    buildComposer({ hidden: true });
    drawTaskList();
  }
  var openTasks = {};
  function drawTaskList() {
    var box = $('#task-list'); if (!box) return;
    Core.get('/api/tasks').then(function (r) {
      box = $('#task-list'); if (!box) return;
      clear(box);
      var list = r.ok ? r.data : [];
      if (!list.length) { box.appendChild(el('div', { class: 'empty', html: '<pre>[ ]</pre>No tasks yet.' })); return; }
      list.forEach(function (t) {
        var item = el('div', { class: 'task ' + t.status });
        var head = el('div', { class: 'task-head' }, [
          el('span', { class: 'task-status', text: t.status }),
          el('b', { text: t.title }),
          el('span', { class: 'spacer' }),
          el('small', { text: t.kind === 'command' ? (t.machine || 'local') : 'model' }),
          el('small', { text: ago(new Date(t.created).getTime()) })
        ]);
        if (t.status === 'queued' || t.status === 'running') head.appendChild(el('button', { class: 'btn sm', text: 'Cancel', onclick: function (e) { e.stopPropagation(); Core.post('/api/tasks/cancel', { id: t.id }).then(drawTaskList); } }));
        head.addEventListener('click', function () { openTasks[t.id] = !openTasks[t.id]; drawTaskList(); });
        item.appendChild(head);
        if (openTasks[t.id] || t.status === 'running') {
          var out = (t.output || '') + (t.error ? '\n' + t.error : '');
          item.appendChild(el('pre', { class: 'task-out', text: out || (t.status === 'queued' ? 'Waiting for its turn.' : '…') }));
        }
        box.appendChild(item);
      });
    });
  }

  // ---- settings: uniq-core connection ----
  function coreGroup() {
    var g = group('Uniq core');
    var urlIn = el('input', { class: 'text-in', value: state.settings.coreUrl || '', 'aria-label': 'uniq-core address', placeholder: 'http://127.0.0.1:7777' });
    var tokIn = el('input', { class: 'text-in', type: 'password', value: state.settings.coreToken || '', 'aria-label': 'Token', placeholder: 'Token (only for phone or LAN access)' });
    var stat = el('span', { class: 'badge' + (Core.online ? ' on' : ''), text: Core.online ? 'connected · v' + ((Core.info && Core.info.version) || '?') : 'not running · demo mode' });
    var btn = el('button', { class: 'btn primary', text: Core.online ? 'Reconnect' : 'Connect', onclick: function () {
      state.settings.coreUrl = urlIn.value.trim(); state.settings.coreToken = tokIn.value.trim(); S.save();
      btn.disabled = true; btn.textContent = 'Connecting…';
      Core.start(state.settings.coreUrl, state.settings.coreToken).then(function (ok) {
        toast(ok ? 'Connected to uniq-core' : 'uniq-core is not answering at ' + Core.url + (Core.lastError ? ' (' + Core.lastError + ')' : ''), { bad: !ok });
        if (document.body.dataset.screen === 'settings') screenSettings();
      });
    } });
    g.appendChild(settingRow('Connection', 'uniq-core runs the real model, real commands and the shared memory. Without it Uniq runs as a demo.', stat));
    g.appendChild(el('div', { class: 'core-form' }, [urlIn, tokIn, btn]));
    if (!Core.online) g.appendChild(el('p', { class: 'hint', html: 'Double-click <code>uniq.exe</code> on this laptop (it installs itself and sits in the tray), or run <code>uniq-core serve</code>. Try it without the cluster: <code>fakellama</code> stands in for the model.' }));
    return g;
  }

  // ---- settings: check (one click tests every machine) ----
  function checkGroup() {
    var g = group('Check');
    var out = el('div', { class: 'check-list' });
    var btn = el('button', { class: 'btn primary', text: 'Check everything' });
    g.appendChild(settingRow('Check setup', 'Tests every machine (found, SSH, model workers, model server, phone access) and measures network delay and model speed.', btn));
    g.appendChild(out);
    btn.onclick = function () {
      btn.disabled = true; btn.textContent = 'Checking… (up to a minute)';
      clear(out);
      Core.post('/api/check').then(function (r) {
        btn.disabled = false; btn.textContent = 'Check again';
        if (r.status === 404) { g.remove(); return; } // on the phone: only on the laptop
        if (!r.ok || !r.data) { out.appendChild(el('p', { class: 'hint', text: 'Check failed: ' + ((r.data && r.data.error) || r.status) })); return; }
        var res = r.data.results || [], last = '';
        out.appendChild(el('p', { class: 'check-sum ' + (r.data.problems ? 'bad' : 'good'),
          text: r.data.problems ? r.data.problems + ' thing' + (r.data.problems === 1 ? '' : 's') + ' to fix' : 'Everything works' }));
        res.forEach(function (x) {
          if (x.machine !== last) { out.appendChild(el('h3', { class: 'check-machine', text: x.machine })); last = x.machine; }
          var row = el('div', { class: 'check-row ' + (x.info ? 'info' : x.ok ? 'ok' : 'bad') }, [
            el('span', { class: 'check-mark', text: x.info ? '•' : x.ok ? '✓' : '✗' }),
            el('div', {}, [el('b', { text: x.what }), x.detail ? el('small', { text: x.detail }) : null, x.fix ? el('p', { class: 'check-fix', text: x.fix }) : null].filter(Boolean))
          ]);
          out.appendChild(row);
        });
      });
    };
    return g;
  }

  // ---- settings: setup (the key the nodes trust and the command for each node) ----
  function setupGroup() {
    var g = group('Setup');
    g.id = 'setup-group';
    g.appendChild(el('p', { class: 'hint', text: 'Loading…' }));
    Core.get('/api/setup').then(function (r) {
      clear(g); g.appendChild(el('h2', { text: 'Setup' }));
      if (r.status === 404) { g.remove(); return; } // on the phone: setup is only shown on the laptop
      if (!r.ok || !r.data) { g.appendChild(el('p', { class: 'hint', text: 'Could not read the setup: ' + ((r.data && r.data.error) || r.status) })); return; }
      var d = r.data;
      var mcp = d.mcp || {};
      g.appendChild(settingRow('Claude Code memory', mcp.registered ? 'Every Claude Code project reads and writes the shared memory (uniq-memory).' : (mcp.message || 'Not registered yet. Run this once:'),
        el('span', { class: 'badge' + (mcp.registered ? ' on' : ''), text: mcp.registered ? 'connected' : 'not set up' })));
      if (!mcp.registered && mcp.command) g.appendChild(copyLine(mcp.command));
      g.appendChild(settingRow('SSH key', d.publicKey ? 'Nodes let uniq-core in with this key (' + d.keyPath + ').' : 'No key yet. Install Uniq (double-click uniq.exe) to make one.',
        el('span', { class: 'badge' + (d.publicKey ? ' on' : ''), text: d.publicKey ? 'ed25519' : 'missing' })));
      if (d.publicKey) g.appendChild(copyLine(d.publicKey));
      if ((d.nodes || []).length) {
        g.appendChild(el('p', { class: 'hint', text: 'On each node, as root on a fresh Debian minimal (each node gets its name, e.g. pc.local; no IPs needed):' }));
        d.nodes.forEach(function (n) { g.appendChild(copyLine(n.command, n.name)); });
        if (d.publicKey) g.appendChild(installForm(d.nodes));
      }
    });
    return g;
  }

  // "Install it for me": uniq-core logs in with a one-time password and runs the node's command.
  // The password goes to uniq-core once and is never saved (not here, not there).
  function installForm(nodes) {
    var box = el('div', { class: 'install-form' });
    box.appendChild(el('p', { class: 'hint', text: 'Or let Uniq do it: after Debian is installed (SSH server on), give the machine and the login you made. The password is used once and never saved.' }));
    // no default: the form resets on a refresh, and a wrong node changes the machine's name and software
    var sel = el('select', {}, [el('option', { value: '', text: 'which machine is this?' })].concat(nodes.map(function (n) { return el('option', { value: n.name, text: n.name }); })));
    var host = el('input', { type: 'text', placeholder: 'address, e.g. 192.168.1.40', autocomplete: 'off' });
    var user = el('input', { type: 'text', placeholder: 'user from the Debian install', autocomplete: 'off' });
    var pw = el('input', { type: 'password', placeholder: 'that user’s password', autocomplete: 'off' });
    var how = el('select', {}, [el('option', { value: 'sudo', text: 'become root with sudo' }), el('option', { value: 'su', text: 'become root with su (root password)' }), el('option', { value: 'none', text: 'user is root' })]);
    var rootPw = el('input', { type: 'password', placeholder: 'root password', autocomplete: 'off' });
    rootPw.hidden = true;
    how.onchange = function () { rootPw.hidden = how.value !== 'su'; };
    var go = el('button', { class: 'btn primary', text: 'Install it for me' });
    var log = el('pre', { class: 'install-log' });
    log.hidden = true;
    // The install runs on uniq-core in the background, so a refresh does not stop it:
    // the page asks for the log, and picks it up again when it is opened.
    var polling = false;
    function show(d) {
      log.hidden = false;
      if (d.lines && d.lines.length) { log.textContent += d.lines.join('\n') + '\n'; log.scrollTop = log.scrollHeight; }
    }
    function poll(from, announce) {
      if (polling && from === 0 && !announce) return;
      polling = true;
      Core.get('/api/setup/node?from=' + from).then(function (r) {
        if (!r.ok || !r.data) { setTimeout(function () { poll(from, announce); }, 4000); return; } // uniq-core restarting, or Wi-Fi
        var d = r.data;
        if (!d.node) { polling = false; return; }
        if (from === 0) log.textContent = 'Install of ' + d.node + ' (' + d.host + ')\n';
        show(d);
        if (d.running) {
          go.disabled = true; go.textContent = 'Installing ' + d.node + '… (can take 20–40 min; safe to refresh)';
          setTimeout(function () { poll(d.next, true); }, 2000);
          return;
        }
        polling = false;
        go.disabled = false; go.textContent = 'Install it for me';
        var ok = d.code === 0 && !d.error;
        log.textContent += d.error ? d.error + '\n' : ok ? 'Done in ' + Math.round(d.seconds) + ' s\n' : 'Stopped with exit ' + d.code + '\n';
        if (announce) toast(ok ? d.node + ' is set up' : 'Setup of ' + d.node + ' failed', { bad: !ok });
      });
    }
    go.onclick = function () {
      if (!sel.value || !host.value.trim() || !user.value.trim() || !pw.value) { toast('Pick the machine and fill in the address, user and password', { bad: true }); return; }
      if (!confirm('Install "' + sel.value + '" on ' + host.value.trim() + '?\nThis changes the machine\'s name and software.')) return;
      go.disabled = true;
      var body = { node: sel.value, host: host.value.trim(), user: user.value.trim(), password: pw.value, elevate: how.value, rootPassword: rootPw.value };
      Core.post('/api/setup/node', body).then(function (r) {
        pw.value = ''; rootPw.value = '';
        if (!r.ok) { go.disabled = false; log.hidden = false; log.textContent = (r.data && r.data.error) || 'Could not start (' + r.status + ')'; return; }
        polling = false; poll(0, true);
      });
    };
    poll(0, false); // reattach after a refresh
    box.appendChild(el('div', { class: 'core-form' }, [sel, host, user, pw, how, rootPw, go]));
    box.appendChild(log);
    return box;
  }
  // ---- settings: phone (the same app over the home Wi-Fi, token in a QR code) ----
  // ---- settings: notifications (Web Push: a ping when an answer or task is done) ----
  function notifyGroup() {
    var g = group('Notifications');
    var ios = /iPhone|iPad|iPod/.test(navigator.userAgent);
    var standalone = window.matchMedia && window.matchMedia('(display-mode: standalone)').matches || navigator.standalone;
    var can = window.isSecureContext && 'serviceWorker' in navigator && 'PushManager' in window && window.Notification;
    if (!can) {
      g.appendChild(settingRow('Answer ready', ios && !standalone ? 'Open Uniq from your home screen (Share → Add to Home Screen) to get notifications.'
        : !window.isSecureContext ? 'Needs the https address through the Pi (Settings → Phone → Away from home) or this laptop\'s own window.'
        : 'This browser cannot show notifications.', el('span', { class: 'badge', text: 'not here' })));
      return g;
    }
    var btn = el('button', { class: 'btn', text: '…' });
    var test = el('button', { class: 'btn', text: 'Send a test', hidden: true });
    g.appendChild(settingRow('Answer ready', 'A notification when an answer or task finishes while Uniq is in the background or the phone is locked.', btn));
    g.appendChild(el('div', { class: 'core-form' }, [test]));
    function keyBytes(k) { var p = '='.repeat((4 - k.length % 4) % 4), b = atob((k + p).replace(/-/g, '+').replace(/_/g, '/')); var a = new Uint8Array(b.length); for (var i = 0; i < b.length; i++) a[i] = b.charCodeAt(i); return a; }
    function reg() { return navigator.serviceWorker.register('/sw.js').then(function () { return navigator.serviceWorker.ready; }); }
    function draw(sub) {
      btn.textContent = sub ? 'Turn off' : 'Turn on'; btn.className = 'btn' + (sub ? '' : ' primary'); test.hidden = !sub;
      btn.onclick = function () {
        btn.disabled = true;
        (sub ? sub.unsubscribe().then(function () { return Core.post('/api/push', { action: 'unsubscribe', subscription: sub.toJSON() }); }).then(function () { return null; })
          : Notification.requestPermission().then(function (perm) {
            if (perm !== 'granted') throw new Error('notifications are blocked for Uniq in the phone\'s settings');
            return Core.get('/api/push').then(function (r) {
              if (!r.ok) throw new Error((r.data && r.data.error) || 'uniq-core refused');
              return reg().then(function (sw) { return sw.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(r.data.key) }); });
            }).then(function (ns) {
              return Core.post('/api/push', { action: 'subscribe', subscription: ns.toJSON() }).then(function (r) { if (!r.ok) throw new Error(r.data.error); toast('Notifications on'); return ns; });
            });
          })
        ).then(function (ns) { btn.disabled = false; draw(ns); }, function (e) { btn.disabled = false; toast(e.message, { bad: true }); });
      };
    }
    test.onclick = function () { Core.post('/api/push', { action: 'test' }).then(function (r) { toast(r.ok ? 'Sent: it can take a few seconds' : r.data.error, { bad: !r.ok }); }); };
    reg().then(function (sw) { return sw.pushManager.getSubscription(); }).then(draw, function () { draw(null); });
    return g;
  }
  function phoneGroup() {
    var g = group('Phone');
    g.id = 'phone-group';
    Core.get('/api/phone').then(function (r) { if (!r.ok) { g.remove(); return; } drawPhone(g, r.data); });
    return g;
  }
  function drawPhone(g, p) {
    clear(g); g.appendChild(el('h2', { text: 'Phone' }));
    var on = !!p.on;
    var sw = el('button', { class: 'switch', role: 'switch', 'aria-checked': String(on), 'aria-label': 'Phone access' }, [
      el('span', { class: 'sw-fill', 'aria-hidden': 'true' }), el('span', { class: 'sw-knob', 'aria-hidden': 'true' })]);
    sw.addEventListener('click', function () {
      sw.setAttribute('aria-checked', String(!on)); animateSwitch(sw, !on);
      Core.post('/api/phone', { on: !on }).then(function (r) {
        if (!r.ok) { toast((r.data && r.data.error) || 'uniq-core refused', { bad: true }); }
        setTimeout(function () { drawPhone(g, r.ok ? r.data : p); }, 320); // let the switch finish moving
      });
    });
    g.appendChild(settingRow('Use Uniq on your phone', on ? 'Point the phone camera at the code.' + (p.remote ? '' : ' Same Wi-Fi as this laptop.') : 'Opens Uniq on your phone over the home Wi-Fi with a private link. Nothing leaves your network.',
      el('div', { class: 'switch-wrap' }, [el('span', { class: 'switch-state', 'aria-hidden': 'true', text: on ? 'On' : 'Off' }), sw])));
    if (!on) return;
    if (p.error) { g.appendChild(el('p', { class: 'hint', text: 'Not reachable yet: ' + p.error })); return; }
    var img = el('img', { class: 'qr', alt: 'QR code that opens Uniq on the phone' });
    Core.blob('/api/phone/qr.png').then(function (u) { if (u) img.src = u; });
    g.appendChild(el('div', { class: 'phone-qr' }, [img, el('div', {}, [
      el('code', { text: p.addr }),
      el('p', { class: 'hint', text: (p.remote ? 'Works at home and away while the Tailscale app is on. ' : 'Home Wi-Fi only. ') +
        'The first time, Windows may ask whether Uniq may use private networks: allow it. On the iPhone: Share → Add to Home Screen for the app icon.' }),
      el('button', { class: 'btn sm', text: 'New link', onclick: function () {
        Core.post('/api/phone', { on: true, newToken: true }).then(function (r) { if (r.ok) { drawPhone(g, r.data); toast('New link made. Phones with the old one are logged out.'); } });
      } })
    ])]));
    // away from home: the always-on Pi relays Uniq over Tailscale, with https
    if (p.remote) {
      g.appendChild(settingRow('Away from home', 'Through the Pi on Tailscale: ' + p.remote, el('button', { class: 'btn sm', text: 'Remove', onclick: function () {
        Core.post('/api/phone', { remote: '' }).then(function (r) { if (r.ok) drawPhone(g, r.data); });
      } })));
      // the Pi fetches a backup of memory, chats and settings once a day
      var lb = p.lastBackup && p.lastBackup.indexOf('0001-') !== 0 ? new Date(p.lastBackup) : null;
      var fresh = lb && Date.now() - lb.getTime() < 48 * 3600 * 1000;
      g.appendChild(settingRow('Nightly backup', lb ? 'Last copy on the Pi: ' + lb.toLocaleString() : 'No copy on the Pi yet. If you set the Pi up before backups existed, run this on it once more:',
        el('span', { class: 'badge' + (fresh ? ' on' : ''), text: fresh ? 'on' : lb ? 'old' : 'off' })));
      if (!fresh && p.piCommand) g.appendChild(copyLine(p.piCommand));
      return;
    }
    g.appendChild(settingRow('Away from home', 'Use the always-on Pi with Tailscale. It also makes the link https, so the mic and notifications work on the phone.', el('span', { class: 'badge', text: 'off' })));
    if (p.piCommand) {
      g.appendChild(el('p', { class: 'hint', text: '1. Run this once on the Pi. It installs a small relay and points Tailscale Serve at it (port 8443, so nothing you already serve changes):' }));
      g.appendChild(copyLine(p.piCommand));
    }
    var rin = el('input', { class: 'text-in', placeholder: 'https://pi.your-tailnet.ts.net:8443', 'aria-label': 'Address the Pi printed' });
    var save = el('button', { class: 'btn primary', text: 'Save', onclick: function () {
      if (!rin.value.trim()) { toast('Paste the https address the Pi printed', { bad: true }); return; }
      Core.post('/api/phone', { remote: rin.value }).then(function (r) {
        if (!r.ok) { toast((r.data && r.data.error) || 'Not saved', { bad: true }); return; }
        drawPhone(g, r.data); toast('Saved. Scan the new code once on the phone.');
      });
    } });
    g.appendChild(el('p', { class: 'hint', text: '2. Paste the https address it prints:' }));
    g.appendChild(el('div', { class: 'core-form remote-form' }, [rin, save]));
  }
  function copyLine(text, label) {
    var b = el('button', { class: 'btn sm', text: 'Copy', onclick: function () { copyText(text); toast('Copied'); } });
    return el('div', { class: 'copy-line' }, [label ? el('b', { text: label }) : null, el('code', { text: text }), b].filter(Boolean));
  }

  // ---- settings: cluster (real when connected, simulated otherwise) ----
  function clusterGroup() {
    var g1 = group('Cluster');
    g1.id = 'cluster-group';
    if (Core.online) { realCluster(g1); return g1; }
    var ms = el('div', { class: 'machines' });
    [{ n: 'pc', d: 'i5-10400F · RTX 2060 · 16 GB', pct: 72 }, { n: 'box', d: 'Debian · RAM donor', pct: 61 }, { n: 'laptop', d: 'Debian · RAM donor', pct: 44 }, { n: 'control laptop', d: 'Windows · runs this app', pct: 18 }].forEach(function (m, i) {
      var st = i === 0 && state.settings.pcInUse ? 'gaming' : i === 3 ? 'online' : 'online';
      ms.appendChild(el('div', { class: 'machine', id: i === 0 ? 'machine-pc' : null }, [
        el('b', {}, [el('span', { class: 'mdot ' + st }), m.n]),
        el('small', { text: m.d }),
        el('small', { text: st === 'gaming' ? 'Gaming — out of the pool' : (m.pct + '% RAM used') }),
        el('div', { class: 'mem' }, el('i', { style: 'width:' + m.pct + '%' }))
      ]));
    });
    g1.appendChild(ms);
    g1.appendChild(settingRow('Model in use', 'Big model when the PC is free, small model when it\'s gaming.', el('span', { class: 'badge on', id: 'active-model', text: activeModel().name })));
    g1.appendChild(toggleRow('PC is gaming now', 'Simulate the PC leaving the pool. The app auto-switches to the small model.', 'pcInUse', function () {
      // update the pc card in place; re-rendering the page would kill the switch animation
      renderStatusbar(); $('#active-model').textContent = activeModel().name;
      var card = $('#machine-pc'); if (card) {
        var g = state.settings.pcInUse;
        card.querySelector('.mdot').className = 'mdot ' + (g ? 'gaming' : 'online');
        card.querySelectorAll('small')[1].textContent = g ? 'Gaming — out of the pool' : '72% RAM used';
      }
    }));
    g1.appendChild(toggleRow('Auto-switch model', 'Drop to the small model when the PC is busy, back to the big one when it\'s free.', 'autoSwitch', function () { $('#active-model').textContent = activeModel().name; }));
    g1.appendChild(sliderRow('SSD spillover', 'Last-resort swap if the model doesn\'t fit in RAM.', 'spilloverGB', 0, 8, 1, function (v) { return v + ' GB'; }));
    return g1;
  }
  function realCluster(g1) {
    var c = Core.cluster || { nodes: [] };
    var ms = el('div', { class: 'machines' });
    var label = { up: 'In the pool', partial: 'Partly up (one rpc-server down)', windows: 'In Windows: out of the pool', down: 'Offline' };
    (c.nodes || []).forEach(function (n) {
      var dot = n.state === 'up' ? 'online' : n.state === 'windows' ? 'gaming' : n.state === 'partial' ? 'busy' : 'off';
      var card = el('div', { class: 'machine' }, [
        el('b', {}, [el('span', { class: 'mdot ' + dot }), n.name]),
        el('small', { text: n.host }),
        el('small', { text: label[n.state] || n.state })
      ]);
      var sbox = el('div', { class: 'mstats', id: 'mstats-' + n.name });
      fillStats(sbox, n.stats || (Core.stats && Core.stats[n.name]));
      card.appendChild(sbox);
      if (n.state !== 'up' && n.canWake) card.appendChild(el('button', { class: 'btn sm', text: 'Wake', onclick: function () {
        Core.post('/api/cluster/wake', { node: n.name }).then(function (r) { toast(r.ok ? 'Wake-on-LAN packet sent to ' + n.name : (r.data.error || 'Could not wake ' + n.name), { bad: !r.ok }); });
      } }));
      ms.appendChild(card);
    });
    if (!(c.nodes || []).length) ms.appendChild(el('p', { class: 'hint', text: 'No nodes in uniq.json yet.' }));
    g1.appendChild(ms);
    var status = c.switching ? 'switching…' : c.waiting ? c.waiting : c.lastError ? 'error: ' + c.lastError : c.llamaOk ? 'answering' : (c.llamaMsg || 'not loaded');
    g1.appendChild(settingRow('Model in use', status, el('span', { class: 'badge on', id: 'active-model', text: c.model || 'none' })));
    var sel = el('select', { 'aria-label': 'Which model' });
    var choices = [['', 'Automatic (follows the PC)']];
    (c.models || [{ profile: 'big', name: 'the big model' }, { profile: 'small', name: 'the small model' }]).forEach(function (m) {
      choices.push([m.profile, 'Always ' + m.name + (m.tps ? ' · ' + speedText(m.tps) : '')]);
    });
    choices.forEach(function (o) { sel.appendChild(el('option', { value: o[0], text: o[1], selected: (c.manual || '') === o[0] ? '' : null })); });
    sel.addEventListener('change', function () {
      Core.post('/api/cluster/profile', { profile: sel.value }).then(function (r) { toast(r.ok ? 'Model choice saved' : (r.data.error || 'uniq-core refused'), { bad: !r.ok }); });
    });
    if (c.plan) g1.appendChild(planRow(c.plan));
    g1.appendChild(settingRow('Model choice', 'Automatic loads the big model when the PC is in Debian and the small one when it is in Windows. Pick one to keep it. One runs at a time; a switch takes a minute or two, never mid-answer.', sel));
    if (c.lastSwitch && c.lastSwitch.indexOf('0001') !== 0) g1.appendChild(el('p', { class: 'hint', text: 'Last switch: ' + new Date(c.lastSwitch).toLocaleString() }));
  }

  // live RAM / GPU / temperature on a machine card (uniq-core reads them over ssh every check)
  function fillStats(box, st) {
    clear(box);
    if (!st || !st.memTotalMB) return;
    var gbs = function (mb) { return (mb / 1024).toFixed(1); };
    var used = st.memTotalMB - st.memAvailMB;
    box.appendChild(bar('RAM', gbs(used) + ' / ' + gbs(st.memTotalMB) + ' GB', used / st.memTotalMB));
    (st.gpus || []).forEach(function (g) {
      box.appendChild(bar('GPU', gbs(g.memUsedMB) + ' / ' + gbs(g.memTotalMB) + ' GB · ' + g.utilPct + '%', g.memUsedMB / Math.max(1, g.memTotalMB)));
    });
    var bits = [];
    if (st.cpus) bits.push('load ' + st.load1.toFixed(1) + ' / ' + st.cpus);
    var temp = Math.max(st.tempC || 0, ((st.gpus || [])[0] || {}).tempC || 0);
    if (temp) bits.push(temp + '°C');
    if (st.swapUsedMB > 64) bits.push('swap ' + gbs(st.swapUsedMB) + ' GB');
    if (bits.length) box.appendChild(el('small', { class: temp >= 85 ? 'hot' : null, text: bits.join(' · ') }));
  }
  function bar(name, text, frac) {
    var pct = Math.round(Math.min(1, Math.max(0, frac)) * 100);
    return el('div', { class: 'mbar' + (pct >= 92 ? ' full' : '') }, [
      el('small', {}, [el('span', { text: name }), el('span', { text: text })]),
      el('div', { class: 'mem' }, el('i', { style: 'width:' + pct + '%' }))
    ]);
  }
  function planRow(p) {
    var badge = !p.known ? 'measuring' : p.fits ? 'fits' : p.swapOnly ? 'needs swap' : "doesn't fit";
    var g = el('div', {}, [settingRow('Layer split (' + p.profile + ')', p.note, el('span', { class: 'badge' + (p.fits && p.known ? ' on' : ''), text: badge }))]);
    if (p.known && (p.slots || []).length) {
      g.appendChild(el('p', { class: 'hint', text: p.slots.map(function (s) { return s.node + ' ' + s.kind + ' ' + s.shareGB + ' GB'; }).join(' · ') }));
    }
    return g;
  }

  // ---- settings ----
  function screenSettings() {
    setSessionName('Settings'); clear($('#badges'));
    var content = clear($('#content'));
    var inner = el('div', { class: 'content-inner' });
    inner.appendChild(el('h1', { class: 'page-title', text: 'Settings' }));

    inner.appendChild(coreGroup());
    if (Core.online) { inner.appendChild(checkGroup()); inner.appendChild(setupGroup()); inner.appendChild(phoneGroup()); inner.appendChild(notifyGroup()); }
    inner.appendChild(clusterGroup());

    // safety
    var g2 = group('Safety');
    g2.appendChild(settingRow('Default mode', 'How commands are approved.', (function () {
      var sel = el('select');
      [['ask', 'Ask — approve every command'], ['auto', 'Auto — ask only for risky ones'], ['bypass', 'Bypass — run everything']].forEach(function (o) { sel.appendChild(el('option', { value: o[0], text: o[1], selected: state.mode === o[0] ? '' : null })); });
      sel.addEventListener('change', function () { setMode(sel.value); });
      return sel;
    })()));
    g2.appendChild(el('div', { class: 'rule-list' }, [
      el('div', { class: 'rule' }, [el('span', { text: 'Two confirmations for / and System32' }), el('code', { text: 'root-confirm' })]),
      el('div', { class: 'rule' }, [el('span', { text: 'Never run: disk wipe, fork bomb, format' }), el('code', { text: 'block' })]),
      el('div', { class: 'rule' }, [el('span', { text: 'Pentest stays within the session scope' }), el('code', { text: 'scope' })])
    ]));
    // live rule tester
    var tester = el('div', { class: 'tester' });
    var ti = el('input', { class: 'field', placeholder: 'Type a command to see what Uniq would do', 'aria-label': 'Test a command', style: 'background:#070707;border:1px solid var(--border-strong);border-radius:8px;padding:9px 11px' });
    var out = el('div', { class: 'out', text: 'Verdict shows here.' });
    ti.addEventListener('input', function () {
      var v = Safety.classify(ti.value, { mode: state.mode, allowAlways: state.allowAlways });
      if (!ti.value.trim()) { out.textContent = 'Verdict shows here.'; out.style.color = 'var(--muted)'; return; }
      var colors = { block: 'var(--danger)', 'root-confirm': 'var(--danger)', ask: 'var(--waiting)', run: 'var(--term-green)' };
      out.style.color = colors[v.verdict];
      out.textContent = v.verdict.toUpperCase() + (v.reasons.length ? ' — ' + v.reasons.join('; ') : '');
    });
    tester.appendChild(ti); tester.appendChild(out);
    g2.appendChild(tester);
    inner.appendChild(g2);

    // appearance
    var g3 = group('Appearance');
    g3.appendChild(sliderRow('Wallpaper brightness', 'The ASCII hands behind the app.', 'wallpaper', 0, 1, 0.05, function (v) { return Math.round(v * 100) + '%'; }, function (v) { var wp = $('#wallpaper'); if (wp) wp.style.opacity = 0.25 + v * 0.75; }));
    g3.appendChild(toggleRow('Animations', 'Screen transitions, list slides and the wallpaper spark. Turn off to save battery.', 'animations', function () { WP && WP.setAnimated(state.settings.animations); applyAnimations(); }));
    inner.appendChild(g3);

    // data
    var g4 = group('Data');
    g4.appendChild(settingRow('Everything is local', 'Chats, memory and files live on this machine only.', el('span', { class: 'badge', text: 'on device' })));
    g4.appendChild(settingRow('Reset demo data', 'Restore the sample chats, memory and files.', el('button', { class: 'btn danger-outline', text: 'Reset', onclick: function () { dialog({ danger: true, title: 'Reset everything?', body: 'This clears your chats, memory and files and restores the demo data.', buttons: [{ label: 'Cancel' }, { label: 'Reset', kind: 'danger', onClick: function () { S.reset(); state = S.get(); toast('Reset done'); location.hash = '#/'; } }] }); } })));
    inner.appendChild(g4);

    inner.appendChild(el('p', { style: 'color:var(--faint);font-size:12px;text-align:center;margin-top:24px', text: Core.online ? 'Uniq — connected to uniq-core at ' + Core.url : 'Uniq — demo mode · start uniq-core for the real cluster' }));
    content.appendChild(inner);
    buildComposer({ hidden: true });
  }
  function group(title) { var g = el('div', { class: 'set-group' }); g.appendChild(el('h2', { text: title })); return g; }
  // tokens per second as words (a token is about 3/4 of a word)
  function speedText(tps) { var w = tps * 0.75; return (w >= 10 ? Math.round(w) : w.toFixed(1)) + ' words/s'; }
  function settingRow(title, sub, control) { return el('div', { class: 'set-row' }, [el('div', { class: 't' }, [el('b', { text: title }), el('small', { text: sub })]), control]); }
  // Settings switch. Animated with element.animate() on real child elements, so it
  // plays in every browser/webview and ignores the OS "reduce motion" setting.
  function animateSwitch(sw, on) {
    if (!sw.animate) return;
    var knob = sw.querySelector('.sw-knob'), fill = sw.querySelector('.sw-fill');
    var a = on ? 0 : 20, b = on ? 20 : 0, d = b - a;
    var ease = 'cubic-bezier(.34,1.56,.64,1)';
    knob.animate([
      { transform: 'translateX(' + a + 'px) scale(1,1)' },
      { transform: 'translateX(' + (a + d * .35) + 'px) scale(1.6,.7)', offset: .3 },
      { transform: 'translateX(' + (b + (on ? 3 : -3)) + 'px) scale(.85,1.15)', offset: .65 },
      { transform: 'translateX(' + b + 'px) scale(1.05,.95)', offset: .82 },
      { transform: 'translateX(' + b + 'px) scale(1,1)' }
    ], { duration: 520, easing: 'ease-out' });
    fill.animate([{ transform: 'scaleX(' + (on ? 0 : 1) + ')' }, { transform: 'scaleX(' + (on ? 1 : 0) + ')' }], { duration: 420, easing: 'cubic-bezier(.65,0,.35,1)' });
    var col = sw.classList.contains('danger') ? '255,82,82' : '255,255,255';
    sw.animate([{ boxShadow: '0 0 0 0 rgba(' + col + ',' + (on ? .7 : .3) + ')' }, { boxShadow: '0 0 0 ' + (on ? 14 : 8) + 'px rgba(' + col + ',0)' }], { duration: 650, easing: 'ease-out' });
    sw.animate([{ transform: 'scale(1)' }, { transform: 'scale(.9)', offset: .25 }, { transform: 'scale(1.06)', offset: .6 }, { transform: 'scale(1)' }], { duration: 450, easing: ease });
    var row = sw.closest('.set-row');
    if (row) row.animate([{ background: 'rgba(255,255,255,' + (on ? .09 : .04) + ')' }, { background: 'rgba(255,255,255,0)' }], { duration: 700, easing: 'ease-out' });
    var lab = row && row.querySelector('.switch-state');
    if (lab) lab.animate([{ opacity: 0, transform: 'translateY(10px) scale(.7)' }, { opacity: 1, transform: 'translateY(-3px) scale(1.15)', offset: .6 }, { opacity: 1, transform: 'none' }], { duration: 400, easing: 'ease-out' });
  }
  function toggleRow(title, sub, key, after, danger) {
    var sw = el('button', { class: 'switch' + (danger ? ' danger' : ''), role: 'switch', 'aria-checked': String(!!state.settings[key]), 'aria-label': title }, [
      el('span', { class: 'sw-fill', 'aria-hidden': 'true' }), el('span', { class: 'sw-knob', 'aria-hidden': 'true' })]);
    var state_ = el('span', { class: 'switch-state', 'aria-hidden': 'true', text: state.settings[key] ? 'On' : 'Off' });
    sw.addEventListener('click', function () {
      state.settings[key] = !state.settings[key];
      sw.setAttribute('aria-checked', String(state.settings[key]));
      state_.textContent = state.settings[key] ? 'On' : 'Off';
      animateSwitch(sw, state.settings[key]);
      S.save(); after && after();
    });
    return settingRow(title, sub, el('div', { class: 'switch-wrap' }, [state_, sw]));
  }
  function applyAnimations() { document.body.classList.toggle('no-anim', !state.settings.animations); }
  function sliderRow(title, sub, key, min, max, step, fmt, live) {
    var val = el('span', { class: 'badge', text: fmt(state.settings[key]) });
    var r = el('input', { type: 'range', min: min, max: max, step: step, value: state.settings[key], 'aria-label': title });
    r.addEventListener('input', function () { state.settings[key] = parseFloat(r.value); val.textContent = fmt(state.settings[key]); live && live(state.settings[key]); });
    r.addEventListener('change', function () { S.save(); });
    return settingRow(title, sub, el('div', { style: 'display:flex;gap:10px;align-items:center' }, [r, val]));
  }

  // =====================================================================
  //  STATUS BAR + CHROME
  // =====================================================================
  function renderStatusbar() {
    var sb = clear($('#statusbar'));
    var cluster = el('div', { style: 'display:flex;gap:10px;align-items:center' });
    cluster.appendChild(el('span', { style: 'color:var(--faint)', text: 'cluster' }));
    machines().forEach(function (m) {
      cluster.appendChild(el('span', { style: 'display:inline-flex;gap:5px;align-items:center' }, [el('span', { class: 'mdot ' + m.status }), el('span', { text: m.name + ' ' + m.status })]));
    });
    sb.appendChild(cluster);
    var tps = Core.online ? (lastTps ? lastTps.toFixed(1) : '0.0') : running ? (activeModel().name === 'Qwen 27B' ? (2 + Math.random() * 2).toFixed(1) : (9 + Math.random() * 6).toFixed(1)) : '0.0';
    sb.appendChild(el('span', { class: 'tps hide-sm', text: tps + ' tok/s' }));
    sb.appendChild(el('span', { class: 'spacer' }));
    sb.appendChild(el('button', { class: 'sb-btn core-chip' + (Core.online ? ' on' : ''), 'aria-label': 'uniq-core connection', title: Core.online ? 'Connected to uniq-core at ' + Core.url : 'Demo mode: uniq-core is not running at ' + Core.url,
      html: '<span class="mdot ' + (Core.online ? 'online' : 'off') + '"></span> ' + (Core.online ? 'core' : 'demo'), onclick: function () { location.hash = '#/settings'; } }));
    sb.appendChild(el('button', { class: 'sb-btn', 'aria-label': 'Change mode', html: 'mode: <span class="mode-chip">' + cap(state.mode) + '</span>', onclick: function () { location.hash = '#/settings'; } }));
    var am = activeModel();
    sb.appendChild(el('span', { class: 'hide-sm', text: am.name + (am.note ? ' (' + am.note + ')' : '') }));
    sb.appendChild(el('span', { style: 'color:var(--faint)', text: 'v0.8.0' }));
  }

  function renderNav() {
    var nav = clear($('#nav'));
    nav.appendChild(el('a', { class: 'nav-item new', href: '#/', html: '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M12 5v14M5 12h14"/></svg> New session', }));
    nav.lastChild.appendChild(el('span', { class: 'kbd', text: 'N' }));
    // Chats and Pentest are the two categories: each opens a new session of its
    // kind and switches the sidebar list to only that kind.
    [['#/new/chat', 'Chats', '<path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/>', 'chats'],
     ['#/new/pentest', 'Pentest', '<path d="M12 2 4 6v6c0 5 3.5 8 8 10 4.5-2 8-5 8-10V6z"/>', 'pentest'],
     ['#/memory', 'Memory graph', '<circle cx="5" cy="6" r="2"/><circle cx="19" cy="7" r="2"/><circle cx="12" cy="17" r="2"/><path d="M7 7l4 9M17 8l-4 8"/>'],
     ['#/files', 'Files', '<path d="M13 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V9z"/><path d="M13 2v7h7"/>'],
     ['#/tasks', 'Tasks', '<path d="M9 11l3 3L22 4"/><path d="M21 12v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11"/>']
    ].forEach(function (n) {
      var a = el('a', { class: 'nav-item', href: n[0], html: '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">' + n[2] + '</svg> ' + n[1] });
      if (n[3]) a.dataset.category = n[3];
      nav.appendChild(a);
    });
  }
  function category() { return state.settings.lastCategory === 'pentest' ? 'pentest' : 'chats'; }
  function setCategory(cat) {
    cat = cat === 'pentest' ? 'pentest' : 'chats';
    if (state.settings.lastCategory === cat) return;
    state.settings.lastCategory = cat;
    S.save();
    renderRecent(true);
  }
  function renderRecent(animate) {
    var cat = category();
    var label = $('.side-label');
    if (label) label.textContent = cat === 'pentest' ? 'recent pentests' : 'recent chats';
    var box = clear($('#recent'));
    var items = state.chats.filter(function (c) { return cat === 'pentest' ? c.kind === 'pentest' : c.kind !== 'pentest'; })
      .sort(function (a, b) { return b.updated - a.updated; }).slice(0, 12);
    items.forEach(function (c, i) {
      var a = el('a', { href: '#/' + (c.kind === 'pentest' ? 'pentest' : 'chat') + '/' + c.id }, [
        el('span', { class: 'kind-glyph', text: c.kind === 'agent' ? '>' : c.kind === 'pentest' ? '#' : '~' }),
        el('span', { class: 't', text: c.title })
      ]);
      if (animate) a.style.animationDelay = (i * 35) + 'ms';
      box.appendChild(a);
    });
    if (!items.length) box.appendChild(el('div', { class: 'recent-empty', text: cat === 'pentest' ? 'No pentests yet.' : 'No chats yet.' }));
    box.appendChild(el('a', { class: 'see-all', href: cat === 'pentest' ? '#/pentest' : '#/chats', text: 'See all ' + (cat === 'pentest' ? 'pentests' : 'chats') + ' →' }));
    box.classList.remove('swap');
    if (animate) { void box.offsetWidth; box.classList.add('swap'); }
    highlightNav();
  }
  function highlightNav() {
    var h = (location.hash || '#/').split('?')[0];
    var screen = document.body.dataset.screen;
    var inCategory = ['home', 'chat', 'chats', 'pentest'].indexOf(screen) !== -1;
    [].forEach.call(document.querySelectorAll('#nav .nav-item, .side-foot .nav-item'), function (a) {
      var href = a.getAttribute('href');
      a.removeAttribute('aria-current');
      if (a.dataset.category) {
        if (inCategory && a.dataset.category === category()) a.setAttribute('aria-current', 'page');
      } else if (href !== '#/' && h.indexOf(href) === 0) a.setAttribute('aria-current', 'page');
    });
    [].forEach.call(document.querySelectorAll('#recent a'), function (a) { a.removeAttribute('aria-current'); if (a.getAttribute('href') === h) a.setAttribute('aria-current', 'page'); });
  }

  // =====================================================================
  //  ROUTER
  // =====================================================================
  function buildCurrentComposer() {
    var h = location.hash || '#/';
    if (h === '#/' || h === '') { buildComposer({ kind: homeKind, placeholder: homeKind === 'pentest' ? 'Describe the target you\'re authorized to test' : homeKind === 'agent' ? 'Give it a job' : 'Ask anything' }); return; }
    var chat = activeChat();
    if (chat) { buildComposer({ chat: chat, placeholder: chat.kind === 'agent' ? 'Reply, or tell it what to change' : chat.kind === 'pentest' ? 'Next step (within scope ' + (chat.scope || 'none') + ')' : 'Reply' }); return; }
    buildComposer({ hidden: true });
  }

  function route() {
    var h = location.hash || '#/';
    document.body.classList.remove('drawer-open');
    var ds = $('.drawer-scrim'); if (ds) ds.remove();
    // restore body/content structure if graph replaced it
    if (!$('#content')) { var body = clear($('#body')); body.className = 'body'; body.appendChild(el('div', { class: 'content', id: 'content' })); }

    var screen = 'home';
    if (h === '#/' || h === '') { homeScreenReset(); screen = 'home'; screenHome(); }
    else if (h.indexOf('#/newchat') === 0 || h.indexOf('#/new/chat') === 0) { homeKind = 'chat'; setCategory('chats'); ensureContent(); location.replace('#/'); return; }
    else if (h.indexOf('#/new/pentest') === 0) { homeKind = 'pentest'; setCategory('pentest'); ensureContent(); location.replace('#/'); return; }
    else if (h.indexOf('#/chats') === 0) { screen = 'chats'; setCategory('chats'); ensureContent(); screenChats(); }
    else if (h.indexOf('#/pentest/new') === 0) { var c = newChat('pentest'); location.replace('#/pentest/' + c.id); return; }
    else if (h.indexOf('#/pentest/') === 0) { screen = 'chat'; setCategory('pentest'); ensureContent(); var pc = activeChat(); if (pc) renderChat(pc); else notFound(); }
    else if (h.indexOf('#/pentest') === 0) { screen = 'pentest'; setCategory('pentest'); ensureContent(); screenChats('pentest'); }
    else if (h.indexOf('#/chat/') === 0) { screen = 'chat'; ensureContent(); var cc = activeChat(); if (cc) { setCategory(cc.kind === 'pentest' ? 'pentest' : 'chats'); renderChat(cc); } else notFound(); }
    else if (h.indexOf('#/memory') === 0) { screen = 'memory'; screenMemory(); }
    else if (h.indexOf('#/files') === 0) { screen = 'files'; ensureContent(); screenFiles(); }
    else if (h.indexOf('#/settings') === 0) { screen = 'settings'; ensureContent(); screenSettings(); }
    else if (h.indexOf('#/tasks') === 0) { screen = 'tasks'; ensureContent(); screenTasks(); }
    else { ensureContent(); notFound(); }

    document.body.dataset.screen = screen;
    // screen-enter animation (skipped when Animations is off via body.no-anim)
    var target = screen === 'memory' ? $('#body') : $('#content');
    if (target) { target.classList.remove('enter'); void target.offsetWidth; target.classList.add('enter'); }
    if (screen !== 'memory') { if (graph) { graph.destroy(); graph = null; } buildCurrentComposer(); }
    renderRpanel();
    highlightNav();
    renderStatusbar();
    renderBypassStrip();
    window.scrollTo(0, 0);
  }
  function ensureContent() { if (!$('#content')) { var body = clear($('#body')); body.className = 'body'; body.appendChild(el('div', { class: 'content', id: 'content' })); } }
  function homeScreenReset() { ensureContent(); }
  function notFound() { var content = clear($('#content')); content.appendChild(el('div', { class: 'content-inner' }, el('div', { class: 'empty', html: '<pre>404</pre>That page moved or never existed. <a href="#/" style="color:var(--text)">Go home</a>' }))); }

  function renderRpanel() {
    var body = $('#body');
    var existing = $('.rpanel'); if (existing) existing.remove();
    if (!state.settings.rightPanel) return;
    var chat = activeChat();
    var panel = el('div', { class: 'rpanel' });
    panel.appendChild(el('section', {}, [el('h3', { text: 'this session' })].concat(
      chat ? [
        ctxRow('type', chat.kind), ctxRow('messages', String(chat.messages.length)),
        chat.scope ? ctxRow('scope', chat.scope) : null,
        ctxRow('started', new Date(chat.created).toLocaleDateString())
      ].filter(Boolean) : [el('p', { style: 'color:var(--muted)', text: 'No session open.' })]
    )));
    var am = activeModel();
    var used = chat ? contextUsed(chat) : 12;
    panel.appendChild(el('section', {}, [el('h3', { text: 'model memory' }),
      el('div', { class: 'ctx-bar' }, el('i', { style: 'width:' + used + '%;background:' + (used > 90 ? 'var(--danger)' : used > 70 ? 'var(--waiting)' : 'var(--accent)') })),
      el('p', { style: 'color:var(--muted);font-size:13px', text: Math.round(used * 1.28) + 'k of 128k tokens · ' + am.name })]));
    panel.appendChild(el('section', {}, [el('h3', { text: 'cluster' })].concat(machines().map(function (m) { return ctxRow(m.name, m.status); }))));
    body.appendChild(panel);
  }
  function ctxRow(k, v) { return el('div', { class: 'ctx-row' }, [el('b', { text: k }), el('span', { text: v })]); }

  // =====================================================================
  //  GLOBAL CHROME WIRING
  // =====================================================================
  function wire() {
    // sound
    var snd = $('#btn-sound');
    function paintSound() { snd.setAttribute('aria-pressed', String(state.sound)); snd.classList.toggle('muted-state', !state.sound); }
    snd.addEventListener('click', function () { state.sound = !state.sound; S.save(); paintSound(); toast(state.sound ? 'Sound on' : 'Sound off'); });
    paintSound();
    // rpanel
    var rp = $('#btn-rpanel');
    rp.addEventListener('click', function () { state.settings.rightPanel = !state.settings.rightPanel; rp.setAttribute('aria-pressed', String(state.settings.rightPanel)); S.save(); renderRpanel(); });
    rp.setAttribute('aria-pressed', String(state.settings.rightPanel));
    // profile
    $('#btn-profile').addEventListener('click', function () { dialog({ title: 'You', body: 'Local profile. On the real build this holds your identity file (how Uniq talks to you) and the About-you memory.', buttons: [{ label: 'Open memory', kind: 'primary', onClick: function () { location.hash = '#/memory'; } }, { label: 'Close' }] }); });
    // top stop
    $('#top-stop').addEventListener('click', stopRun);
    // session name menu
    $('#session-name').addEventListener('click', function () {
      var chat = activeChat();
      dialog({ title: chat ? 'Session' : 'New session', body: chat ? 'Rename, branch or delete this session.' : 'Start a new session from the home screen.',
        buttons: chat ? [
          { label: 'Rename', kind: 'primary', onClick: function () { renameChat(chat); } },
          { label: 'Delete', kind: 'danger', onClick: function () { dialog({ danger: true, title: 'Delete session?', body: 'This removes the chat.', buttons: [{ label: 'Cancel' }, { label: 'Delete', kind: 'danger', onClick: function () { state.chats = state.chats.filter(function (c) { return c.id !== chat.id; }); S.save(); location.hash = '#/'; } }] }); } },
          { label: 'Close' }
        ] : [{ label: 'New session', kind: 'primary', onClick: function () { location.hash = '#/'; } }, { label: 'Close' }] });
    });
    // search
    $('#btn-search').addEventListener('click', openSearch);
    // drawer (mobile)
    $('#btn-drawer').addEventListener('click', openDrawer);
    // keyboard
    document.addEventListener('keydown', function (e) {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') { e.preventDefault(); openSearch(); }
      if (e.key === 'Escape' && running) stopRun();
      if (!/input|textarea|select/i.test((e.target.tagName || '')) && e.key.toLowerCase() === 'n' && !e.ctrlKey && !e.metaKey) { location.hash = '#/'; }
    });
    window.addEventListener('resize', function () { renderWordmark(); });
  }
  function renameChat(chat) {
    var input = el('input', { value: chat.title, style: 'width:100%;background:#070707;border:1px solid var(--border-strong);border-radius:8px;padding:9px 11px' });
    dialog({ title: 'Rename session', body: input, buttons: [{ label: 'Cancel' }, { label: 'Save', kind: 'primary', onClick: function () { chat.title = input.value || chat.title; S.save(); renderRecent(); route(); } }] });
    setTimeout(function () { input.focus(); input.select(); }, 30);
  }
  function openDrawer() {
    document.body.classList.add('drawer-open');
    var scrim = el('div', { class: 'drawer-scrim', onclick: function () { document.body.classList.remove('drawer-open'); scrim.remove(); } });
    document.body.appendChild(scrim);
  }
  function openSearch() {
    var input = el('input', { type: 'search', placeholder: 'Search chats and memory', style: 'width:100%;background:#070707;border:1px solid var(--border-strong);border-radius:8px;padding:11px 13px;font-size:15px' });
    var results = el('div', { style: 'margin-top:12px;display:flex;flex-direction:column;gap:4px;max-height:50vh;overflow:auto' });
    var body = el('div', {}, [input, results]);
    var close = dialog({ title: 'Search', body: body, buttons: [{ label: 'Close' }] });
    function draw() {
      var q = input.value.toLowerCase(); clear(results);
      if (!q) return;
      var hits = [];
      state.chats.forEach(function (c) { if ((c.title + ' ' + c.messages.map(function (m) { return m.text || plain(m); }).join(' ')).toLowerCase().indexOf(q) !== -1) hits.push({ t: c.title, s: 'chat · ' + ago(c.updated), h: '#/' + (c.kind === 'pentest' ? 'pentest' : 'chat') + '/' + c.id }); });
      state.memory.nodes.forEach(function (n) { if ((n.label + ' ' + (n.desc || '')).toLowerCase().indexOf(q) !== -1) hits.push({ t: n.label, s: 'memory · ' + n.type, h: '#/memory?n=' + n.id }); });
      function paint() {
        clear(results);
        hits.slice(0, 30).forEach(function (r) { var a = el('a', { class: 'row', href: r.h, onclick: function () { close(); } }, [el('div', { class: 't' }, [el('b', { html: hl(r.t, q) }), el('small', { text: r.s })])]); results.appendChild(a); });
        if (!hits.length) results.appendChild(el('div', { style: 'color:var(--muted);padding:10px', text: 'No matches' }));
      }
      paint();
      if (Core.online && q.length > 1) {
        var asked = input.value;
        Promise.all([Core.get('/api/chats/search?q=' + encodeURIComponent(q)), Core.get('/api/memory?q=' + encodeURIComponent(q) + '&limit=8')]).then(function (rs) {
          if (input.value !== asked) return;
          var seenChat = {}; hits.forEach(function (h) { seenChat[h.h] = 1; });
          (rs[0].ok ? rs[0].data : []).forEach(function (h) {
            var href = '#/' + (h.kind === 'pentest' ? 'pentest' : 'chat') + '/' + h.chatId;
            if (seenChat[href]) return;
            hits.push({ t: h.title, s: 'old chat · ' + h.snippet, h: S.chat(h.chatId) ? href : '#/chats' });
          });
          (rs[1].ok ? rs[1].data : []).forEach(function (e) { hits.push({ t: e.subject + (e.key ? ' / ' + e.key : ''), s: 'shared memory · ' + e.value, h: '#/memory?n=' + e.id }); });
          paint();
        });
      }
    }
    input.addEventListener('input', draw);
    setTimeout(function () { input.focus(); }, 30);
  }

  // =====================================================================
  //  BOOT
  // =====================================================================
  function boot() {
    var res = S.load();
    state = S.get();
    // opened from the phone QR code (?t=token). The token stays in the address on
    // purpose: iOS starts a home-screen app from the address it was added from.
    var tok = /[?&]t=([A-Za-z0-9_-]+)/.exec(location.search) || /^#token=([A-Za-z0-9_-]+)/.exec(location.hash);
    // Only take it when it is a link not seen before, so a token typed in Settings
    // (after New link) is not overwritten by the old one in the home-screen address.
    if (tok && tok[1] !== state.settings.urlToken) { state.settings.coreToken = tok[1]; state.settings.urlToken = tok[1]; S.save(); }
    if (tok && /^#token=/.test(location.hash)) history.replaceState(null, '', location.pathname + location.search + '#/');
    document.body.dataset.mode = state.mode;
    if (WP) {
      WP.init($('#wallpaper'));
      var wp = $('#wallpaper'); wp.style.opacity = 0.25 + state.settings.wallpaper * 0.75;
      WP.setAnimated(state.settings.animations);
    }
    S.on(function (ev) { if (ev === 'save-error') toast('Could not save — storage may be full.', { bad: true }); });
    listFilter = state.settings.lastChatFilter || 'all';
    if (state.settings.lastCategory === 'pentest') homeKind = 'pentest';
    applyAnimations();
    renderNav(); renderRecent(); wire();
    window.addEventListener('hashchange', route);
    route();
    connectCore();
    if (res.recovered) toast('Your saved data was unreadable, so Uniq restored the demo set.', { bad: true, ms: 6000 });
  }
  function connectCore() {
    Core.on('status', function (online) {
      // tell the user once when the tray app updated itself
      var b = online && Core.info && Core.info.build;
      if (b && b !== 'dev') {
        var seen = localStorage.getItem('uniq.build');
        if (seen && seen !== b) toast('Uniq updated to build ' + b, { ms: 6000 });
        localStorage.setItem('uniq.build', b);
      }
      renderStatusbar(); renderRpanel();
      toast(online ? 'Connected to uniq-core: real model and commands' : 'uniq-core went offline. Demo mode until it is back.', { bad: !online });
      var sc = document.body.dataset.screen;
      if (sc === 'settings' || sc === 'tasks' || sc === 'memory') route();
      if (online) { state.chats.forEach(function (c) { syncChat(c); }); resumeAnswers(); }
    });
    Core.on('cluster', function () {
      renderStatusbar();
      var g = $('#cluster-group');
      if (g && document.body.dataset.screen === 'settings' && !g.contains(document.activeElement)) g.replaceWith(clusterGroup());
    });
    Core.on('stats', function (m) {
      Core.stats = Object.assign(Core.stats || {}, m);
      Object.keys(m).forEach(function (name) { var b = $('#mstats-' + name); if (b) fillStats(b, m[name]); });
    });
    Core.on('task', function (t) {
      if (document.body.dataset.screen === 'tasks') drawTaskList();
      if (t.status === 'done' || t.status === 'failed') {
        toast('Task ' + t.status + ': ' + t.title, { bad: t.status === 'failed', ms: 6000 });
      }
    });
    Core.start(coreUrl(), state.settings.coreToken);
  }
  // Served by uniq-core itself (Uniq.exe opens http://127.0.0.1:7777/): talk to where the page came from.
  function coreUrl() {
    var u = state.settings.coreUrl;
    if (/^https?:$/.test(location.protocol) && (!u || u === 'http://127.0.0.1:7777')) return location.origin;
    return u;
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', boot); else boot();

  // expose a little for the stress test
  window.__uniq = { state: function () { return state; }, route: route, toast: toast, classify: Safety.classify, core: Core, toLLM: toLLM };
})();
