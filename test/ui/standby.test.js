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

// until polls until read answers true, and fails after the deadline.
async function until(what, read) {
  const deadline = Date.now() + 30000;
  while (!await read()) {
    if (Date.now() > deadline) throw new Error('Not after 30 seconds: ' + what);
    await new Promise(resolve => setTimeout(resolve, 250));
  }
}

const file = async (id, key) => (await fetch(fakeAWS + 'control/file?key=instances/' + id + '/' + key)).text();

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
    assert.equal(await dialog.getByText('EC2 reboots ' + id + ' once').count(), verb === 'enroll' ? 1 : 0);
    const second = posted();
    await dialog.getByRole('button', { name, exact: true }).click();
    const result = await second;
    assert.deepEqual(result.request().postDataJSON(), { id, ...fields, yes: true, confirmation });
    return result.status();
  };

  try {
    await page.goto(base + '#/machines/' + id);
    await page.locator('#machine-install').waitFor();
    assert.equal(await page.locator('#machine').getByText('missing membership').count(), 0);
    await page.waitForLoadState('networkidle');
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
    await page.getByText(id + ': rebooted').waitFor();

    // The launch reported before its enrollment. Only the report after the reboot of the enrollment makes it ready.
    const hold = await file(id, 'hold');
    assert.match(hold, /^standby /);
    await until(id + ' is ready', async () => (await (await fetch(base + 'api/standby')).json()).find(m => m.INSTANCE_ID === id).READY);
    assert.match(await file(id, 'status'), /hold is in S3/);
    assert.equal(await file(id, 'hold'), hold);

    // Boot disk 0 replaces the standby hold. Review the warning and leave the machine eligible.
    await page.goto(base + '#/machines/' + id);
    await page.locator('#machine-boot').click();
    await dialog.locator('.sub', { hasText: 'aws ec2 reboot-instances --instance-ids ' + id }).waitFor();
    await dialog.locator('input[name=disk][value="0"]').check();
    await dialog.getByRole('button', { name: 'Continue' }).click();
    await dialog.locator('.note.is-bad', { hasText: 'Nobody can then enroll, reserve or assign this machine' }).waitFor();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    assert.equal(await file(id, 'hold'), hold);
    await page.goto(base + '#/standby');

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

    const reboots = (await (await fetch(fakeAWS + 'control/calls')).json()).filter(c => c.startsWith('ec2:RebootInstances '));
    assert.deepEqual(reboots.filter(c => c.includes(id)), ['ec2:RebootInstances ' + id], 'Only the enrollment reboots');

    // The role page shows the machine that a change of the shared definition reaches. Cancel writes nothing.
    const writes = [];
    page.on('request', r => {
      if (r.url().startsWith(base + 'api/roles/') && r.method() === 'POST') writes.push(r.postDataJSON());
    });
    await page.goto(base + '#/machines?scope=teams/' + role);
    await page.locator('#team-admin').getByRole('button', { name: 'Change the default definition' }).click();
    await dialog.getByLabel('Shared definition').selectOption('web');
    await dialog.getByRole('button', { name: 'Review the change' }).click();
    await dialog.getByText('Change role ' + role + '?').waitFor();
    await dialog.getByText(id, { exact: true }).waitFor();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    assert.deepEqual(writes, []);
    await page.goto(base + '#/standby');
    await page.setViewportSize({ width: 390, height: 844 });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'Standby overflows on mobile');
    await machine.screenshot({ path: '/shots/standby-preparing.png', style: '.toasts { visibility: hidden }' });
    await machine.getByRole('link').click();
    const detail = page.locator('#machine');
    const button = name => dialog.getByRole('button', { name, exact: true });
    const instance = async () => (await page.request.get(base + 'api/instances/' + id)).json();
    assert.equal((await instance()).PREPARING, true);

    // No OS can boot before the first install. The first install is one request, and it ends in the OS.
    await detail.getByRole('button', { name: 'Boot', exact: true }).click();
    assert.equal(await dialog.locator('input[name=disk][value="1"]').isDisabled(), true);
    await button('Cancel').click();
    await detail.getByRole('button', { name: 'Install', exact: true }).click();
    await dialog.locator('input[name=disk][value="1"]').check();
    await dialog.locator('#install-definition').selectOption('default');
    await button('Continue').click();
    await button('Erase disk 1, install Rocky Linux 10 and reboot').click();
    await detail.locator('.summary:has(#s-running .disk1) #s-installation').getByText('Verified', { exact: true }).waitFor({ timeout: 90000 });
    const installed = await instance();
    assert.equal(installed.ROLE, role);
    assert.equal(installed.REQUESTED_BOOT, 'disk1');
    assert.equal(installed.ACTIVE, 'disk1');
    assert.ok(!installed.HOLD && !installed.DISK1_INSTALL && !installed.NEXTBOOT);

    // The next write of the Go utility ends the preparation.
    await detail.getByRole('button', { name: 'Boot', exact: true }).click();
    await dialog.locator('input[name=disk][value="0"]').check();
    await button('Continue').click();
    await button('Hold and reboot into the memory OS').click();
    await detail.locator('#s-running .disk0').waitFor({ timeout: 60000 });
    assert.equal((await instance()).PREPARING, false);

    // A launch for one role goes the same way. The answer of the enrollment is replaced by a refused reboot, and the
    // page behind it already shows the assignment.
    const direct = 'i-0ab101';
    const second = await fetch(fakeAWS + 'control/launch?name=clickhouse-02&standby=1&role=role-server', { method: 'POST' });
    assert.equal(await second.text(), direct);
    await page.goto(base + '#/standby');
    const card = page.locator('#standby-' + direct);
    await card.getByRole('button', { name: 'Enroll from tags' }).click();
    await dialog.getByText('EC2 reboots ' + direct + ' once').waitFor();
    const refusal = direct + ' is enrolled, but EC2 did not confirm the reboot';
    await page.route(base + 'api/standby/enroll', async route => {
      const response = await route.fetch();
      assert.equal(response.status(), 200);
      await route.fulfill({ status: 502, json: { error: refusal } });
    }, { times: 1 });
    await dialog.getByRole('button', { name: 'Enroll from tags' }).click();
    await dialog.getByRole('heading', { name: 'Check ' + direct }).waitFor();
    await dialog.getByText(refusal).waitFor();
    await card.getByText('Assigned · Preparing').waitFor();
    assert.equal(await card.getByRole('button').count(), 0);
    await dialog.getByRole('button', { name: 'Close' }).click();
    await until(direct + ' can install', async () =>
      (await (await fetch(base + 'api/instances/' + direct)).json()).INSTALL_CHOICES[0].refusal === '');
    assert.match(await file(direct, 'status'), /hold is in S3/);
    assert.match(await file(direct, 'hold'), /^standby /);
    await page.goto(base + '#/machines/' + direct);
    await detail.getByRole('button', { name: 'Install', exact: true }).click();
    assert.equal(await dialog.locator('input[name=disk][value="1"]').isDisabled(), false);
    await button('Cancel').click();
    assert.deepEqual(errors, []);
  } catch (e) {
    await page.screenshot({ path: '/shots/standby-failure.png', fullPage: true }).catch(() => {});
    throw e;
  } finally {
    await browser.close();
  }
})().catch(e => { console.error(e); process.exitCode = 1; });
