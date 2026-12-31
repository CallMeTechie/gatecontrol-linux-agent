'use strict';

(() => {
  const L = TEXTS[document.documentElement.lang === 'de' ? 'de' : 'en'];
  const $ = (id) => document.getElementById(id);
  const LAN = document.documentElement.dataset.lan; // open in the network until then
  const ICONS = {
    shield: ['M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10zM9 12l2 2 4-4', 17], check: ['M20 6 9 17l-5-5', 26], tick: ['M20 6 9 17l-5-5', 13], cross: ['M18 6 6 18M6 6l12 12', 13],
    run: ['M21 12a9 9 0 1 1-3-6.7L21 8M21 3v5h-5', 13], again: ['M21 12a9 9 0 1 1-3-6.7L21 8M21 3v5h-5', 15], info: ['M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0zM12 11v5M12 8h.01', 15],
    warn: ['M12 3 2 20h20zM12 10v4M12 17h.01', 18], globe: ['M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0zM2 12h20M12 2c3 3 4 6 4 10s-1 7-4 10c-3-3-4-6-4-10s1-7 4-10z', 16],
    copy: ['M9 9h12v12H9zM15 9V3H3v12h6', 15], link: ['M10 14a5 5 0 0 0 7 0l3-3a5 5 0 0 0-7-7l-1 1M14 10a5 5 0 0 0-7 0l-3 3a5 5 0 0 0 7 7l1-1', 15], lock: ['M5 11h14v10H5zM8 11V7a4 4 0 0 1 8 0v4', 15],
  };
  const icon = (name) => {
    const NS = 'http://www.w3.org/2000/svg', s = document.createElementNS(NS, 'svg'), p = document.createElementNS(NS, 'path');
    const a = { width: ICONS[name][1], height: ICONS[name][1], viewBox: '0 0 24 24', fill: 'none', stroke: 'currentColor', 'stroke-width': 2, 'stroke-linecap': 'round', 'stroke-linejoin': 'round', 'aria-hidden': 'true' };
    Object.keys(a).forEach((k) => s.setAttribute(k, a[k]));
    p.setAttribute('d', ICONS[name][0]);
    s.append(p);
    return s;
  };
  // text only, never markup
  const el = (tag, props, ...children) => { const n = Object.assign(document.createElement(tag), props); n.append(...children.filter((c) => c != null)); return n; };

  document.title = L.title;
  document.querySelectorAll('[data-t]').forEach((n) => { n.textContent = L[n.dataset.t]; });
  document.querySelectorAll('[data-icon]').forEach((n) => { n.append(icon(n.dataset.icon)); });
  $('copy-text').textContent = L.copy;

  // ── the agent ──
  // kept for this tab and this address with its port only: a reload goes on
  let session = sessionStorage.getItem('session');
  async function api(path, body) {
    const o = { headers: { 'X-GateControl-Setup': session || 'none' }, cache: 'no-store', credentials: 'omit' };
    if (body) { o.method = 'POST'; o.headers['Content-Type'] = 'application/json'; o.body = JSON.stringify(body); }
    let r;
    try { r = await (await fetch('/api/' + path, o)).json(); } catch { throw new Error('gone'); }
    if (!r.ok) throw new Error(r.code);
    return r.data;
  }

  const SECTIONS = ['wait', 'closed', 'pin', 'computer', 'connect', 'check', 'done'];
  let now = 'wait', timer = null, info = null;
  function show(name, step) {
    const other = now !== name;
    now = name;
    SECTIONS.forEach((s) => { $('s-' + s).hidden = s !== name; });
    $('steps').hidden = step === undefined;
    if (step !== undefined) {
      $('steps').replaceChildren(...L.steps.map((t, i) => {
        const li = el('li', { className: i < step ? 'ok' : i === step ? 'on' : '' }, el('i', {}, i < step ? icon('tick') : String(i + 1)), el('span', { textContent: t }));
        if (i === step) li.setAttribute('aria-current', 'step');
        return li;
      }));
    }
    if (other) { const h = $('s-' + name).querySelector('h1'); if (h) h.focus(); }
  }
  function closed(reason) {
    clearTimeout(timer);
    const w = { closed: [L.closed, L.closed_text], taken: [L.taken, L.taken_text], shut: [L.shut, L.shut_text] }[reason] || [L.gone, LAN ? L.lan_gone_text : L.gone_text];
    $('closed-title').textContent = w[0];
    $('closed-text').textContent = w[1];
    show('closed');
  }
  function problem(id, p) {
    const box = $(id);
    box.hidden = !p;
    if (p) { const i = el('span', {}, icon('warn')); i.dataset.icon = 'warn'; box.replaceChildren(i, el('span', {}, el('b', { textContent: p.title }), p.text)); }
  }

  // ── the number in the console (only in the network) ──
  const digits = LAN ? [0, 1, 2, 3, 4, 5].map((i) => {
    const n = el('input', { type: 'text', inputMode: 'numeric', autocomplete: 'off', maxLength: 7 });
    n.setAttribute('aria-label', L.pin_n(i + 1));
    n.addEventListener('input', () => {
      const v = n.value.replace(/\D/g, '');
      n.value = v.slice(0, 1);
      [...v.slice(1)].forEach((d, k) => { if (digits[i + 1 + k]) digits[i + 1 + k].value = d; });
      if (v) digits[Math.min(i + v.length, 5)].focus();
    });
    n.addEventListener('focus', () => n.select());
    n.addEventListener('keydown', (e) => { if (e.key === 'Backspace' && !n.value && i) { e.preventDefault(); digits[i - 1].value = ''; digits[i - 1].focus(); } });
    return n;
  }) : [];
  $('pin').append(...digits);
  $('pin').setAttribute('aria-label', L.pin);
  $('pin-until').textContent = L.pin_until(LAN);
  $('s-pin').addEventListener('submit', async (e) => {
    e.preventDefault();
    const pin = digits.map((d) => d.value).join('');
    if (pin.length < 6) { digits[pin.length].focus(); return; }
    problem('p-pin', null);
    try {
      const r = await api('pin', { pin });
      if (r.taken) { closed('taken'); return; }
      if (!r.ok && !r.left) { closed('shut'); return; }
      if (!r.ok) { problem('p-pin', { title: L.pin_wrong, text: L.pin_left(r.left) }); digits.forEach((d) => { d.value = ''; }); digits[0].focus(); return; }
      session = r.session;
      sessionStorage.setItem('session', session);
      await inside();
    } catch (x) { closed(x.message); }
  });

  // ── 1. this computer ──
  function fill() {
    $('name').value = info.name;
    $('accounts').replaceChildren(...(info.accounts || []).map((a, i) => {
      const text = a.kind === 'new' ? L.new_text(a.name) : L[(a.kind === 'own' ? 'own' : 'other') + (a.admin ? '_admin' : '')];
      return el('label', { className: 'choice' }, el('input', { type: 'radio', name: 'account', value: a.name, checked: i === 0 }),
        el('span', {}, el('b', { textContent: a.kind === 'new' ? L.new_title : a.name }), el('small', { textContent: text })));
    }));
    $('any').hidden = !info.anyAccount;
    $('desktop').disabled = !info.desktop;
    $('desktop-sub').textContent = info.desktop ? L.desktop_sub : L.desktop_none;
  }
  $('s-computer').addEventListener('submit', async (e) => {
    e.preventDefault();
    problem('p-name', null);
    try {
      const r = await api('name', { name: $('name').value });
      if (!r.found) { problem('p-name', r.problem); $('name').focus(); return; }
    } catch (x) { closed(x.message); return; }
    show('connect', 1);
    if (!LAN) $('server').focus();
    if (found) pair(); else pairing(null);
  });

  // ── 2. confirm ──
  const order = () => {
    const account = document.querySelector('input[name=account]:checked');
    return { name: $('name').value.trim(), account: account ? account.value : '', tmux: $('tmux').checked, desktop: $('desktop').checked, server: $('server').value.trim() };
  };
  let asked = '', found = '', byCode = false;
  function tab(code) {
    byCode = code;
    $('t-phone').setAttribute('aria-selected', String(!code));
    $('t-code').setAttribute('aria-selected', String(code));
    $('t-phone').tabIndex = code ? -1 : 0;
    $('t-code').tabIndex = code ? 0 : -1;
    $('phone').hidden = code;
    $('by-code').hidden = !code;
    $('go').hidden = !code && !$('waits').hidden;
    $('go').textContent = code ? L.go : again ? L.new_code : L.show_code;
  }
  $('t-phone').addEventListener('click', () => { problem('p-connect', null); tab(false); if (found) pair(); });
  $('t-code').addEventListener('click', () => { problem('p-connect', null); tab(true); $('code').focus(); });
  $('tabs').addEventListener('keydown', (e) => { if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') { const n = byCode ? $('t-phone') : $('t-code'); n.click(); n.focus(); } });
  // what is to be confirmed. undefined: it is being asked for, null: nothing
  let again = false, drawn = '';
  function pairing(p, over) {
    again = !!over;
    $('phone-first').hidden = p !== null || again;
    $('pairing').hidden = !p;
    $('waits').hidden = p === null;
    $('waits-text').textContent = p ? L.waits : L.asks;
    tab(byCode);
    if (!p || drawn === p.code + p.name + p.account) { if (!p) drawn = ''; return; }
    drawn = p.code + p.name + p.account;
    $('pair-code').textContent = p.code;
    const b = L.only_if;
    $('only-if').replaceChildren(b[0], el('b', { textContent: p.name }), b[1], el('b', { textContent: L.account_is(p.account) }), b[2]);
    $('pair-link').hidden = !p.link.startsWith('https://');
    if (!$('pair-link').hidden) $('pair-link').href = p.link;
    const NS = 'http://www.w3.org/2000/svg', q = p.qr || [], svg = document.createElementNS(NS, 'svg'), d = document.createElementNS(NS, 'path');
    svg.setAttribute('viewBox', `0 0 ${q.length} ${q.length}`);
    svg.setAttribute('shape-rendering', 'crispEdges');
    svg.setAttribute('role', 'img');
    svg.setAttribute('aria-label', 'QR');
    d.setAttribute('d', q.map((row, y) => [...row.matchAll(/1+/g)].map((m) => `M${m.index} ${y}h${m[0].length}v1h-${m[0].length}z`).join('')).join(''));
    d.setAttribute('fill', '#111');
    svg.append(d);
    $('qr').replaceChildren(svg);
    $('qr').hidden = !q.length;
  }
  async function pair() {
    problem('p-connect', null);
    pairing(undefined);
    try { draw(await api('pair', order())); } catch (x) {
      if (x.message === 'busy') poll();
      else if (x.message === 'too_many') { await poll(); problem('p-connect', { title: L.too_many, text: L.too_many_text }); } else closed(x.message);
    }
  }
  async function look() {
    const v = $('server').value.trim();
    if (!v || v === asked) return;
    asked = v;
    found = '';
    $('found').hidden = true;
    try {
      const r = await api('probe', { server: v });
      if ($('server').value.trim() !== v || now !== 'connect') return;
      problem('p-connect', r.found ? null : r.problem);
      if (!r.found) return;
      found = v;
      $('found').replaceChildren(icon('tick'), L.found);
      $('found').hidden = false;
      if (!byCode) await pair();
    } catch (e) { if (e.message === 'gone' || e.message === 'closed') closed(e.message); }
  }
  let typing = null;
  $('server').addEventListener('input', () => { $('found').hidden = true; asked = ''; found = ''; $('tabs').hidden = false; pairing(null); problem('p-connect', null); clearTimeout(typing); typing = setTimeout(look, 900); });
  $('server').addEventListener('change', () => { clearTimeout(typing); look(); });
  $('code').addEventListener('change', () => {
    const k = $('code').value.replace(/[\s–-]/g, '').toUpperCase();
    if (/^[0-9A-F]{16}$/.test(k)) $('code').value = k.match(/.{4}/g).join('-');
  });
  $('back').addEventListener('click', () => show('computer', 0));
  $('s-connect').addEventListener('submit', async (e) => {
    e.preventDefault();
    clearTimeout(typing);
    problem('p-connect', null);
    if (!byCode) {
      if (found) { await pair(); return; }
      if (!$('server').value.trim()) { $('server').focus(); return; }
      asked = '';
      await look();
      return;
    }
    $('go').disabled = true;
    try {
      draw(await api('connect', { ...order(), code: $('code').value }));
    } catch (x) {
      if (x.message === 'busy') poll(); else closed(x.message);
    } finally { $('go').disabled = false; }
  });

  // ── 3. check ──
  let last = null;
  function draw(s) {
    last = s;
    clearTimeout(timer);
    if (s.phase === 'done') { finish(s.result); return; }
    const p = s.problem;
    if (s.phase === 'waiting') {
      if (now === 'wait') { // opened anew
        if (s.pairing) { $('server').value = s.pairing.server.replace(/^https:\/\//, ''); $('name').value = s.pairing.name; asked = found = $('server').value; }
        show('connect', 1);
      }
      if (now === 'check') show('connect', 1);
      pairing(s.pairing || undefined);
      timer = setTimeout(poll, 1000);
      return;
    }
    // confirming did not work out: a new code
    if (s.phase === 'failed' && !s.signedIn && (p.step === 'pair' || (s.paired && p.step === 'code'))) {
      show('connect', 1);
      pairing(null, true);
      tab(false);
      problem('p-connect', p);
      return;
    }
    if (s.phase === 'idle' && s.noPairing && now === 'connect') { // an older GateControl: the setup code, as it was
      $('tabs').hidden = true;
      pairing(null);
      tab(true);
      return;
    }
    // before the code is used every entry can be changed
    if (s.phase === 'failed' && !s.signedIn && (p.step === 'name' || p.step === 'server' || p.step === 'code')) {
      if (p.step === 'name') { show('computer', 0); problem('p-name', p); return; }
      show('connect', 1);
      if (p.step === 'code') tab(true); else pairing(null);
      problem('p-connect', p);
      if (p.step === 'code') $('code').value = '';
      $(p.step).focus();
      return;
    }
    if (s.phase === 'idle') { show('computer', 0); return; }
    show('check', 2);
    const bad = s.phase === 'failed';
    $('check-title').textContent = bad ? L.failed : L.working;
    // after a problem the list ends there
    const stop = s.steps.findIndex((x) => x.state === 'bad');
    const steps = stop < 0 ? s.steps : s.steps.slice(0, stop + 1);
    $('list').replaceChildren(...steps.map((x) => el('div', { className: 'item ' + x.state },
      el('i', {}, x.state === 'ok' ? icon('tick') : x.state === 'bad' ? icon('cross') : x.state === 'run' ? icon('run') : null),
      el('span', {}, el('b', { textContent: x.title }), x.text ? el('small', { textContent: x.text }) : null))));
    const running = steps.find((x) => x.state === 'run'), say = running ? running.title : '';
    if ($('live').textContent !== say) $('live').textContent = say;
    if (bad !== !$('p-check').hidden || bad) { if (!bad || $('p-check').dataset.code !== p.code) { problem('p-check', p); $('p-check').dataset.code = bad ? p.code : ''; } }
    $('stays').hidden = !(bad && s.signedIn);
    $('route').hidden = bad;
    $('check-buttons').hidden = !bad;
    $('edit').hidden = s.signedIn;
    $('again').hidden = bad && !p.step;
    if (!bad) { $('details').hidden = true; $('copy-text').textContent = L.copy; }
    if (!bad || s.signedIn) timer = setTimeout(poll, 1000);
  }
  async function poll() {
    clearTimeout(timer);
    try { draw(await api('state')); } catch (e) { closed(e.message); }
  }
  $('edit').addEventListener('click', () => show('computer', 0));
  $('again').addEventListener('click', async () => {
    if (!last.signedIn && last.paired) { pair(); return; }
    if (!last.signedIn) { $('s-connect').requestSubmit(); return; } // the entries are still there
    try { await api('again', {}); timer = setTimeout(poll, 300); } catch (e) { closed(e.message); }
  });
  $('copy').addEventListener('click', async () => {
    const t = last.problem.title + '\n' + last.details;
    try { await navigator.clipboard.writeText(t); $('copy-text').textContent = L.copied; } catch {
      $('details').value = t; $('details').hidden = false; $('details').select();
    }
  });

  // ── 4. done ──
  function finish(r) {
    const rows = [[L.r_name, r.name], [L.r_account, L.account_is(r.account)], [L.r_desktop, r.desktop ? L.shared : L.not_shared]];
    if (!r.open) rows.push([L.r_open, L.code_only]);
    $('result').replaceChildren(...rows.flatMap(([k, v]) => [el('dt', { textContent: k }), el('dd', { textContent: v })]));
    $('notes').replaceChildren(...(r.notes || []).map((n) => { const i = el('span', {}, icon('info')); i.dataset.icon = 'info'; return el('div', { className: 'note' }, i, el('span', { textContent: n })); }));
    if (r.url.startsWith('https://')) $('link').href = r.url; else $('link').hidden = true;
    $('code').value = '';
    sessionStorage.clear();
    show('done', 3);
  }

  async function inside() {
    info = await api('info');
    fill();
    if (info.lan) { // one GateControl, and never a setup code over the network
      $('server').value = found = asked = info.server.replace(/^https:\/\//, '');
      $('server').readOnly = true;
      $('found').replaceChildren(icon('lock'), L.fixed);
      $('found').hidden = false;
      $('tabs').hidden = true;
    }
    draw(await api('state'));
  }
  tab(false);
  pairing(null);
  (async () => {
    const key = location.hash.slice(1);
    // the key does not stay in the address or the history
    if (key) history.replaceState(null, '', '/');
    try {
      // the first answer may be the end already, and the page closes with it: everything it is written with has to be here
      await Promise.race([Promise.all([document.fonts.load('16px Hanken'), document.fonts.load('16px Mono')]).catch(() => {}), new Promise((r) => { setTimeout(r, 3000); })]);
      if (key) {
        try { session = (await api('open', { key })).session; sessionStorage.setItem('session', session); } catch (e) { if (e.message !== 'closed') throw e; } // (used by this tab already: its session decides)
      }
      await inside();
    } catch (e) {
      if (LAN && e.message === 'closed') { show('pin'); digits[0].focus(); } else closed(e.message);
    }
  })();
})();
