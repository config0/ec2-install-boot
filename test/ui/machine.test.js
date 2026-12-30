// Install and Boot on one machine page, in Chromium against `task ui-demo`: which disks the page offers, what the
// operator confirms, how the page follows the request, and the check of the installation. It reads the fake S3 and the
// calls to the fake EC2. Used by: task ui-test
'use strict';
const assert = require('node:assert/strict');
const { chromium } = require('playwright');

const BASE = 'http://127.0.0.1:8484/';
const CONTROL = 'http://127.0.0.1:8486/control/';
const SLOW = 60000;
const WEB2 = 'i-0b7e41c9a2d835f06';
const ROCKY9 = 'docker.io/config0/ec2-boot-image-rocky:9';
const UBUNTU26 = 'docker.io/config0/ec2-boot-image-ubuntu:26.04';

const problems = [];
const expected = /Failed to load resource: the server responded with a status of (409|412|502)/;

const control = async (path, method = 'GET') => {
  const r = await fetch(CONTROL + path, { method });
  if (!r.ok) throw new Error(`${path}: ${r.status}`);
  return r;
};
const keys = async prefix => (await control('keys?prefix=' + encodeURIComponent(prefix))).json();
const file = async key => (await control('file?key=' + encodeURIComponent(key))).text();
const calls = async () => (await (await control('calls')).json()).filter(c => !c.includes('(dry run)'));
const launch = async (name, disk2) => (await control(`launch?name=${name}${disk2 ? '&disk2=1' : ''}`, 'POST')).text();
const instance = async id => (await fetch(BASE + 'api/instances/' + id)).json();

async function waitForServer() {
  for (let i = 0; i < 180; i++) {
    try {
      if ((await fetch(BASE + 'api/bucket')).ok) return;
    } catch { /* not up yet */ }
    await new Promise(r => setTimeout(r, 1000));
  }
  throw new Error('the UI did not start in 3 minutes');
}

