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
const DB1 = 'i-0c18e5f3d7a9b4262';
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

// Each wait of the operator has a name on the page while the answer is held, and one request.
async function slowAnswers(browser, id) {
  const tab = await browser.newPage({ viewport: { width: 1400, height: 900 } });
  tab.on('pageerror', e => problems.push(`slow answers: ${e.message}`));
  await tab.clock.install();
  const busy = tab.locator('#busy');
  const dialog = tab.locator('#dlg');
  const actions = tab.locator('#machine .actions button');
  const idle = what => tab.waitForFunction(() => !document.querySelector('#busy').textContent, null, { timeout: 5000 })
    .catch(() => assert.fail('still busy: ' + what));
  // hold keeps the request that act makes, and checks what the page says meanwhile.
  const hold = async (path, text, act) => {
    let seen;
    let count = 0;
    const asked = new Promise(resolve => { seen = resolve; });
    const url = BASE + 'api/' + path;
    const record = r => { if (r.url() === url) count++; };
    tab.on('request', record);
    await tab.route(url, seen, { times: 1 });
    await act();
    const timer = setTimeout(() => seen(null), 10000);
    const route = await asked;
    clearTimeout(timer);
    assert.ok(route, 'no request for ' + path);
    await busy.getByText(text, { exact: true }).waitFor({ timeout: 5000 });
    assert.equal(await busy.getAttribute('role'), 'status');
    assert.equal(await busy.locator('.spinner').isVisible(), true);
    assert.equal(await dialog.isVisible(), false);
    if (await actions.count()) {
      assert.deepEqual(await actions.evaluateAll(all => all.map(b => { b.click(); return b.disabled; })), [true, true], text + ' locks both buttons');
    }
    assert.equal(count, 1, text + ' asks once');
    tab.off('request', record);
    return route;
  };
  const list = async () => {
    await tab.goto(BASE + '#/machines');
    await tab.locator('#rows .name', { hasText: 'two-disks' }).waitFor();
    await idle('the list');
  };
  const machine = async () => {
    await list();
    await tab.locator('#rows .name', { hasText: 'two-disks' }).click();
    await tab.locator('#s-installation').getByText('Verified', { exact: true }).waitFor();
    await tab.waitForLoadState('networkidle');
    await idle('the machine');
  };
  const away = async () => {
    await tab.locator('#nav [data-page=scripts]').click();
    await tab.locator('main h1', { hasText: 'Scripts' }).waitFor();
    await idle('another page');
  };
  const failure = { status: 502, json: { error: 'AWS is slow' } };
  const press = name => dialog.getByRole('button', { name, exact: true }).click();

  // Loading a machine: an answer, an error and another page.
  const read = 'instances/' + id;
  const click = () => tab.locator('#rows .name', { hasText: 'two-disks' }).click();
  await list();
  let held = await hold(read, 'Loading the machine…', click);
  await tab.screenshot({ path: '/shots/machine-loading.png' });
  await held.continue();
  await actions.first().waitFor();
  await idle('a loaded machine');
  await list();
  await (await hold(read, 'Loading the machine…', click)).fulfill(failure);
  await tab.getByText('This page did not load').waitFor();
  await idle('a failed page');
  await list();
  held = await hold(read, 'Loading the machine…', click);
  await away();
  const lateRead = tab.waitForResponse(BASE + 'api/' + read);
  await held.fulfill(failure);
  await (await lateRead).finished();
  await tab.evaluate(() => new Promise(resolve => requestAnimationFrame(resolve)));
  assert.equal(await tab.locator('main h1').innerText(), 'Scripts', 'a late answer does not replace a later page');

  // A read in the background says nothing.
  await machine();
  await busy.evaluate(el => { window.busySeen = 0; new MutationObserver(() => { window.busySeen++; }).observe(el, { childList: true }); });
  const poll = tab.waitForResponse(BASE + 'api/' + read);
  await tab.clock.fastForward(31000);
  await (await poll).finished();
  assert.equal(await tab.evaluate(() => window.busySeen), 0, 'a poll shows no task');

  const settled = await instance(id);
  const target = settled.ACTIVE === 'disk1' ? { Install: 2, Boot: 1 } : { Install: 1, Boot: 2 };
  const selecting = async action => {
    // A closed dialog keeps its last form.
    await tab.locator('#dlg[open]').waitFor();
    await dialog.locator(`input[name=disk][value="${target[action]}"]`).check();
    if (action === 'Install') await dialog.locator('#install-definition').selectOption('web');
  };
  const begin = action => tab.locator('#machine-' + action.toLowerCase()).click();
  const definitions = () => hold('definitions', 'Loading definitions…', () => begin('Install'));

  await (await definitions()).fulfill(failure);
  await dialog.getByText('AWS is slow').waitFor();
  await idle('failed definitions');
  await press('Close');
  held = await definitions();
  await away();
  await held.continue();
  await machine();
  assert.equal(await dialog.isVisible(), false, 'late definitions open no dialog');

  for (const action of ['Install', 'Boot']) {
    const path = `machines/${id}/${action.toLowerCase()}`;
    const confirm = action === 'Install' ? `Erase disk ${target.Install}, install Rocky Linux 9 and reboot` : 'Reboot into disk ' + target.Boot;
    const sending = `Sending the ${action.toLowerCase()} request…`;
    const preview = async () => {
      if (action === 'Install') {
        await (await definitions()).continue();
      } else await begin(action);
      await selecting(action);
      await idle('a dialog');
      return hold(path, 'Preparing the confirmation…', () => press('Continue'));
    };
    const question = async () => {
      held = await preview();
      await held.continue();
      await dialog.locator('.change').waitFor();
      await idle('the question');
    };
    await (await preview()).fulfill({ status: 409, json: { error: 'refused now' } });
    await dialog.getByText('refused now').waitFor();
    await idle('a refused preview');
    await (await hold(read, 'Reading the machine…', () => press('Close'))).continue();
    await tab.locator('#machine-boot:enabled').waitFor();

    // A read that paints the page again keeps the task.
    held = await preview();
    const painted = tab.waitForResponse(BASE + 'api/' + read);
    await tab.clock.fastForward(31000);
    await (await painted).finished();
    assert.equal(await busy.innerText(), 'Preparing the confirmation…');
    await away();
    await held.continue();
    await machine();
    assert.equal(await dialog.isVisible(), false, 'a late preview opens no dialog');

    // The confirmed request: an answer, an error and another page. None of them reaches the utility.
    await question();
    await (await hold(path, sending, () => press(confirm))).fulfill({ json: { output: 'request sent' } });
    await tab.locator('.toast', { hasText: 'request sent' }).waitFor();
    await tab.locator('#machine-boot:enabled').waitFor();
    await idle('a sent request');
    await question();
    const refused = await hold(path, sending, () => press(confirm));
    const reading = await hold(read, 'Reading the machine…', async () => {
      await refused.fulfill({ status: 412, json: { error: 'the machine changed' } });
      await dialog.getByText('the machine changed').waitFor();
      await press('Close');
    });
    await reading.continue();
    await tab.locator('#machine-boot:enabled').waitFor();
    await idle('a refused request');
    await question();
    held = await hold(path, sending, () => press(confirm));
    await away();
    const lateMessage = `Late ${action} response`;
    await held.fulfill({ json: { output: lateMessage } });
    await tab.locator('.toast').getByText(lateMessage, { exact: true }).waitFor();
    assert.equal(await tab.locator('main h1').innerText(), 'Scripts', 'a late answer stays off the next page');
    await machine();
  }
  // The task covers neither the machine it is about nor the answer of the request.
  const apart = async (...others) => {
    const a = await busy.boundingBox();
    for (const other of others) {
      const b = await other.boundingBox();
      assert.ok(a.x >= b.x + b.width || b.x >= a.x + a.width || a.y >= b.y + b.height || b.y >= a.y + a.height, `the task covers ${other}: ${JSON.stringify([a, b])}`);
    }
  };
  const title = tab.locator('#machine > .title');
  const named = async route => {
    const response = await route.fetch();
    await route.fulfill({ response, json: { ...await response.json(), NAME: 'example-clickhouse-keeper-01' } });
  };
  for (const width of [1280, 360]) {
    await tab.setViewportSize({ width, height: 800 });
    await list();
    await tab.route(BASE + 'api/' + read, named, { times: 1 });
    await click();
    await title.getByText('example-clickhouse-keeper-01').waitFor();
    await tab.waitForLoadState('networkidle');
    await begin('Boot');
    await selecting('Boot');
    const boot = `machines/${id}/boot`;
    held = await hold(boot, 'Preparing the confirmation…', () => press('Continue'));
    await tab.screenshot({ path: `/shots/machine-busy-${width}.png` });
    await apart(title.locator('h1'), title.locator('code'));
    await held.continue();
    await dialog.locator('.change').waitFor();
    held = await hold(boot, 'Sending the boot request…', () => press('Reboot into disk ' + target.Boot));
    const reread = await hold(read, 'Reading the machine…', () => held.fulfill({ json: { output: 'request sent' } }));
    await apart(title.locator('h1'), title.locator('code'), tab.locator('.toast').last());
    await reread.continue();
    await tab.locator('#machine-boot:enabled').waitFor();
    await idle('a read after a request');
  }
  await list();
  held = await hold(read, 'Loading the machine…', click);
  const box = await busy.boundingBox();
  assert.ok(box.x >= 0 && box.x + box.width <= 360 && box.y + box.height <= 800, 'the task fits the phone');
  await held.continue();
  await actions.first().waitFor();
  await tab.waitForLoadState('networkidle');
  await tab.close();
  console.log('ok: slow answers');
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
  const running = page.locator('#s-running');
  const next = page.locator('#s-next');
  const progress = page.locator('#s-progress');
  const installation = page.locator('#s-installation');
  const attention = page.locator('#s-attention');
  const showDetails = async () => {
    if (!await page.locator('#s-details').evaluate(d => d.open)) await page.locator('#s-details > summary').click();
  };
  // The one arrow in Details, with its label for a screen reader.
  const current = () => page.locator('#s-disks li:has(.current > *)').evaluateAll(all => all.map(li => li.id + ' ' + li.querySelector('.current').textContent).join());
  const button = name => page.locator('#machine .actions').getByRole('button', { name, exact: true });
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
    await dialog.locator('.change').waitFor();
  };
  const verified = async n => {
    await page.locator(`.summary:has(#s-running .disk${n}) #s-installation`).getByText('Verified', { exact: true }).waitFor({ timeout: SLOW });
    assert.equal(await current(), `disk-${n} Running now`);
    assert.deepEqual([await next.count(), await progress.count(), await attention.count()], [0, 0, 0], 'a settled machine shows only what runs');
  };
  const shot = name => page.screenshot({ path: `/shots/${name}.png`, fullPage: true, style: '.toasts { visibility: hidden }' });

  try {
    const id = await launch('two-disks', true);
    const at = `instances/${id}/`;
    await open(id, 'two-disks');

    // The page offers two actions. The disks can only be read.
    assert.deepEqual(await page.locator('#machine button').allInnerTexts(), ['Install', 'Boot']);
    assert.equal(await page.locator('#machine :is(input, select, form)').count(), 0);
    assert.match(await running.innerText(), /Memory OS\s+Disk 0/);
    assert.equal(await page.locator('#machine details').count(), 1);
    assert.equal(await page.locator('#s-disks').isVisible(), false, 'Details starts closed');
    await showDetails();
    assert.equal(await current(), 'disk-0 Running now');
    assert.deepEqual(await page.locator('#s-disks .os').allInnerTexts(), ['Memory OS', 'Nothing installed', 'Nothing installed']);
    assert.equal(await page.locator('#machine').getByText(/^(Active|Installed)$/).count(), 0);
    const colors = await page.locator('#s-disks .which').evaluateAll(all => all.map(e => getComputedStyle(e).color));
    assert.deepEqual(colors, ['rgb(223, 199, 255)', 'rgb(167, 212, 255)', 'rgb(133, 244, 188)'], 'purple, blue and green');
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
      'After installation the machine will boot disk 1.', 'You cannot cancel after confirmation.', 'Definition web', 'ec2-boot-image-rocky:9-stage2']) {
      assert.ok(text.includes(part), `the confirmation has no ${part}: ${text}`);
    }
    // Each fact is there once. The words of the utility stay in Details, which starts closed.
    for (const once of [/erased/g, /You cannot cancel/g, /will boot disk 1/g]) assert.equal(text.match(once).length, 1, once + ' in ' + text);
    assert.doesNotMatch(text, /nothing was written|confirmation needed|planned request/);
    const raw = dialog.locator('pre');
    assert.equal(await raw.first().isVisible(), false);
    await shot('machine-confirm');
    await dialog.locator('summary').click();
    assert.match(await raw.first().innerText(), /confirmation needed/);
    assert.match(await raw.last().innerText(), /planned request/);
    await press('Cancel');
    assert.deepEqual(await keys(at), before);
    assert.deepEqual(await calls(), []);

    // One confirmation writes the request and reboots. The page can close, and it still knows the request.
    await pick('Install', 1, 'web');
    await press('Erase disk 1, install Rocky Linux 9 and reboot');
    await progress.getByText('In progress').waitFor();
    assert.match(await next.innerText(), /Disk 1 · Blue/, 'S3 requests disk 0 first, and the goal is disk 1');
    await page.locator('#s-install-1', { hasText: 'Erase disk 1, install Rocky Linux 9' }).waitFor();
    assert.deepEqual(await calls(), [
      `s3:PutObject ${at}disk1/definition.env`, `s3:PutObject ${at}boot/disk0`, `s3:PutObject ${at}disk1/nextboot`,
      `s3:PutObject ${at}disk1/install`, `ec2:RebootInstances ${id}`]);
    const request = JSON.parse(await file(at + 'disk1/install'));
    assert.equal(request.stage2_image, ROCKY9 + '-stage2');
    await open(id, 'two-disks');
    await progress.waitFor();
    assert.deepEqual([await button('Install').isDisabled(), await button('Boot').isDisabled()], [true, true]);
    await showDetails();
    await disk(1).getByText('Install requested').waitFor();
    await verified(1);
    assert.deepEqual(JSON.parse(await file(at + 'disk1/installed.json')), request);
    await disk(1).getByText(request.installation_id).waitFor();
    // The short name keeps the whole tag, and the title has the reference that is installed.
    const image = disk(1).locator('.mono[title]');
    assert.equal(await image.innerText(), 'ec2-boot-image-rocky:9-stage2');
    assert.ok((await image.getAttribute('title')).startsWith(ROCKY9 + '-stage2@sha256:'));
    assert.equal(await disk(1).getByRole('link', { name: 'web', exact: true }).getAttribute('href'), '#/definitions/web');
    assert.equal((await keys(at)).some(k => /install$|nextboot$/.test(k)), false);
    await shot('machine-verified');
    console.log('ok: install, follow and verify');

    // The definition describes the next install. It does not rename what is installed.
    const put = async values => page.request.put(BASE + 'api/definitions/web', { data: { keys: values },
      headers: { 'If-Match': (await (await fetch(BASE + 'api/definitions/web')).json()).ETAG } });
    assert.ok((await put({ STAGE1_IMAGE: UBUNTU26 + '-stage1', STAGE2_IMAGE: UBUNTU26 + '-stage2' })).ok());
    await open(id, 'two-disks');
    await running.getByText('Rocky Linux 9').waitFor();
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
    await running.getByText('Ubuntu 26.04').waitFor();
    await showDetails();
    await disk(1).getByText('Rocky Linux 9').waitFor();
    await disk(2).getByText('Ubuntu 26.04').waitFor();
    await shot('machine-details');
    console.log('ok: the other disk');

    // Boot 0 is hold. It installs nothing, and an OS boot removes it.
    await start('Boot');
    assert.equal(await dialog.locator('#boot-hold').isVisible(), false);
    await radio(0).check();
    assert.equal(await dialog.locator('#boot-hold input').isChecked(), true);
    await press('Continue');
    await dialog.getByText('with hold set. It stays there until you boot an installed OS.').waitFor();
    assert.doesNotMatch(await dialog.innerText(), /nothing was written|writes hold/);
    assert.equal(await dialog.locator('.note').count(), 0, 'a boot without a risk has no warning');
    await shot('machine-confirm-boot');
    await calls();
    await press('Hold and reboot into the memory OS');
    await running.getByText('Disk 0').waitFor({ timeout: SLOW });
    assert.match(await running.innerText(), /Memory OS\s+Disk 0\s+Hold/);
    assert.deepEqual(await calls(), [`s3:PutObject ${at}hold`, `ec2:RebootInstances ${id}`]);
    assert.equal(await installation.count(), 0);
    await shot('machine-hold');
    await start('Install');
    assert.deepEqual([await radio(1).isEnabled(), await radio(2).isEnabled()], [true, true]);
    await press('Cancel');
    await pick('Boot', 1);
    await press('Reboot into disk 1');
    await verified(1);
    assert.equal((await keys(at)).includes(at + 'hold'), false);
    await showDetails();
    await disk(1).getByText(request.installation_id).waitFor();
    console.log('ok: boot the memory OS and back');

    // What the page does with answers that the fake cannot give.
    const readPath = '**/api/instances/' + id;
    const verifyPath = '**/api/machines/' + id + '/verify';
    const installPath = '**/api/machines/' + id + '/install';
    const settled = await instance(id);
    const ours = { DISK: 'disk1', INSTALLED_ID: request.installation_id, RUNNING_ID: request.installation_id };
    const other = '22222222-2222-4333-8444-555555555555';
    const answers = { DISK: 'disk1', RUNNING_ID: other, INSTALLED_ID: request.installation_id, VERIFICATION: 'mismatch', REASON: 'the running OS has another installation' };
    for (const [answer, title, os] of [
      // The record of disk 1 is Rocky. The OS that answers is another one, or says nothing about itself.
      [{ ...answers, RUNNING_STAGE2: UBUNTU26 + '-stage2' }, 'Mismatch', 'Ubuntu 26.04'],
      [answers, 'Mismatch', 'Unknown OS'],
      [{ ...ours, VERIFICATION: 'verified', DISK: 'disk2' }, 'Unverified', 'Rocky Linux 9'],
      [{ ...ours, VERIFICATION: 'verified', INSTALLED_ID: other, RUNNING_ID: other }, 'Unverified', 'Rocky Linux 9'],
      [{ ...answers, DISK: 'disk2' }, 'Unverified', 'Rocky Linux 9'],
      [{ VERIFICATION: 'unverified', REASON: at + 'disk1/installed.json does not exist. The disk was installed without an identity' }, 'Unverified', 'Rocky Linux 9'],
    ]) {
      await page.route(verifyPath, route => route.fulfill({ json: answer }), { times: 1 });
      await open(id, 'two-disks');
      await installation.getByText(title, { exact: true }).waitFor();
      assert.doesNotMatch(await installation.innerText(), /instances\//i);
      assert.equal(await page.getByText('Verified', { exact: true }).count(), 0);
      const mismatch = title === 'Mismatch';
      assert.equal((await running.locator('strong').innerText()).trim(), os);
      assert.equal(await running.locator('.disk1').count(), mismatch ? 0 : 1);
      assert.equal(await current(), mismatch ? '' : 'disk-1 Running now', 'no arrow on a disk that does not match');
      assert.equal(await attention.count(), mismatch ? 1 : 0);
      if (mismatch) await attention.getByText('Needs attention', { exact: true }).waitFor();
      if (os === 'Ubuntu 26.04') {
        await shot('machine-mismatch');
        for (const action of ['Boot', 'Install']) {
          await start(action);
          assert.match(await dialog.innerText(), /Rocky Linux 9 · Mismatch/);
          await press('Cancel');
        }
      }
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
    await attention.getByText('The last request was not confirmed. It may still run at the next boot.').waitFor();
    assert.equal(await page.locator('#machine').getByText(refused).count(), 0, 'only the dialog has the raw error');
    // A lost response can be followed by a successful install on the requested disk.
    now = { ...settled, ACTIVE: 'disk2', CURRENT_BOOT: 'disk2', REQUESTED_BOOT: 'disk2', DISK2_INSTALLED_ID: other };
    await page.route(verifyPath, route => route.fulfill({ json: {
      DISK: 'disk2', INSTALLED_ID: other, RUNNING_ID: other, VERIFICATION: 'verified',
    } }), { times: 1 });
    await installation.getByText('Verified', { exact: true }).waitFor({ timeout: 8000 });
    assert.equal(await attention.count(), 0, 'verification of the new install resolves the lost response');
    now = waiting;
    await open(id, 'two-disks');
    await progress.getByText('has not reported since').waitFor();
    assert.match(await running.innerText(), /Unknown/);
    assert.match(await next.innerText(), /Disk 2 · Green/);
    assert.equal(await button('Install').isDisabled(), true);
    // The page follows without a click. After a timeout another action is possible.
    now = { ...waiting, PROGRESS: 'timeout', PROGRESS_REASON: 'no report in 10 minutes. The install is still in S3 and may wipe its disk at the next boot' };
    await page.locator('#s-attention.is-warn', { hasText: 'The pending install may still erase its disk at the next boot.' }).waitFor({ timeout: 8000 });
    await page.locator('#s-install-2', { hasText: 'Erase disk 2' }).waitFor();
    assert.equal(await button('Boot').isEnabled(), true);
    now = { ...waiting, PROGRESS: 'failed', PROGRESS_REASON: 'the memory OS stayed' };
    await open(id, 'two-disks');
    await page.locator('#s-attention.is-bad', { hasText: 'The pending install may still erase its disk at the next boot.' }).waitFor();
    await shot('machine-failed');
    // Between two boot files S3 names no disk. The page says so, and a failure there leaves the actions on.
    now = { ...settled, ACTIVE: 'unknown', PROGRESS: 'pending', PROGRESS_GOAL: 'unknown', PROGRESS_REASON: 'the memory OS works, and S3 names no disk to boot' };
    await open(id, 'two-disks');
    await next.getByText('Unknown', { exact: true }).waitFor();
    assert.equal(await button('Boot').isDisabled(), true);
    now = { ...now, PROGRESS: 'failed', PROGRESS_REASON: 'the memory OS stayed' };
    await page.locator('#s-attention.is-bad').waitFor({ timeout: 8000 });
    assert.equal((await attention.innerText()).trim(), 'Needs attention', 'no erase warning without a pending install');
    assert.equal(await button('Boot').isEnabled(), true);
    // A machine without progress can still have a wipe in S3. Hold blocks it and is the next boot.
    const quiet = { ...settled, PROGRESS: '', PROGRESS_GOAL: '', ACTIVE: 'unknown', REQUESTED_BOOT: 'disk0', DISK2_INSTALL: true, NEXTBOOT: 'disk2' };
    for (const [patch, runs, goal, blocked] of [
      [{ EC2_STATE: 'stopped', ACTIVE_UNKNOWN: 'EC2 says the machine is stopped' }, /Not running\s+EC2 says the machine is stopped\./, /Disk 2 · Green/, false],
      [{ EC2_STATE: 'stopped', ACTIVE_UNKNOWN: 'EC2 says the machine is stopped', HOLD: true }, /Not running/, /Memory OS\s+Disk 0\s+Hold/, true],
      [{ ACTIVE_UNKNOWN: 'SSM has not heard from the machine for 10 minutes', NEXTBOOT: '' }, /Unknown\s+SSM has not heard/, /Memory OS\s+Disk 0/, false],
    ]) {
      now = { ...quiet, ...patch };
      await open(id, 'two-disks');
      assert.match(await running.innerText(), runs);
      assert.match(await next.innerText(), goal);
      assert.equal((await page.locator('#s-install-2').innerText()).includes('Hold blocks it'), blocked);
      assert.equal(await installation.count(), patch.EC2_STATE ? 0 : 1);
      if (!patch.EC2_STATE) await installation.getByText('Unverified', { exact: true }).waitFor();
      assert.equal(await current(), '');
    }
    console.log('ok: a refused reboot, a failure and a timeout');

    // A failed read turns the actions off until a read succeeds, without a click.
    now = waiting;
    await open(id, 'two-disks');
    await progress.waitFor();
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
    assert.deepEqual(await dialog.locator('code[title]').allTextContents(), ['ec2-boot-image-rocky:9-stage2', 'ec2-boot-image-ubuntu:26.04-stage2']);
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
    await verified(1);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 360);
    for (const name of ['Install', 'Boot']) assert.ok((await button(name).boundingBox()).height >= 44, name + ' is easy to tap');
    await shot('machine-phone');
    await showDetails();
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 360);
    await shot('machine-details-phone');
    console.log('ok: a single OS disk');

    // A risk that only the words of the utility have is in the open part of the dialog too.
    await page.setViewportSize({ width: 1400, height: 900 });
    await open(DB1, 'db-01');
    await verified(1);
    await pick('Install', 1, 'web');
    await dialog.locator('.note.is-bad').getByText('Disk 1 drops TRANSITION.', { exact: true }).waitFor();
    assert.equal(await dialog.locator('pre').first().isVisible(), false);
    await shot('machine-confirm-risk');
    await press('Cancel');
    const stops = 'the memory OS is installing and this request stops that install';
    await page.route('**/api/machines/' + DB1 + '/boot', async route => {
      const response = await route.fetch();
      const body = await response.json();
      await route.fulfill({ response, json: { ...body, error: body.error + '; ' + stops, output: body.output + '\nsomething new' } });
    });
    await pick('Boot', 1);
    assert.deepEqual(await dialog.locator('.note.is-bad p').allInnerTexts(), ['The memory OS is installing and this request stops that install.', 'Something new.']);
    await press('Cancel');
    await page.unroute('**/api/machines/' + DB1 + '/boot');
    console.log('ok: every risk is visible');

    await slowAnswers(browser, id);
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
