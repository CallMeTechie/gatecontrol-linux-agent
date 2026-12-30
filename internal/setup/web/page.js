'use strict';

(() => {
  const L = TEXTS[document.documentElement.lang === 'de' ? 'de' : 'en'];
  const $ = (id) => document.getElementById(id);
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

  const SECTIONS = ['wait', 'closed', 'computer', 'connect', 'check', 'done'];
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
    const gone = reason !== 'closed';
    $('closed-title').textContent = gone ? L.gone : L.closed;
    $('closed-text').textContent = gone ? L.gone_text : L.closed_text;
    show('closed');
  }
  function problem(id, p) {
    const box = $(id);
    box.hidden = !p;
    if (p) { const i = el('span', {}, icon('warn')); i.dataset.icon = 'warn'; box.replaceChildren(i, el('span', {}, el('b', { textContent: p.title }), p.text)); }
  }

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
  $('s-computer').addEventListener('submit', (e) => {
    e.preventDefault();
    problem('p-name', null);
    show('connect', 1);
    $('server').focus();
  });

  // ── 2. confirm ──
  let asked = '';
  async function look() {
    const v = $('server').value.trim();
    if (!v || v === asked) return;
    asked = v;
    $('found').hidden = true;
    try {
      const r = await api('probe', { server: v });
      if ($('server').value.trim() !== v || now !== 'connect') return;
      problem('p-connect', r.found ? null : r.problem);
      if (r.found) { $('found').replaceChildren(icon('tick'), L.found); $('found').hidden = false; }
    } catch (e) { if (e.message === 'gone' || e.message === 'closed') closed(e.message); }
  }
  let typing = null;
  $('server').addEventListener('input', () => { $('found').hidden = true; asked = ''; problem('p-connect', null); clearTimeout(typing); typing = setTimeout(look, 900); });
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
    const b = e.submitter || $('s-connect').querySelector('.main');
    b.disabled = true;
    const account = document.querySelector('input[name=account]:checked');
    try {
      draw(await api('connect', { name: $('name').value.trim(), account: account ? account.value : '', tmux: $('tmux').checked, desktop: $('desktop').checked, server: $('server').value.trim(), code: $('code').value }));
    } catch (x) {
      if (x.message === 'busy') poll(); else closed(x.message);
    } finally { b.disabled = false; }
  });

  // ── 3. check ──
  let last = null;
  function draw(s) {
    last = s;
    clearTimeout(timer);
    if (s.phase === 'done') { finish(s.result); return; }
    const p = s.problem;
    // before the code is used every entry can be changed
    if (s.phase === 'failed' && !s.signedIn && (p.step === 'name' || p.step === 'server' || p.step === 'code')) {
      if (p.step === 'name') { show('computer', 0); problem('p-name', p); return; }
      show('connect', 1);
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
      info = await api('info');
      fill();
      draw(await api('state'));
    } catch (e) { closed(e.message); }
  })();
})();
