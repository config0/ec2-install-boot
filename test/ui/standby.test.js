// Enroll a new EC2 ID, narrow its reservation and claim it once against the demo.
'use strict';
const assert = require('node:assert/strict');
const { chromium } = require('playwright');

const base = 'http://127.0.0.1:8484/';
const fakeAWS = 'http://127.0.0.1:8486/';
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
  const launch = await fetch(fakeAWS + 'control/launch?name=clickhouse-01&standby=1', { method: 'POST' });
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
    await page.goto(base + '#/machines/' + id);
    await page.locator('#machine .note', { hasText: 'missing membership under instances/' + id }).waitFor();
    await page.getByRole('link', { name: 'Standby', exact: true }).click();
    await machine.getByText('Unregistered', { exact: true }).first().waitFor();
    await machine.getByText('unassigned/data/clickhouse', { exact: true }).waitFor();
    await confirm('Enroll from tags', 'enroll');
    await machine.getByText(/status must be newer than the standby hold/).waitFor();
    assert.equal(await machine.getByRole('button').count(), 0);

    // The launch already reported stays. Reboot through fake EC2 under the same hold.
    const file = async key => (await fetch(fakeAWS + 'control/file?key=instances/' + id + '/' + key)).text();
    const hold = await file('hold');
    assert.match(hold, /^standby /);
    const reboot = await fetch(fakeAWS, {
      method: 'POST',
      headers: { Authorization: 'Credential=AKIDOPERATOR/' },
      body: new URLSearchParams({ Action: 'RebootInstances', 'InstanceId.1': id }),
    });
    assert.ok(reboot.ok, await reboot.text());
    await page.waitForFunction(async id => {
      const rows = await (await fetch('/api/standby')).json();
      return rows.some(row => row.INSTANCE_ID === id && row.READY);
    }, id, { polling: 500 });
    assert.equal(await file('hold'), hold);
    assert.match(await file('status'), /hold is in S3/);
    await page.reload();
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
    const detail = page.locator('#machine');
    const workflows = detail.locator('#s-workflows');
    assert.equal(await workflows.getByRole('button', { name: /^(Setup|Deploy|Resume|Boot now)$/ }).count(), 0);
    const choose = async verb => {
      await detail.getByRole('button', { name: verb, exact: true }).click();
      await dialog.locator('#action-disk').selectOption('1');
    };
    const submit = async (verb, name) => {
      const send = async () => {
        const response = page.waitForResponse(r => r.url() === base + 'api/instances/' + verb);
        await dialog.getByRole('button', { name, exact: true }).click();
        return response;
      };
      let response = await send();
      if (response.status() === 409 && (await response.json()).need_yes) response = await send();
      assert.ok(response.ok(), await response.text());
    };
    await choose('Install');
    assert.equal(await dialog.locator('#action-disk option[value="1,2"]').count(), 0);
    assert.equal(await dialog.locator('#action-boot option').count(), 1);
    assert.equal(await dialog.locator('#action-boot').inputValue(), '');
    await submit('install', 'Wipe disk 1 and install and reboot');
    await detail.locator('pre.raw', { hasText: 'the install is done: staying in the memory OS' }).waitFor({ timeout: 90000 });
    const instance = async () => (await page.request.get(base + 'api/instances/' + id)).json();
    const installed = await instance();
    assert.equal(installed.PREPARING, true);
    assert.equal(installed.STATUS, 'stays');
    assert.ok(installed.DISK1);
    assert.ok(!installed.DISK1_INSTALL && !installed.DISK2_INSTALL && !installed.NEXTBOOT);
    await choose('Boot');
    await submit('boot', 'Boot disk 1 and reboot');
    await workflows.getByRole('button', { name: 'Setup' }).waitFor();
    const selected = await instance();
    assert.equal(selected.PREPARING, false);
    assert.equal(selected.REQUESTED_BOOT, 'disk1');
    assert.deepEqual(errors, []);
  } catch (e) {
    await page.screenshot({ path: '/shots/standby-failure.png', fullPage: true }).catch(() => {});
    throw e;
  } finally {
    await browser.close();
  }
})().catch(e => { console.error(e); process.exitCode = 1; });