(async () => {
  await waitForServer();
  const browser = await chromium.launch();
  const page = await browser.newPage({ viewport: { width: 1400, height: 900 } });
  page.on('console', m => {
    if ((m.type() === 'error' || m.type() === 'warning') && !expected.test(m.text())) problems.push(`console ${m.type()}: ${m.text()}`);
  });
  page.on('pageerror', e => problems.push(`page error: ${e.message}`));

  const dialog = page.locator('#dlg');
  const disk = n => page.locator('#disk-' + n);
  const button = name => page.locator('#machine .head').getByRole('button', { name, exact: true });
  const radio = n => dialog.locator(`input[name=disk][value="${n}"]`);
  const press = name => dialog.getByRole('button', { name, exact: true }).click();
  const open = async (id, name) => {
    await page.goto('about:blank');
    await page.goto(BASE + '#/machines/' + id);
    await page.locator('main h1', { hasText: name }).waitFor();
  };
  const start = async action => {
    await button(action).click();
    await page.locator('#dlg[open] h2', { hasText: new RegExp('^' + action) }).waitFor();
  };
  const pick = async (action, n, definition) => {
    await start(action);
    await radio(n).check();
    if (definition) await dialog.locator('#install-definition').selectOption(definition);
    await press('Continue');
    await dialog.locator('pre').first().waitFor();
  };
  const verified = async n => {
    await page.locator('.note.is-ok', { hasText: 'Verified. The running OS is the installation on disk ' + n }).waitFor({ timeout: SLOW });
    assert.equal(await disk(n).locator('.state').innerText(), 'Active');
  };
  const shot = name => page.screenshot({ path: `/shots/${name}.png`, fullPage: true, style: '.toasts { visibility: hidden }' });

  try {
    const id = await launch('two-disks', true);
    const at = `instances/${id}/`;
    await open(id, 'two-disks');

    // The page offers two actions. The disks can only be read.
    assert.deepEqual(await page.locator('#machine button').allInnerTexts(), ['Install', 'Boot']);
    assert.equal(await page.locator('#machine :is(input, select, form)').count(), 0);
    assert.deepEqual(await page.locator('#s-disks .state').allInnerTexts(), ['Active', 'Empty', 'Empty']);
    assert.match(await disk(1).innerText(), /Blue/);
    assert.match(await disk(2).innerText(), /Green/);
    await button('Boot').click();
    assert.deepEqual([await radio(0).isEnabled(), await radio(1).isEnabled(), await radio(2).isEnabled()], [true, false, false]);
    await dialog.getByText('no installed OS is known on disk 1').waitFor();
    await press('Cancel');
    console.log('ok: only Install and Boot');

    // In memory both disks are possible, and none is selected. Nothing is written before the confirmation.
    const before = await keys(at);
    await calls();
    await start('Install');
    assert.equal(await dialog.locator('input[name=disk]:checked').count(), 0);
    assert.equal(await radio(0).count(), 0);
    assert.deepEqual([await radio(1).isEnabled(), await radio(2).isEnabled()], [true, true]);
    const go = dialog.getByRole('button', { name: 'Continue' });
    assert.equal(await go.isDisabled(), true);
    await radio(1).check();
    assert.equal(await go.isDisabled(), true);
    await dialog.locator('#install-definition').selectOption('web');
    await go.click();
    await dialog.getByText('Erase disk 1 on two-disks?').waitFor();
    const text = await dialog.innerText();
    for (const part of [id, 'Nothing installed → Rocky Linux 9', 'All data on disk 1 will be permanently erased.',
      'After installation the machine will boot disk 1.', 'You cannot cancel after confirmation.', ROCKY9 + '-stage2']) {
      assert.ok(text.includes(part), `the confirmation has no ${part}: ${text}`);
    }
    await shot('machine-confirm');
    await press('Cancel');
    assert.deepEqual(await keys(at), before);
    assert.deepEqual(await calls(), []);

    // One confirmation writes the request and reboots. The page can close, and it still knows the request.
    await pick('Install', 1, 'web');
    await press('Erase disk 1, install Rocky Linux 9 and reboot');
    await page.locator('#s-progress', { hasText: 'In progress, to boot disk 1' }).waitFor();
    assert.deepEqual(await calls(), [
      `s3:PutObject ${at}disk1/definition.env`, `s3:PutObject ${at}boot/disk0`, `s3:PutObject ${at}disk1/nextboot`,
      `s3:PutObject ${at}disk1/install`, `ec2:RebootInstances ${id}`]);
    const request = JSON.parse(await file(at + 'disk1/install'));
    assert.equal(request.stage2_image, ROCKY9 + '-stage2');
    await open(id, 'two-disks');
    await page.locator('#s-progress').waitFor();
    assert.deepEqual([await button('Install').isDisabled(), await button('Boot').isDisabled()], [true, true]);
    await disk(1).getByText('Install requested').waitFor();
    await verified(1);
    assert.deepEqual(JSON.parse(await file(at + 'disk1/installed.json')), request);
    await disk(1).getByText(request.installation_id).waitFor();
    assert.equal((await keys(at)).some(k => /install$|nextboot$/.test(k)), false);
    await shot('machine-verified');
    console.log('ok: install, follow and verify');

    // The definition describes the next install. It does not rename what is installed.
    const put = async values => page.request.put(BASE + 'api/definitions/web', { data: { keys: values },
      headers: { 'If-Match': (await (await fetch(BASE + 'api/definitions/web')).json()).ETAG } });
    assert.ok((await put({ STAGE1_IMAGE: UBUNTU26 + '-stage1', STAGE2_IMAGE: UBUNTU26 + '-stage2' })).ok());
    await open(id, 'two-disks');
    await disk(1).getByText('Rocky Linux 9').waitFor();
    assert.ok((await put({ STAGE1_IMAGE: ROCKY9 + '-stage1', STAGE2_IMAGE: ROCKY9 + '-stage2' })).ok());

    // The dialog is open while another operator edits the definition. The confirmation shows what Go would install now.
    await start('Install');
    await radio(2).check();
    await dialog.locator('#install-definition').selectOption('web');
    assert.ok((await put({ STAGE1_IMAGE: UBUNTU26 + '-stage1', STAGE2_IMAGE: UBUNTU26 + '-stage2' })).ok());
    await press('Continue');
    await dialog.getByRole('button', { name: 'Erase disk 2, install Ubuntu 26.04 and reboot', exact: true }).waitFor();
    await dialog.getByText('Nothing installed → Ubuntu 26.04').waitFor();
    assert.equal((await dialog.innerText()).includes('Rocky'), false);
    // It changes once more before the confirmation, so nothing is written.
    const untouched = await keys(at);
    assert.ok((await put({ STAGE1_IMAGE: ROCKY9 + '-stage1', STAGE2_IMAGE: ROCKY9 + '-stage2' })).ok());
    await press('Erase disk 2, install Ubuntu 26.04 and reboot');
    await dialog.getByText(/review a new preview/).waitFor();
    await press('Close');
    assert.deepEqual(await keys(at), untouched);

    // With two OS disks the page alternates. The disk that is not named stays as it is.
    await start('Install');
    assert.equal(await radio(1).isDisabled(), true);
    await dialog.getByText('disk 1 is the running OS. Install on the other disk').waitFor();
    await press('Cancel');
    await pick('Install', 2, 'api');
    assert.equal(await dialog.getByText('is the running OS.', { exact: false }).count(), 0);
    await press('Erase disk 2, install Ubuntu 26.04 and reboot');
    await verified(2);
    assert.deepEqual(JSON.parse(await file(at + 'disk1/installed.json')), request);
    assert.equal(await disk(1).locator('.state').innerText(), 'Installed');
    await disk(2).getByText('Ubuntu 26.04').waitFor();
    console.log('ok: the other disk');

    // Boot 0 is hold. It installs nothing, and an OS boot removes it.
    await start('Boot');
    assert.equal(await dialog.locator('#boot-hold').isVisible(), false);
    await radio(0).check();
    assert.equal(await dialog.locator('#boot-hold input').isChecked(), true);
    await press('Continue');
    await calls();
    await press('Hold and reboot into the memory OS');
    await disk(0).locator('.state', { hasText: 'Active' }).waitFor({ timeout: SLOW });
    assert.deepEqual(await calls(), [`s3:PutObject ${at}hold`, `ec2:RebootInstances ${id}`]);
    assert.equal(await page.locator('.note', { hasText: 'Verified' }).count(), 0);
    await start('Install');
    assert.deepEqual([await radio(1).isEnabled(), await radio(2).isEnabled()], [true, true]);
    await press('Cancel');
    await pick('Boot', 1);
    await press('Reboot into disk 1');
    await verified(1);
    assert.equal((await keys(at)).includes(at + 'hold'), false);
    await page.locator('.note.is-ok').getByText(request.installation_id).waitFor();
    console.log('ok: boot the memory OS and back');

    // What the page does with answers that the fake cannot give.
    const readPath = '**/api/instances/' + id;
    const verifyPath = '**/api/machines/' + id + '/verify';
    const installPath = '**/api/machines/' + id + '/install';
    const settled = await instance(id);
    const ours = { DISK: 'disk1', INSTALLED_ID: request.installation_id, RUNNING_ID: request.installation_id };
    const other = '22222222-2222-4333-8444-555555555555';
    for (const [answer, kind, title] of [
      [{ ...ours, VERIFICATION: 'mismatch', REASON: 'the running OS has another installation' }, 'bad', 'Mismatch.'],
      [{ ...ours, VERIFICATION: 'verified', DISK: 'disk2' }, 'warn', 'Unverified.'],
      [{ ...ours, VERIFICATION: 'verified', INSTALLED_ID: other, RUNNING_ID: other }, 'warn', 'Unverified.'],
      [{ ...ours, VERIFICATION: 'mismatch', REASON: 'not this disk', DISK: 'disk2' }, 'warn', 'Unverified.'],
      [{ VERIFICATION: 'unverified', REASON: 'SSM did not answer in 30 seconds' }, 'warn', 'Unverified.'],
    ]) {
      await page.route(verifyPath, route => route.fulfill({ json: answer }), { times: 1 });
      await open(id, 'two-disks');
      const reason = title === 'Unverified.' && answer.VERIFICATION !== 'unverified' ? /about another disk or installation/ : answer.REASON;
      await page.locator('.note.is-' + kind, { hasText: title }).getByText(reason).waitFor();
      assert.equal(await page.getByText('Verified', { exact: true }).count(), 0);
      assert.equal(await page.locator('.note.is-ok').count(), 0);
    }
    let asked = 0;
    page.on('request', r => { if (r.url().endsWith('/verify')) asked++; });

    // The preview is old: nothing is sent again without a new review.
    await page.route(installPath, route => (route.request().postDataJSON().yes
      ? route.fulfill({ status: 412, json: { error: 'the machine changed' } }) : route.fallback()));
    await pick('Install', 2, 'web');
    await press('Erase disk 2, install Rocky Linux 9 and reboot');
    await dialog.getByText('the machine changed').waitFor();
    await dialog.getByText(/review a new preview/).waitFor();
    await press('Close');
    await page.unroute(installPath);
    assert.equal(asked, 0, 'a read on the same boot does not ask the OS again');

    // EC2 refuses the reboot after the request is in S3. The wipe still waits, and the page says so after a reload.
    const refused = 'The request is already in S3, but EC2 did not confirm the reboot.';
    const waiting = { ...settled, ACTIVE: 'unknown', PROGRESS: 'pending', PROGRESS_GOAL: 'disk2', DISK2_INSTALL: true,
      PROGRESS_REASON: 'the request is in S3, and the machine has not reported since' };
    let now = waiting;
    await page.route(installPath, route => (route.request().postDataJSON().yes
      ? route.fulfill({ status: 502, json: { error: refused } }) : route.fallback()));
    await pick('Install', 2, 'web');
    await page.route(readPath, route => route.fulfill({ json: now }));
    await press('Erase disk 2, install Rocky Linux 9 and reboot');
    await dialog.getByText(refused).waitFor();
    await press('Close');
    await page.locator('#machine .note.is-bad', { hasText: refused }).waitFor();
    await open(id, 'two-disks');
    await page.locator('#s-progress', { hasText: 'has not reported since' }).waitFor();
    assert.equal(await button('Install').isDisabled(), true);
    // The page follows without a click. After a timeout another action is possible.
    now = { ...waiting, PROGRESS: 'timeout', PROGRESS_REASON: 'no report in 10 minutes. The install is still in S3 and may wipe its disk at the next boot' };
    await page.locator('#s-progress .is-warn', { hasText: 'may wipe its disk' }).waitFor({ timeout: 8000 });
    assert.equal(await button('Boot').isEnabled(), true);
    now = { ...waiting, PROGRESS: 'failed', PROGRESS_REASON: 'the memory OS stayed' };
    await open(id, 'two-disks');
    await page.locator('#s-progress .is-bad', { hasText: 'The request to boot disk 2 failed' }).waitFor();
    // Between two boot files S3 names no disk. The page says so, and a failure there leaves the actions on.
    now = { ...settled, ACTIVE: 'unknown', PROGRESS: 'pending', PROGRESS_GOAL: 'unknown', PROGRESS_REASON: 'the memory OS works, and S3 names no disk to boot' };
    await open(id, 'two-disks');
    await page.locator('#s-progress .is-info', { hasText: 'The boot destination is unknown' }).waitFor();
    assert.equal(await button('Boot').isDisabled(), true);
    now = { ...now, PROGRESS: 'failed', PROGRESS_REASON: 'the memory OS stayed' };
    await page.locator('#s-progress .is-bad', { hasText: 'The last request failed' }).waitFor({ timeout: 8000 });
    assert.equal(await button('Boot').isEnabled(), true);
    console.log('ok: a refused reboot, a failure and a timeout');

    // A failed read turns the actions off until a read succeeds, without a click.
    now = waiting;
    await open(id, 'two-disks');
    await page.locator('#s-progress').waitFor();
    await page.unroute(readPath);
    await page.route(readPath, route => route.fulfill({ status: 502, json: { error: 'EC2 is down' } }), { times: 1 });
    await page.locator('.note', { hasText: 'This page is old' }).getByText('EC2 is down').waitFor({ timeout: 8000 });
    assert.equal(await button('Boot').isDisabled(), true);
    await page.locator('.note', { hasText: 'This page is old' }).waitFor({ state: 'detached', timeout: 8000 });
    assert.equal(await button('Boot').isEnabled(), true);
    await page.unroute(installPath);

    // The only OS disk can be erased while it runs, with one more warning.
    await open(WEB2, 'web-02');
    await verified(1);
    await start('Install');
    assert.equal(await dialog.locator('input[name=disk]:enabled').count(), 1);
    assert.equal(await dialog.locator('input[name=disk]:checked').count(), 0);
    await dialog.locator('.sub', { hasText: 'disk 1 is the running OS' }).waitFor();
    await press('Cancel');
    await calls();
    await pick('Install', 1, 'api');
    await dialog.getByText('Disk 1 is the running OS.', { exact: true }).waitFor();
    await dialog.getByText('Rocky Linux 9 → Ubuntu 26.04').waitFor();
    await press('Cancel');
    assert.deepEqual(await calls(), []);

    // The page still says that disk 1 is not active and has another OS. The confirmation says what Go sees.
    await page.route('**/api/instances/' + WEB2, async route => {
      const response = await route.fetch();
      const old = await response.json();
      old.INSTALL_CHOICES.forEach(c => { c.warning = ''; });
      await route.fulfill({ json: { ...old, ACTIVE: 'disk0', DISK1_INSTALLED_STAGE2: UBUNTU26 + '-stage2' } });
    });
    await open(WEB2, 'web-02');
    await pick('Install', 1, 'api');
    await dialog.getByText('Disk 1 is the running OS.', { exact: true }).waitFor();
    await dialog.getByText('Rocky Linux 9 → Ubuntu 26.04').waitFor();
    await press('Cancel');
    await page.unroute('**/api/instances/' + WEB2);
    await open(WEB2, 'web-02');
    await page.setViewportSize({ width: 360, height: 800 });
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 360);
    await shot('machine-phone');
    console.log('ok: a single OS disk');
  } catch (e) {
    problems.push(`the test stopped: ${e.stack}`);
    await page.screenshot({ path: '/shots/machine-failure.png', fullPage: true }).catch(() => {});
  }
  await browser.close();
  if (problems.length) {
    console.error(problems.join('\n'));
    process.exit(1);
  }
  console.log('Install and Boot passed');
})();
