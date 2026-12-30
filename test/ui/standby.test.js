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
    const posted = () => page.waitForResponse(r => r.request().method() === 'POST' && r.url() === base + 'api/standby/' + verb);
    const first = posted();
    await machine.getByRole('button', { name, exact: true }).click();
    const preview = await first;
    assert.deepEqual(preview.request().postDataJSON(), { id, ...fields, yes: false });
    assert.equal(preview.status(), 409);
    const { confirmation, need_yes } = await preview.json();
    assert.equal(need_yes, true);
    assert.ok(typeof confirmation === 'string' && confirmation.length);
    await dialog.getByRole('heading', { name: name + ' ' + id + '?' }).waitFor();
    const second = posted();
    await dialog.getByRole('button', { name, exact: true }).click();
    const result = await second;
    assert.deepEqual(result.request().postDataJSON(), { id, ...fields, yes: true, confirmation });
    return result.status();
  };

  try {
    await page.goto(base + '#/machines/' + id);
    await page.locator('#machine .note', { hasText: 'missing membership under instances/' + id }).waitFor();
    await page.route(base + 'api/standby', async route => {
      const response = await route.fetch();
      const rows = await response.json();
      Object.assign(rows.find(m => m.INSTANCE_ID === id), {
        USED: null, ENROLLABLE: false, PROBLEM: 'Cannot read used/' + id,
      });
      await route.fulfill({ response, json: rows });
    }, { times: 2 });
    await page.route(base + 'api/roles', route => route.fulfill({
      status: 409, json: { error: 'Incomplete role ' + role },
    }), { times: 1 });
    await page.getByRole('link', { name: 'Standby', exact: true }).click();
    await page.getByText(/Role catalog unavailable/).first().waitFor();
    await page.getByText('Incomplete role ' + role, { exact: true }).waitFor();
    await machine.getByText('Blocked', { exact: true }).waitFor();
    await machine.getByText('Cannot read used/' + id).waitFor();
    assert.equal(await page.locator('.standby .cards button').count(), 0);

    // A working catalog alone cannot make an unreadable machine eligible.
    await page.reload();
    await machine.getByText('Cannot read used/' + id).waitFor();
    assert.deepEqual((await machine.locator('dd').allTextContents()).slice(0, 2), ['Unknown', 'Unknown']);
    assert.equal(await machine.getByRole('button').count(), 0);
    await page.reload();
    await machine.getByText('Unregistered', { exact: true }).first().waitFor();
    await machine.getByText('unassigned/data/clickhouse', { exact: true }).waitFor();
    // Give the browser a stale token once. The demo API must reject the approval.
    await page.route(base + 'api/standby/enroll', async route => {
      const response = await route.fetch();
      await route.fulfill({ response, json: { ...await response.json(), confirmation: 'stale' } });
    }, { times: 1 });
    assert.equal(await confirm('Enroll from tags', 'enroll'), 412);
    await dialog.getByRole('heading', { name: 'Standby preview expired' }).waitFor();
    await dialog.getByText('somebody else changed the standby preview for ' + id).waitFor();
    assert.deepEqual(await dialog.getByRole('button').allTextContents(), ['Close']);
    await dialog.getByRole('button', { name: 'Close' }).click();
    assert.equal(await confirm('Enroll from tags', 'enroll'), 200);
    await machine.getByText(/status must be newer than the standby hold, waiting for the memory OS/).waitFor();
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
    const deadline = Date.now() + 30000;
    let status = await file('status');
    while (!status.includes('hold is in S3') && Date.now() < deadline) {
      await new Promise(resolve => setTimeout(resolve, 500));
      status = await file('status');
    }
    assert.match(status, /hold is in S3/);
    assert.equal(await file('hold'), hold);
    await page.reload();
    await machine.getByText('Unassigned · Ready', { exact: true }).waitFor();
    await machine.getByLabel('Reservation pool').fill(pool);
    assert.equal(await confirm('Reserve', 'reserve', { pool }), 200);
    await machine.getByText(pool, { exact: true }).waitFor();
    await machine.getByLabel('Application role').selectOption(role);
    assert.equal(await confirm('Assign role', 'assign', { role }), 200);
    await machine.getByText('Assigned · Preparing').waitFor();
    await machine.getByText(role, { exact: true }).waitFor();
    assert.equal(await machine.getByRole('button').count(), 0);
    const shared = page.locator('[id="standby-' + role + '"]');
    await shared.getByLabel('Shared definition').selectOption('default');
    const writes = [];
    page.on('request', r => {
      if (r.url().startsWith(base + 'api/roles/') && r.method() === 'POST') writes.push(r.postDataJSON());
    });
    const newRole = page.locator('.card', { hasText: 'New role' });
    await newRole.getByLabel('Role path').fill('data/clickhouse/reader');
    await newRole.getByLabel('Shared definition').selectOption('default');
    await newRole.getByText('Create role', { exact: true }).click();
    await dialog.getByText('Create role data/clickhouse/reader?').waitFor();
    await dialog.getByText('Cancel').click();
    await shared.getByText('Set definition', { exact: true }).click();
    await dialog.getByText('Change role ' + role + '?').waitFor();
    await dialog.getByText(id, { exact: true }).waitFor();
    await dialog.getByText('Cancel').click();
    assert.deepEqual(writes, []);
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
    const install = 'Wipe disk 1 and install and reboot';
    const attempts = [];
    await page.route(base + 'api/instances/install', route => {
      const body = route.request().postDataJSON();
      attempts.push(body);
      return route.fulfill(body.yes
        ? { status: 412, json: { error: 'Install target changed' } }
        : { status: 409, json: { error: 'Review install', need_yes: true, confirmation: 'preview-' + attempts.length } });
    }, { times: 4 });
    for (const i of [0, 2]) {
      await dialog.getByRole('button', { name: install }).click();
      await dialog.getByText('Review install').waitFor();
      await dialog.getByRole('button', { name: install }).click();
      await dialog.getByText('Install target changed').waitFor();
      await dialog.getByText(/review a new preview/).waitFor();
      assert.deepEqual(await dialog.getByRole('button').allTextContents(), ['Close']);
      assert.equal('confirmation' in attempts[i], false);
      assert.deepEqual(attempts[i + 1], { ...attempts[i], yes: true, confirmation: 'preview-' + (i + 1) });
      await dialog.getByRole('button', { name: 'Close' }).click();
      await choose('Install');
    }
    await submit('install', install);
    await detail.locator('#s-stage0[open] .tail', { hasText: 'the install is done: staying in the memory OS' }).waitFor({ timeout: 90000 });
    await detail.locator('#s-log summary').click();
    await detail.locator('pre.raw', { hasText: 'the install is done: staying in the memory OS' }).waitFor();
    const instance = async () => (await page.request.get(base + 'api/instances/' + id)).json();
    const installed = await instance();
    assert.equal(installed.PREPARING, true);
    assert.equal(installed.STATUS, 'stays');
    assert.ok(installed.DISK1);
    assert.ok(!installed.DISK1_INSTALL && !installed.DISK2_INSTALL && !installed.NEXTBOOT);
    await detail.locator('#s-stage2 summary').click();
    await detail.locator('#s-stage2 .kv').getByText(installed.DISK1.replace(/^docker\.io\//, ''), { exact: true }).first().waitFor();
    assert.equal(await detail.locator('#s-next .phase-install').count(), 0);
    await choose('Boot');
    await submit('boot', 'Boot disk 1 and reboot');
    await workflows.locator('#s-deploy > summary').click();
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
