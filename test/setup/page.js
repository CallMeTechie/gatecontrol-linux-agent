#!/usr/bin/env node
'use strict';

// The set-up page in a real browser (scripts/setupmock pretends to be the computer):
//
//   go build -o /tmp/setupmock ./scripts/setupmock && node test/setup/page.js /tmp/setupmock [folder for screenshots]
//
// Needs playwright in the module path; CHROME names another browser.

const { spawn } = require('node:child_process');
const path = require('node:path');
const http = require('node:http');
const { chromium } = require('playwright');

const [mock, shots] = process.argv.slice(2);
let bad = 0;
const step = (name, ok, info) => { console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${info && !ok ? ' — ' + info : ''}`); if (!ok) bad++; };
const VIEWS = { pc: { width: 1280, height: 860 }, handy: { width: 390, height: 844 } };

function open(lang = 'de', ...more) {
  return new Promise((res, rej) => {
    const p = spawn(mock, [lang, ...more], { stdio: ['ignore', 'pipe', 'ignore'] });
    p.stdout.once('data', (d) => res({ url: String(d).trim(), stop: () => p.kill(), ended: new Promise((r) => { p.once('exit', r); }) }));
    p.once('error', rej);
  });
}

(async () => {
  const browser = await chromium.launch(process.env.CHROME ? { executablePath: process.env.CHROME } : {});
  const errors = [];
  const visit = async (o, url) => {
    const context = await browser.newContext(o);
    const page = await context.newPage();
    page.on('pageerror', (e) => errors.push(String(e)));
    page.on('console', (m) => { if (m.type() === 'error' && !/401|409|ERR_CONNECTION_REFUSED/.test(m.text())) errors.push(m.text()); });
    page.on('request', (r) => { if (!/^http:\/\/127\.0\.(0|5)\.1:/.test(r.url()) && !r.url().startsWith('data:')) errors.push('request to ' + r.url()); });
    await page.goto(url);
    return page;
  };
  const title = (page) => page.evaluate(() => [...document.querySelectorAll('h1')].filter((h) => h.offsetParent).map((h) => h.textContent).join('|'));
  const see = (page, text, timeout = 15000) => page.getByText(text, { exact: false }).first().waitFor({ state: 'visible', timeout }).then(() => true, () => false);
  const look = async (page, name) => {
    step(`${name}: nothing is wider than the window`, await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
    if (shots) { await page.evaluate(() => document.activeElement.blur()); await page.evaluate(() => document.fonts.ready); await page.screenshot({ path: path.join(shots, name + '.png'), fullPage: true }); }
  };
  const next = (page) => page.getByRole('button', { name: /^(Weiter|Next)$/ }).click();
  const address = async (page) => {
    await next(page);
    await page.fill('#server', 'gate.example.com');
    await page.keyboard.press('Tab');
    await page.locator('#found').waitFor({ state: 'visible' });
  };
  const enter = async (page, code) => {
    await address(page);
    await page.locator('#t-code').click();
    await page.fill('#code', code);
    await page.keyboard.press('Tab');
  };
  const pairs = async (page, code) => { await page.locator('#pairing').waitFor({ state: 'visible', timeout: 6000 }).catch(() => {}); return (await page.textContent('#pair-code')) === code; };

  for (const [view, viewport] of Object.entries(VIEWS)) {
    for (const colorScheme of ['light', 'dark']) {
      const tag = `${view}-${colorScheme === 'light' ? 'hell' : 'dunkel'}`;
      const look2 = (page, n) => look(page, `${n}-${tag}`);
      const o = { viewport, colorScheme, deviceScaleFactor: 2, locale: 'de-DE', hasTouch: view === 'handy' };
      // the good case
      let s = await open();
      let page = await visit(o, s.url);
      step(`${tag}: step 1`, await see(page, 'Was soll GateControl hier dürfen?'));
      step(`${tag}: the key is gone from the address`, page.url() === s.url.split('#')[0], page.url());
      step(`${tag}: the own account is chosen, root is not offered`, await page.evaluate(() => { const r = [...document.querySelectorAll('input[name=account]')]; return r[0].checked && r[0].value === 'demo' && r.length === 2 && !r.some((x) => x.value === 'root'); }));
      await look2(page, '1-rechner');
      await enter(page, '1111 1111 1111 1111');
      step(`${tag}: the code is put in order`, await page.inputValue('#code') === '1111-1111-1111-1111');
      await look2(page, '2-bestaetigen');
      await page.getByRole('button', { name: 'Verbinden' }).click();
      step(`${tag}: step 3`, await see(page, 'Sichere Verbindung wird aufgebaut'));
      await look2(page, '3-pruefen');
      step(`${tag}: step 4`, await see(page, 'Fertig, der Rechner ist verbunden'));
      step(`${tag}: the button goes to GateControl`, await page.getAttribute('#link', 'href') === 'https://gate.example.com/plugins/gatecontrol-remote');
      await look2(page, '4-fertig');
      step(`${tag}: the page has closed`, await Promise.race([s.ended.then(() => true), new Promise((r) => { setTimeout(() => r(false), 6000); })]));
      await page.context().close();
      // confirmed in GateControl
      s = await open('de', 'wait');
      page = await visit(o, s.url);
      await see(page, 'Was soll');
      await page.fill('#name', 'werk"statt');
      await next(page);
      step(`${tag}: a name GateControl would refuse is said in step 1`, await see(page, 'Dieser Name geht nicht') && await page.locator('#name').isVisible());
      await look2(page, '1-name');
      await page.fill('#name', 'debian-werkstatt');
      await address(page);
      step(`${tag}: the code to confirm, without a click`, await pairs(page, 'K7QM-4RXD') && await see(page, 'Wartet auf deine Bestätigung'));
      step(`${tag}: the QR code leads to GateControl and does not carry the code`, await page.evaluate(() => document.querySelector('#qr path').getAttribute('d').length > 500 && !document.querySelector('#pair-link').href.includes('K7QM')));
      await look2(page, '2-handy');
      await page.reload();
      step(`${tag}: a reload shows the same code`, await pairs(page, 'K7QM-4RXD') && await page.inputValue('#server') === 'gate.example.com');
      await page.getByRole('button', { name: 'Zurück' }).click();
      await page.locator('label.choice').nth(1).click();
      await next(page);
      step(`${tag}: another account, another code`, await page.waitForFunction(() => document.querySelector('#pair-code').textContent === 'T3NW-8HPE', null, { timeout: 5000 }).then(() => true, () => false) && /gcwartung/.test(await page.textContent('#only-if')));
      s.stop();
      await page.context().close();
      s = await open('de', 'declined');
      page = await visit(o, s.url);
      await see(page, 'Was soll');
      await address(page);
      step(`${tag}: declined`, await see(page, 'In GateControl abgelehnt') && await page.getByRole('button', { name: 'Neuen Code anzeigen' }).isVisible() && !(await page.locator('#pairing').isVisible()));
      await look2(page, '2-abgelehnt');
      s.stop();
      await page.context().close();
      // in the home network
      s = await open('de', 'lan');
      page = await visit(o, s.url);
      step(`${tag}: the PIN first`, await see(page, 'PIN eingeben') && await see(page, 'Offen bis 15:02 Uhr'));
      await page.locator('#pin input').first().click();
      await page.keyboard.type('4829');
      await look2(page, '0-pin');
      await page.locator('#pin input').nth(4).click();
      await page.keyboard.type('14');
      await page.keyboard.press('Enter');
      step(`${tag}: a wrong PIN`, await see(page, 'Du hast noch 4 Versuche'));
      await page.keyboard.type('482913');
      await page.keyboard.press('Enter');
      step(`${tag}: in`, await see(page, 'Was soll GateControl hier dürfen?'));
      await next(page);
      step(`${tag}: one GateControl, no setup code`, await page.locator('#server').evaluate((n) => n.readOnly) && !(await page.locator('#tabs').isVisible()) && !(await page.locator('#code').isVisible()));
      await pairs(page, 'K7QM-4RXD');
      await look2(page, '2-heimnetz');
      const other = await visit(o, s.url);
      await see(other, 'PIN eingeben');
      await other.locator('#pin input').first().click();
      await other.keyboard.type('482913');
      await other.keyboard.press('Enter');
      step(`${tag}: a second one is told that somebody is in`, await see(other, 'Diese Seite ist schon geöffnet'));
      await look2(other, 'zu-heimnetz');
      await other.context().close();
      step(`${tag}: confirmed and connected`, await see(page, 'Fertig, der Rechner ist verbunden', 20000));
      await page.context().close();
      s.stop();
      // a refused code, then a closed port
      s = await open();
      page = await visit(o, s.url);
      await see(page, 'Was soll');
      await enter(page, '2222-2222-2222-2222');
      await page.locator('#code').focus();
      await page.keyboard.press('Enter');
      step(`${tag}: a refused code is said at the code`, await see(page, 'Dieser Code gilt nicht') && await page.evaluate(() => document.activeElement.id === 'code' && !document.activeElement.value));
      await look2(page, '2-fehler');
      await page.fill('#code', '3333-3333-3333-3333');
      await page.keyboard.press('Enter');
      step(`${tag}: no VPN: what is wrong and what helps`, await see(page, 'Meist blockt eine Firewall') && await see(page, 'Der Rechner bleibt angemeldet'), await title(page));
      await look2(page, '3-fehler');
      await page.getByRole('button', { name: 'Noch einmal prüfen' }).click();
      step(`${tag}: once more`, await see(page, 'Wird verbunden', 3000));
      s.stop();
      await page.context().close();
    }
  }

  // an older GateControl: the way it was, no word about an error
  const old = await open('de', 'old');
  const op = await visit({ viewport: VIEWS.pc }, old.url);
  await see(op, 'Was soll');
  await address(op);
  await op.locator('#code').waitFor({ state: 'visible' });
  step('an older GateControl: the setup code, without an error', !(await op.locator('#tabs').isVisible()) && !(await op.locator('#p-connect').isVisible()));
  await look(op, '2-aelter-pc-hell');
  await op.fill('#code', '1111-1111-1111-1111');
  await op.keyboard.press('Enter');
  step('and it connects', await see(op, 'Fertig, der Rechner ist verbunden'));
  await op.context().close();

  // two browsers, a closed window, a reload
  let s = await open('en');
  const first = await visit({ viewport: VIEWS.pc }, s.url);
  step('English', await see(first, 'What may GateControl do here?') && (await first.title()) === 'Set up GateControl');
  const second = await visit({ viewport: VIEWS.pc }, s.url);
  step('a second browser stays outside', await see(second, 'This page is closed'));
  await look(second, 'zu-pc-hell');
  await enter(first, '1111-1111-1111-1111');
  await first.getByRole('button', { name: 'Connect' }).click();
  await see(first, 'Connecting');
  await first.reload();
  step('a reload in the middle goes on', await see(first, 'Done, the computer is connected'));

  // cut off after signing in, and through before the browser asks for the first time: the first answer is the end
  for (let i = 0; i < 5; i++) {
    s = await open('de', 'resume');
    const page = await visit({ viewport: VIEWS.pc }, s.url);
    const seen = await see(page, 'Fertig, der Rechner ist verbunden');
    const closed = await Promise.race([s.ended.then(() => true), new Promise((r) => { setTimeout(() => r(false), 6000); })]);
    const whole = await page.evaluate(() => [...document.fonts].some((f) => f.family === 'Hanken' && f.status === 'loaded') && getComputedStyle(document.querySelector('.card')).borderRadius === '18px' && !!document.querySelector('#link').href);
    step(`goes on and is through at once (${i + 1}): the end is seen, whole, and stays when the page has closed`, seen && closed && whole, JSON.stringify({ seen, closed, whole }));
    if (!i) await look(page, 'weiter-fertig-pc-hell');
    await page.context().close();
  }

  // a foreign page in the same browser
  s = await open();
  const mine = await visit({ viewport: VIEWS.pc }, s.url);
  await see(mine, 'Was soll');
  const base = s.url.split('/#')[0];
  const evil = http.createServer((q, r) => { r.setHeader('Content-Type', 'text/html'); r.end('<!doctype html><title>x</title>'); });
  await new Promise((r) => { evil.listen(0, '127.0.0.1', r); });
  const foreign = await mine.context().newPage();
  await foreign.goto(`http://127.0.0.1:${evil.address().port}/`); // the same host with another port: the hardest case
  const got = await foreign.evaluate(async (b) => {
    const out = {};
    const t = async (n, f) => { try { const r = await f(); out[n] = r.type === 'opaque' ? 'opaque' : r.status; } catch { out[n] = 'refused'; } };
    await t('read', () => fetch(b + '/api/state', { credentials: 'include' }));
    await t('readHeader', () => fetch(b + '/api/state', { credentials: 'include', headers: { 'X-GateControl-Setup': '1' } }));
    await t('write', () => fetch(b + '/api/connect', { method: 'POST', credentials: 'include', headers: { 'Content-Type': 'application/json', 'X-GateControl-Setup': '1' }, body: '{}' }));
    const f = document.createElement('iframe');
    f.src = b + '/';
    document.body.append(f);
    await new Promise((r) => { f.onload = r; setTimeout(r, 2000); });
    try { out.frame = f.contentDocument ? 'readable' : 'closed'; } catch { out.frame = 'closed'; }
    const w = window.open(b + '/');
    await new Promise((r) => { setTimeout(r, 1000); });
    try { out.window = w && !w.closed && w.document.title ? 'readable' : 'closed'; } catch { out.window = 'closed'; }
    // a form does not ask for permission
    await t('form', () => fetch(b + '/api/connect', { method: 'POST', mode: 'no-cors', credentials: 'include', headers: { 'Content-Type': 'text/plain' }, body: JSON.stringify({ name: 'x', account: 'demo', server: 'gate.example.com', code: '1111-1111-1111-1111' }) }));
    return out;
  }, base);
  step('no cookie that other programs on 127.0.0.1 would get', !(await mine.context().cookies()).length);
  step('a foreign page reads nothing', got.read === 'refused' && got.readHeader === 'refused' && got.frame === 'closed' && got.window === 'closed', JSON.stringify(got));
  step('a foreign page changes nothing', got.write === 'refused' && await mine.evaluate(async () => (await (await fetch('/api/state', { headers: { 'X-GateControl-Setup': sessionStorage.getItem('session') } })).json()).data.phase) === 'idle', JSON.stringify(got));
  evil.close();
  s.stop();
  await see(mine, 'Was soll');
  await enterQuiet(mine);
  step('the page is over: it says so', await see(mine, 'Diese Seite ist geschlossen'));

  // the console shows refused requests of the foreign page: they are the point of it
  const real = errors.filter((e) => !/CORS policy|Failed to load resource|frame|Framing|Cross-Origin/i.test(e));
  step('no errors in the page', !real.length, real.join(' · '));
  await browser.close();
  console.log(bad ? `${bad} failed` : 'all fine');
  process.exit(bad ? 1 : 0);

  async function enterQuiet(page) {
    await page.getByRole('button', { name: 'Weiter' }).click();
  }
})();
