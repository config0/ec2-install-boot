// Enroll a new EC2 ID, narrow its reservation and claim it once against the demo.
'use strict';
const assert = require('node:assert/strict');
const { chromium } = require('playwright');

const base = 'http://127.0.0.1:8484/';
const id = 'i-0ab100';
const role = 'data/clickhouse/server';
const pool = 'unassigned/' + role;

async function waitForServer() {
  for (let i = 0; i < 180; i++) {
    try {
      if ((await fetch(base + 'api/bucket')).ok) return;
    } catch { /* The demo is starting. */ }
    await new Promise(resolve => setTimeout(resolve, 1000));
  }
  throw new Error('The UI did not start in 3 minutes');
}

(async () => {
  await waitForServer();
  const launch = await fetch('http://127.0.0.1:8486/control/launch?name=clickhouse-01&standby=1', { method: 'POST' });
  assert.equal(await launch.text(), id);
  const browser = await chromium.launch();
  const page = await browser.newPage({ viewport: { width: 1400, height: 900 } });
  const errors = [];
  page.on('pageerror', e => errors.push(e.message));
  const machine = page.locator('#standby-' + id);
  const dialog = page.getByRole('dialog');
  const confirm = async (name, verb, fields = {}) => {
    const posted = () => page.waitForRequest(r => r.method() === 'POST' && r.url() === base + 'api/standby/' + verb);
    const first = posted();
    await machine.getByRole('button', { name, exact: true }).click();
    assert.deepEqual((await first).postDataJSON(), { id, ...fields, yes: false });
    await dialog.getByRole('heading', { name: name + ' ' + id + '?' }).waitFor();
    const second = posted();
    await dialog.getByRole('button', { name, exact: true }).click();
    assert.deepEqual((await second).postDataJSON(), { id, ...fields, yes: true });
  };

  try {
    await page.goto(base);
    await page.getByRole('link', { name: 'Standby', exact: true }).click();
    await machine.getByText('Unregistered', { exact: true }).first().waitFor();
    await machine.getByText('unassigned/data/clickhouse', { exact: true }).waitFor();
    await confirm('Enroll from tags', 'enroll');
    await machine.getByText('Available', { exact: true }).waitFor();
    await machine.getByLabel('Reservation pool').fill(pool);
    await confirm('Reserve', 'reserve', { pool });
    await machine.getByText(pool, { exact: true }).waitFor();
    await machine.getByLabel('Application role').selectOption(role);
    await confirm('Assign role', 'assign', { role });
    await machine.getByText('Assigned · Preparing').waitFor();
    await machine.getByText(role, { exact: true }).waitFor();
    assert.equal(await machine.getByRole('button').count(), 0);
    await page.setViewportSize({ width: 390, height: 844 });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'Standby overflows on mobile');
    await machine.screenshot({ path: '/shots/standby-preparing.png', style: '.toasts { visibility: hidden }' });
    await machine.getByRole('link').click();
    await page.locator('#machine').getByText(/Preparing for first boot/).waitFor();
    assert.deepEqual(errors, []);
  } catch (e) {
    await page.screenshot({ path: '/shots/standby-failure.png', fullPage: true }).catch(() => {});
    throw e;
  } finally {
    await browser.close();
  }
})().catch(e => { console.error(e); process.exitCode = 1; });
