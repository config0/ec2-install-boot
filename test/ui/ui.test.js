// Clicks through the UI in Chromium against `task ui-demo`, and writes the pictures to /shots.
// It fails on an error in the log of the browser. Used by: task ui-test
'use strict';
const { chromium } = require('playwright');

const BASE = 'http://127.0.0.1:8484/';
const WEB1 = 'i-0a1b2c3d4e5f60718';
const WEB2 = 'i-0b7e41c9a2d835f06';
const WEB4 = 'i-0e52f1a6b9c3d7480';
const DB1 = 'i-0c18e5f3d7a9b4262';
const API1 = 'i-09d3a7c5e1f8b2640';
const API2 = 'i-03f6b8d2a4e917c5d';
const SLOW = 60000;

let page0;
const problems = [];
// The refusals of the API are answers with status 409 and 412, and the test makes one 502. The browser logs them as errors, and the test asks for them.
const expected = /Failed to load resource: the server responded with a status of (409|412|502)/;

function watch(page, name) {
  page.on('response', async r => {
    if (r.status() !== 400) return;
    const body = await r.text().catch(e => e.message);
    problems.push(`${name}: ${r.request().method()} ${r.url()} returned 400: ${body}`);
  });
  page.on('console', m => {
    if ((m.type() === 'error' || m.type() === 'warning') && !expected.test(m.text())) problems.push(`${name}: console ${m.type()}: ${m.text()}`);
  });
  page.on('pageerror', e => problems.push(`${name}: page error: ${e.message}`));
  page.on('requestfailed', r => problems.push(`${name}: request failed: ${r.url()} ${r.failure()?.errorText}`));
}

// onlyOff says whether there is a button for the selector and every one of them is off.
const onlyOff = sel => page0.evaluate(s => { const l = [...document.querySelectorAll(s)]; return l.length > 0 && l.every(b => b.disabled); }, sel);

function same(got, want, what) {
  if (got !== want) throw new Error(`${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
}

async function instanceApi(id) {
  const r = await fetch(BASE + 'api/instances/' + encodeURIComponent(id));
  if (!r.ok) throw new Error(`instance ${id}: ${r.status}`);
  return r.json();
}

function samePostBodies(got, want, what) {
  same(got.length, want.length, what + ' length');
  for (let i = 0; i < want.length; i++) {
    const g = got[i];
    const w = want[i];
    same(JSON.stringify(g.ids), JSON.stringify(w.ids), what);
    for (const k of Object.keys(w)) {
      if (k === 'ids') continue;
      same(g[k], w[k], `${what}[${i}].${k}`);
    }
  }
}

async function waitPostCount(arr, n, what) {
  const end = Date.now() + SLOW;
  while (arr.length < n && Date.now() < end) await new Promise(r => setTimeout(r, 50));
  same(arr.length, n, what);
}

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
  const context = await browser.newContext({ viewport: { width: 1400, height: 900 } });
  const page = await context.newPage();
  page0 = page;
  watch(page, 'page');
  // The pictures have no toast of an earlier step, and the bar of the form is in the page, not over it.
  const shot = async (name, fullPage = true) => {
    await page.evaluate(() => { document.querySelectorAll('.toast').forEach(t => t.remove()); window.scrollTo(0, 0); });
    const style = await page.addStyleTag({ content: '.save { position: static !important; }' });
    await page.screenshot({ path: `/shots/${name}.png`, fullPage });
    await style.evaluate(e => e.remove());
  };
  // open goes to a page and waits for its heading: a change of the hash alone does not reload the page.
  const open = async (hash, heading) => {
    await page.goto(BASE + hash);
    await page.locator('main h1', { hasText: heading }).first().waitFor();
  };
  const dialog = page.locator('#dlg');
  const machinePill = text => page.locator('#machine .title .pill').filter({ hasText: text });
  const statusLog = () => page.locator('#machine pre.lines.raw');
  const settled = async (state, what) => {
    await machinePill(state).waitFor({ timeout: SLOW });
    await page.locator('.note', { hasText: 'Reading again' }).waitFor({ state: 'detached', timeout: SLOW });
    console.log('ok:', what);
  };

  // A failed save or refresh must never trigger a second write.
  async function saveOutcomes(path, readPath, field, button) {
    const save = page.getByRole('button', { name: button });
    const input = page.locator(field);
    await input.fill('keep my edit');
    let writes = 0;
    const target = BASE + 'api/' + path;
    const read = BASE + 'api/' + readPath;
    await page.route(read, route => route.fulfill({ status: 502, json: { error: 'read failed' } }));
    await page.route(target, route => {
      if (route.request().method() !== 'PUT') return route.fallback();
      writes++;
      if (writes === 1 && path === 'instances') return route.fulfill({ status: 412, json: { error: 'the change is already written, but disk settings changed' } });
      if (writes === 1) return route.fulfill({ status: 409, json: { error: 'write refused' } });
      if (writes === 2) return route.fulfill({ status: 200, body: '{' });
      if (writes === 3) return route.fulfill({ status: 502, json: { error: 'the change is already written, but the fleet could not be read back', output: 'file saved' } });
      return route.fulfill({ json: { output: 'Next boot: the memory OS stays' } });
    });
    const conflict = path === 'instances' ? 'already written' : 'write refused';
    for (const message of [conflict, 'Save outcome unknown', 'fleet could not be read back', 'Saved, but']) {
      await save.click();
      const notice = page.locator('main .note', { hasText: message });
      await notice.waitFor({ timeout: 5000 });
      if (message === 'already written') same(await page.getByText('Nothing was written', { exact: false }).count(), 0, 'no contradictory save message');
      if (message === 'fleet could not be read back') {
        same(await notice.getByText('file saved').count(), 1, button + ' keeps the write result');
        if (!await notice.getByRole('button', { name: 'Load it again' }).isVisible()) problems.push(button + ' offers no reload after a failed fleet check');
      }
      if (message === 'Saved, but' && path === 'instances') {
        if (!(await notice.innerText()).includes('Next boot:')) problems.push('failed refresh hides the next boot');
        if (!await page.locator('.toast', { hasText: 'Next boot:' }).isVisible()) problems.push('disk save waited for refresh to show the result');
      }
      same(await input.inputValue(), 'keep my edit', button + ' keeps edits');
      same(await save.isEnabled(), true, button + ' unlocks');
    }
    same(writes, 4, button + ' never retries');
    await page.unroute(target);
    if (read !== target) await page.unroute(read);
  }

  try {
    await open('#/definitions/web', 'web');
    await saveOutcomes('definitions/web', 'definitions/web', '#f-KERNEL_OPTIONS', 'Save the definition');
    await open('#/scripts/10-hostname.sh', '10-hostname.sh');
    await saveOutcomes('scripts/10-hostname.sh', 'scripts/10-hostname.sh', '#script-body', 'Save the script');
    await open('#/machines/' + WEB1, 'web-01');
    await page.locator('#s-own-1 summary').click();
    await saveOutcomes('instances', 'instances/' + WEB1, '#own-1-KERNEL_OPTIONS', 'Save disk 1 settings');

    // Machines
    await open('#/machines', 'Machines');
    await page.locator('#rows tr').nth(6).waitFor();
    same(await page.locator('#rows tr').count(), 7, 'machines');
    same(await page.locator('#rows tr').first().locator('.name').innerText(), 'api-01', 'the machine with a problem is first');
    await page.locator('nav#nav .num').first().waitFor();
    await shot('machines');
    await page.locator('#theme').click();
    await shot('machines-light');
    await page.locator('#theme').click();
    await page.setViewportSize({ width: 390, height: 844 });
    same(await page.evaluate(() => document.documentElement.scrollWidth), 390, 'machines fit the phone');
    await shot('machines-mobile');
    const imageDetails = page.locator('#rows .image').first();
    await imageDetails.locator('summary').press('Enter');
    same(await imageDetails.locator('code').innerText(), 'docker.io/config0/ec2-boot-image-ubuntu:26.04-stage2', 'full installed image');
    same(await page.evaluate(() => document.documentElement.scrollWidth), 390, 'full image fits the phone');
    await page.locator('#menu').click();
    await page.locator('#side').waitFor();
    await page.keyboard.press('Escape');
    await page.locator('#side').waitFor({ state: 'hidden' });
    await page.setViewportSize({ width: 1400, height: 900 });
    await page.fill('#q', 'missing');
    await page.locator('#rows .none').waitFor();
    await page.fill('#q', 'web');
    same(await page.locator('#rows tr').count(), 4, 'find');
    await page.fill('#q', '');
    await page.selectOption('#def', 'api');
    same(await page.locator('#rows tr').count(), 2, 'filter by definition');
    await page.selectOption('#def', '');
    await page.locator('.chip', { hasText: 'Need you' }).click();
    same(await page.locator('#rows tr').count(), 1, 'filter by state');
    await page.locator('.chip', { hasText: 'All' }).click();
    await page.check('#pending');
    same(await page.locator('#rows tr').count(), 3, 'only with a pending request');
    same((await page.locator('#rows tr .name').allInnerTexts()).sort().join('\n'), 'api-01\nweb-03\nweb-04', 'pending request machines');
    await page.uncheck('#pending');
    // A machine that a filter hides is not chosen any more
    await page.locator(`input[aria-label="Select web-01"]`).check();
    await page.locator('.tools b', { hasText: '1 machine selected' }).waitFor();
    await page.locator('.chip', { hasText: 'Stopped' }).click();
    await page.locator('.tools b', { hasText: 'selected' }).waitFor({ state: 'detached' });
    same(await page.getByRole('button', { name: 'Reboot', exact: true }).count(), 0, 'no reboot of a hidden machine');
    await page.locator('.chip', { hasText: 'All' }).click();
    same(await page.locator(`input[aria-label="Select web-01"]`).isChecked(), false, 'the hidden machine is not chosen');
    console.log('ok: machines');

    // Both views use the same fleet read. Changing views must leave no selection behind.
    const map = page.locator('.s3-map');
    const mapView = page.getByRole('button', { name: 'S3 map', exact: true });
    const listView = page.getByRole('button', { name: 'List', exact: true });
    const mapRequests = [];
    const recordMap = r => mapRequests.push(r.url());
    page.on('request', recordMap);
    await page.getByLabel('Select web-01', { exact: true }).check();
    await mapView.click();
    await map.getByText('s3://my-bucket').waitFor();
    same(await page.locator('#fleet, .tools [data-act]').count(), 0, 'map has no bulk actions');
    same(await map.locator('.name').count(), 7, 'all machines on map');
    const web = map.locator('.branch', { hasText: 'teams/demo/app/web/' });
    same(await web.locator('.name').count(), 4, 'machines sharing the web role');
    await shot('s3-map');
    await page.locator('#theme').click();
    await shot('s3-map-light');
    await page.setViewportSize({ width: 390, height: 844 });
    same(await page.evaluate(() => document.documentElement.scrollWidth), 390, 'map fits the phone');
    await shot('s3-map-mobile-light');
    await page.locator('#theme').click();
    await shot('s3-map-mobile');
    await web.locator('.group').press('Space');
    same(await web.locator('.members').isVisible(), false, 'collapse membership');
    await web.locator('.group').press('Enter');
    const installing = web.locator('.map-machine', { hasText: 'web-04' });
    await installing.locator('summary').press('Enter');
    const paths = installing.locator('.paths');
    await paths.getByText(`instances/${WEB4}/disk1/install`, { exact: true }).waitFor();
    await paths.getByText(`instances/${WEB4}/assigned/demo/app/web`, { exact: true }).waitFor();
    await paths.getByText(`used/${WEB4}`, { exact: true }).waitFor();
    same(await paths.locator('a').getAttribute('href'), '#/definitions/web', 'linked definition');
    same(await page.evaluate(() => document.documentElement.scrollWidth), 390, 'expanded paths fit the phone');
    same(await map.getByText(/boot\/disk0/).count(), 0, 'a memory OS target does not imply a boot marker');
    await page.setViewportSize({ width: 1280, height: 800 });
    same(await page.evaluate(() => document.documentElement.scrollWidth), 1280, 'map fits the laptop');
    await shot('s3-map-paths');
    await page.fill('#q', `instances/${WEB4}/disk1/install`);
    same(await map.locator('.name').innerText(), 'web-04', 'find by request key');
    await page.fill('#q', '');
    await page.check('#pending');
    same(await map.locator('.name').count(), 3, 'pending on the map');
    await page.selectOption('#def', 'web');
    same(await map.locator('.name').count(), 2, 'definition on the map');
    await page.locator('.chip', { hasText: 'Moving' }).click();
    same(await map.locator('.name').innerText(), 'web-04', 'state on the map');
    await page.fill('#q', 'missing');
    await page.getByText('No machine matches.').waitFor();
    await page.fill('#q', 'teams/demo/app/web/');
    await listView.click();
    same(await page.locator('#rows .name').innerText(), 'web-04', 'filters kept across views');
    await page.uncheck('#pending');
    await page.locator('.chip', { hasText: 'All' }).click();
    same(await page.getByLabel('Select web-01', { exact: true }).isChecked(), false, 'map cleared the selection');
    await shot('machines-laptop');
    await mapView.press('Enter');
    page.off('request', recordMap);
    same(mapRequests.join(), '', 'switching and filtering made no requests');
    await web.getByRole('link', { name: 'web-01' }).press('Enter');
    await page.locator('#machine h1', { hasText: 'web-01' }).waitFor();
    await page.goBack();
    await map.waitFor();
    same(await page.inputValue('#q'), 'teams/demo/app/web/', 'back restores the filtered map');
    await page.setViewportSize({ width: 1400, height: 900 });
    console.log('ok: S3 map, paths, filters and navigation');

    // Check: one finding
    await open('#/check', 'Bucket check');
    await page.locator('.finds li').first().waitFor();
    same(await page.locator('.finds li').count(), 1, 'findings');
    await shot('check');
    await page.getByRole('button', { name: 'Check again' }).click();
    await page.locator('.finds li').first().waitFor();
    console.log('ok: check');

    // The pages that are only read
    await open('#/definitions', 'Definitions');
    await page.locator('.card').nth(2).waitFor();
    await shot('definitions');
    await open('#/scripts', 'Scripts');
    await page.locator('#main tbody tr').nth(2).waitFor();
    await shot('scripts');
    await open('#/scripts/10-hostname.sh', '10-hostname.sh');
    await page.locator('#script-body').waitFor();
    await shot('script');
    await open('#/machines/' + WEB1, 'web-01');
    await page.locator('#s-own-1').waitFor();
    same(await page.locator('#own-1-TRANSITION').isVisible(), false, 'disk 1 settings form starts closed');
    await page.locator('#s-values', { hasText: 'rocky:9-stage2' }).waitFor();
    await statusLog().waitFor();
    await page.locator('#machine pre.lines.raw', { hasText: 'install is done' }).waitFor();
    await shot('machine');
    await page.locator('#theme').click();
    await shot('machine-light');
    await page.locator('#theme').click();

    // Hold, and clear hold, with the reads every 3 seconds
    await page.getByRole('button', { name: 'Hold', exact: true }).click();
    await dialog.getByText('touches no OS disk').waitFor();
    await dialog.getByRole('button', { name: 'Hold', exact: true }).click();
    await page.locator('.note', { hasText: 'Reading again' }).waitFor();
    await settled('Holding', 'hold');
    await page.getByRole('button', { name: 'Clear hold', exact: true }).first().click();
    await dialog.getByRole('button', { name: 'Clear hold', exact: true }).click();
    await settled('OS 1', 'clear hold');

    // A plain reboot asks first, names the machine, and reads again until OS 1 is back
    const showBeforeReboot = await instanceApi(WEB1);
    const sinceBeforeReboot = showBeforeReboot.STATUS_SINCE;
    // The open tab predates a reboot through the CLI.
    const rebootPath = '**/api/instances/' + WEB1;
    await page.route(rebootPath, route => route.fulfill({ json: { ...showBeforeReboot, STATUS_SINCE: '2020-01-01T00:00:00Z' } }), { times: 1 });
    await page.reload();
    await statusLog().waitFor();
    const logAtReboot = await statusLog().innerText();
    // EC2 can accept a reboot well before the next boot report appears.
    let reads = 0, reading = false, overlap = false;
    await page.route(rebootPath, async route => {
      if (reading) overlap = true;
      reading = true;
      const n = ++reads;
      if (n === 2) await new Promise(resolve => setTimeout(resolve, 3500));
      if (n <= 3) await route.fulfill({ json: showBeforeReboot });
      else await route.continue();
      reading = false;
    });
    await page.getByRole('button', { name: 'Reboot', exact: true }).click();
    await dialog.locator('li', { hasText: 'web-01' }).filter({ hasText: WEB1 }).waitFor();
    await dialog.getByRole('button', { name: 'Reboot', exact: true }).click();
    await page.locator('.note', { hasText: 'Reading again' }).waitFor();
    await settled('OS 1', 'reboot');
    await page.unroute(rebootPath);
    same(overlap, false, 'a slow status read never overlaps the next poll');
    same(reads >= 6, true, 'waits for a new report and two stable reads');
    const showAfterReboot = await instanceApi(WEB1);
    same(await statusLog().innerText(), logAtReboot, 'status log unchanged across reboot');
    same(showAfterReboot.STATUS_SINCE !== sinceBeforeReboot, true, 'STATUS_SINCE changed after reboot');

    // Install of one machine: disk and boot are chosen first, and cancel sends nothing
    let sent = 0;
    const count = r => { if (r.url().includes('/api/instances/install')) sent++; };
    page.on('request', count);
    await open('#/machines/' + DB1, 'db-01');
    await page.getByRole('button', { name: 'Install', exact: true }).click();
    await dialog.locator('#action-disk').waitFor();
    await page.selectOption('#action-disk', '2');
    await dialog.getByText('wipes disk 2 and installs').waitFor();
    await page.selectOption('#action-disk', '1,2');
    await dialog.getByText('wipes disks 1 and 2').waitFor();
    await page.selectOption('#action-disk', '1');
    await dialog.locator('#action-boot').waitFor();
    await page.selectOption('#action-boot', '1');
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install, then boot disk 1 and reboot' }).waitFor();
    await page.selectOption('#action-boot', '');
    await dialog.getByText('The memory OS wipes disk 1').waitFor();
    same(await onlyOff('button[data-act]'), true, 'the action buttons are off while the dialog is open');
    same(sent, 0, 'requests before the confirm');
    same(await dialog.locator('input[type=checkbox]').count(), 1, 'only the reboot box');
    await shot('install-confirm', false);
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install', exact: true }).waitFor();
    await dialog.locator('input[type=checkbox]').check();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    same(sent, 0, 'requests after cancel');
    await page.waitForFunction(() => [...document.querySelectorAll('button[data-act]')].some(b => b.textContent === 'Install' && !b.disabled));
    const dbPosts = [];
    const recordDb = r => { if (r.method() === 'POST' && r.url().includes('/api/instances/install')) dbPosts.push(JSON.parse(r.postData())); };
    page.on('request', recordDb);
    await page.getByRole('button', { name: 'Install', exact: true }).click();
    await dialog.locator('#action-disk').waitFor();
    same(await dialog.locator('#action-disk').inputValue(), '1', 'install defaults to disk 1');
    await page.selectOption('#action-boot', '1');
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install, then boot disk 1 and reboot' }).click();
    await dialog.getByText('disk 1 runs now').waitFor();
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install, then boot disk 1 and reboot' }).click();
    await page.locator('.note', { hasText: 'Reading again' }).waitFor();
    await settled('OS 1', 'install');
    samePostBodies(dbPosts, [
      { ids: [DB1], reboot: true, yes: false, disk: '1', boot: '1' },
      { ids: [DB1], reboot: true, yes: true, disk: '1', boot: '1' },
    ], 'db-01 running reinstall');
    page.off('request', count);
    page.off('request', recordDb);

    // Install of two machines: the API wants yes, and the dialog shows its sentences
    const posts = [];
    const record = r => { if (r.method() === 'POST' && r.url().includes('/api/instances/install')) posts.push(JSON.parse(r.postData())); };
    page.on('request', record);
    const batch = async () => {
      await page.getByRole('button', { name: 'Install', exact: true }).click();
      await dialog.locator('#action-disk').waitFor();
      await dialog.getByText('web-02').waitFor();
      await dialog.getByText(WEB2).waitFor();
    };
    await open('#/machines', 'Machines');
    await page.locator(`input[aria-label="Select web-01"]`).check();
    await page.locator(`input[aria-label="Select web-02"]`).check();
    // The run with a reboot: the API wants yes, its command has --disk 1 --reboot --yes, and cancel sends nothing more
    await batch();
    await page.selectOption('#action-disk', '2');
    await page.selectOption('#action-disk', '1');
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install and reboot' }).click();
    await dialog.getByText('this is for 2 instances').waitFor();
    await dialog.getByText('--disk 1 --reboot --yes').waitFor();
    same(await dialog.locator('input[type=checkbox]').count(), 0, 'no box to tick in the second dialog');
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await waitPostCount(posts, 1, 'the cancelled batch request');
    samePostBodies(posts, [{ ids: [WEB1, WEB2], reboot: true, yes: false, disk: '1' }], 'the requests of the cancelled batch');
    // A separate run without a reboot: the same request, and then the same with yes
    posts.length = 0;
    await batch();
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install' }).click();
    await dialog.getByText('this is for 2 instances').waitFor();
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install' }).click();
    await page.locator('.toast', { hasText: WEB2 }).waitFor();
    await waitPostCount(posts, 2, 'the accepted batch requests');
    samePostBodies(posts, [
      { ids: [WEB1, WEB2], reboot: false, yes: false, disk: '1' },
      { ids: [WEB1, WEB2], reboot: false, yes: true, disk: '1' },
    ], 'the requests of the accepted batch');
    page.off('request', record);
    // Pending install is cleared with Boot to the memory OS, which cancels the queued wipe
    const bootPostOk = () => page.waitForResponse(r => r.request().method() === 'POST' && r.url().includes('/api/instances/boot') && r.ok());
    const disk1InstallRow = () => page.locator('#s-request tr', { hasText: 'disk1/install' });
    for (const id of [WEB1, WEB2]) {
      await open('#/machines/' + id, id === WEB1 ? 'web-01' : 'web-02');
      await page.locator('#machine').waitFor();
      await page.getByRole('button', { name: 'Boot', exact: true }).click();
      await dialog.locator('#action-disk').waitFor();
      await page.selectOption('#action-disk', '0');
      await dialog.getByText('cancels any hold and any queued install').waitFor();
      await dialog.locator('input[type=checkbox]').uncheck();
      await Promise.all([
        bootPostOk(),
        dialog.getByRole('button', { name: 'Boot the memory OS', exact: true }).click(),
      ]);
      await disk1InstallRow().getByText('not set').waitFor();
      const queued = await instanceApi(id);
      same(queued.REQUESTED_BOOT, 'disk0', 'queued boot clears requested boot');
      same(!!queued.DISK1_INSTALL, false, 'queued boot clears disk1 install');
      same(!!queued.DISK2_INSTALL, false, 'queued boot clears disk2 install');
    }
    console.log('ok: install');

    // Install is offered on a stopped machine, and the API decides what happens
    await open('#/machines/' + API2, 'api-02');
    same(await page.getByRole('button', { name: 'Install', exact: true }).isEnabled(), true, 'install on a stopped machine');
    await page.getByRole('button', { name: 'Install', exact: true }).click();
    await dialog.locator('#action-disk').waitFor();
    await page.selectOption('#action-disk', '1,2');
    await dialog.getByText('wipes disks 1 and 2').waitFor();
    await page.selectOption('#action-boot', '2');
    await dialog.getByRole('button', { name: 'Wipe disks 1 and 2 and install, then boot disk 2', exact: true }).waitFor();
    same(await dialog.locator('input[type=checkbox]').count(), 0, 'no reboot box for a stopped machine');
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    // Later steps start on web-02. web-01 and web-02 have boot/disk0 from the batch boot to the memory OS. db-01 has no install pending after its install with reboot. api-02 is still stopped.

    // An answer that comes after the operator has gone to another page draws nothing there
    await open('#/machines/' + WEB2, 'web-02');
    let slow = true;
    await page.route('**/api/instances/hold', async route => {
      if (slow) await new Promise(r => setTimeout(r, 2500));
      await route.continue();
    });
    await page.getByRole('button', { name: 'Hold', exact: true }).click();
    await dialog.locator('input[type=checkbox]').uncheck();
    const holdDone = page.waitForResponse(r => r.request().method() === 'POST' && r.url().includes('/api/instances/hold') && r.ok());
    await Promise.all([
      holdDone,
      dialog.getByRole('button', { name: 'Hold', exact: true }).click(),
    ]);
    await page.evaluate(id => { location.hash = '#/machines/' + id; }, DB1);
    await page.locator('main h1', { hasText: 'db-01' }).waitFor();
    same(await page.locator('main h1').first().innerText(), 'db-01', 'the page of the machine that was opened last');
    same(await page.getByRole('button', { name: 'Clear hold' }).count(), 0, 'nothing of the other machine is drawn');
    slow = false;
    await open('#/machines/' + WEB2, 'web-02');
    await page.getByRole('button', { name: 'Clear hold', exact: true }).first().click();
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Clear hold', exact: true }).click();
    await page.getByRole('button', { name: 'Hold', exact: true }).waitFor();
    await page.unroute('**/api/instances/hold');

    // An action that was done, and a reading after it that failed
    let broken = false;
    await page.route('**/api/instances/' + WEB2, async route => {
      if (broken) await route.fulfill({ status: 502, contentType: 'application/json', body: '{"error":"EC2 is down"}' });
      else await route.continue();
    });
    await page.getByRole('button', { name: 'Hold', exact: true }).click();
    await dialog.locator('input[type=checkbox]').uncheck();
    broken = true;
    await dialog.getByRole('button', { name: 'Hold', exact: true }).click();
    await page.locator('.note', { hasText: 'The action was done' }).waitFor();
    await page.locator('.note', { hasText: 'This page is old' }).waitFor();
    same(await onlyOff('button[data-act]'), true, 'the old page offers no action');
    broken = false;
    await page.getByRole('button', { name: 'Read it again' }).click();
    await page.getByRole('button', { name: 'Clear hold', exact: true }).first().waitFor();
    await page.getByRole('button', { name: 'Clear hold', exact: true }).first().click();
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Clear hold', exact: true }).click();
    await page.getByRole('button', { name: 'Hold', exact: true }).waitFor();
    await page.unroute('**/api/instances/' + WEB2);
    console.log('ok: late answers and a failed reading');

    // Hold without a reboot: the file is written, and nothing reads again
    await open('#/machines/' + WEB2, 'web-02');
    await page.getByRole('button', { name: 'Hold', exact: true }).click();
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Hold', exact: true }).click();
    await page.getByRole('button', { name: 'Clear hold', exact: true }).first().waitFor();
    same(await page.locator('.note', { hasText: 'Reading again' }).count(), 0, 'no reads without a reboot');
    await page.getByRole('button', { name: 'Clear hold', exact: true }).first().click();
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Clear hold', exact: true }).click();
    await page.getByRole('button', { name: 'Hold', exact: true }).waitFor();

    // A reboot is refused while install is pending, and boot to the memory OS clears it
    await page.getByRole('button', { name: 'Install', exact: true }).click();
    await dialog.locator('#action-disk').waitFor();
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install', exact: true }).click();
    await dialog.getByText('stays in the memory OS while an OS runs now').waitFor();
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install', exact: true }).click();
    await page.locator('#s-request tr', { hasText: 'disk1/install' }).locator('.tag', { hasText: 'set' }).waitFor();
    same(await page.getByRole('button', { name: 'Install', exact: true }).isEnabled(), true, 'install is still offered with install pending');
    same(await page.locator('.note', { hasText: 'Reading again' }).count(), 0, 'queued install does not wait for a reboot');
    const sinceBeforeRebootRefusal = (await instanceApi(WEB2)).STATUS_SINCE;
    await page.getByRole('button', { name: 'Reboot', exact: true }).click();
    await dialog.getByRole('button', { name: 'Reboot', exact: true }).click();
    await dialog.getByText('pending install').waitFor();
    await dialog.getByRole('button', { name: 'Reboot', exact: true }).waitFor();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    same((await instanceApi(WEB2)).STATUS_SINCE, sinceBeforeRebootRefusal, 'cancel on need_yes reboot sent no reboot');
    await page.getByRole('button', { name: 'Boot', exact: true }).click();
    await dialog.locator('#action-disk').waitFor();
    await page.selectOption('#action-disk', '0');
    await dialog.locator('input[type=checkbox]').uncheck();
    await Promise.all([
      page.waitForResponse(r => r.request().method() === 'POST' && r.url().includes('/api/instances/boot') && r.ok()),
      dialog.getByRole('button', { name: 'Boot the memory OS', exact: true }).click(),
    ]);
    await page.locator('#s-request tr', { hasText: 'disk1/install' }).getByText('not set').waitFor();
    await page.getByRole('button', { name: 'Install', exact: true }).waitFor();
    console.log('ok: refusal of a reboot');

    // Disk settings on web-01: kernel options on disk 2 only, then transition on disk 1
    await open('#/machines/' + WEB1, 'web-01');
    const disk1KernelBefore = await page.locator('#s-values tr', { hasText: 'KERNEL_OPTIONS' }).first().innerText();
    await page.locator('#s-own-2 summary').click();
    await page.locator('#own-2-KERNEL_OPTIONS').fill('isolcpus=2-7 nohz_full=2-7');
    await page.getByRole('button', { name: 'Save disk 2 settings' }).click();
    await page.locator('#s-values tr', { hasText: 'KERNEL_OPTIONS' }).filter({ hasText: 'isolcpus=2-7' }).filter({ hasText: `instances/${WEB1}/disk2/definition.env` }).waitFor();
    same(await page.locator('#s-values tr', { hasText: 'KERNEL_OPTIONS' }).first().innerText(), disk1KernelBefore, 'disk 1 kernel options unchanged');
    await page.locator('#s-own-1 summary').click();
    await page.locator('#own-1-TRANSITION').selectOption('kexec');
    await page.getByRole('button', { name: 'Save disk 1 settings' }).click();
    await page.locator('#s-values tr', { hasText: 'TRANSITION' }).filter({ hasText: `instances/${WEB1}/disk1/definition.env` }).waitFor();
    same(await page.locator('#own-1-TRANSITION').isVisible(), true, 'disk 1 settings stay open after save');
    await page.locator('#own-1-TRANSITION').selectOption('');
    await page.getByRole('button', { name: 'Save disk 1 settings' }).click();
    await page.locator('#s-values tr', { hasText: 'TRANSITION' }).first().filter({ hasText: '(the default)' }).waitFor();
    console.log('ok: values of a machine');

    // A definition: look, edit, save, a second save over the first, create, delete
    await open('#/definitions/web', 'web');
    await page.locator('#f-STAGE1_IMAGE').waitFor();
    await shot('definition');
    const puts = [];
    page.on('request', r => { if (r.method() === 'PUT' && r.url().includes('/api/definitions/web')) puts.push(JSON.parse(r.postData())); });
    await page.locator('input[name=TRANSITION][value=kexec]').check();
    await page.getByRole('group', { name: 'Stage 2 scripts' }).locator('input[value="20-ssh-keys.sh"]').check();
    await page.getByRole('button', { name: 'Save the definition' }).click();
    await page.locator('.note.is-ok', { hasText: 'Each instance that uses it gets this at the next install.' }).waitFor();
    same(JSON.stringify(puts[0]), JSON.stringify({ keys: { TRANSITION: 'kexec', STAGE2_SCRIPTS: '10-hostname.sh,20-ssh-keys.sh,30-agent.sh' } }), 'a save sends only the keys that changed');
    const second = await context.newPage();
    watch(second, 'second page');
    await second.goto(BASE + '#/definitions/web');
    await second.locator('#f-STAGE1_IMAGE').waitFor();
    await second.locator('input[name=TRANSITION][value=switchroot]').check();
    await second.getByRole('button', { name: 'Save the definition' }).click();
    await second.locator('.note.is-ok').waitFor();
    await page.locator('input[name=TRANSITION][value=switchroot]').check();
    await page.getByRole('button', { name: 'Save the definition' }).click();
    await page.locator('.note.is-bad', { hasText: 'somebody else changed definitions/web/definition.env' }).waitFor();
    await page.getByRole('button', { name: 'Load it again' }).click();
    await page.locator('.note.is-bad').waitFor({ state: 'detached' });
    await page.locator('#f-STAGE1_IMAGE').waitFor();
    await page.locator('input[name=TRANSITION][value=switchroot]:checked').waitFor();
    await second.close();
    // After a save the page shows the file that was written: take away the image of web, and default shows through
    const image = await page.inputValue('#f-STAGE1_IMAGE');
    await page.fill('#f-STAGE1_IMAGE', '');
    await page.getByRole('button', { name: 'Save the definition' }).click();
    await page.waitForFunction(() => document.querySelector('#f-STAGE1_IMAGE').placeholder.includes('from definitions/default/definition.env'));
    await page.fill('#f-STAGE1_IMAGE', image);
    await page.getByRole('button', { name: 'Save the definition' }).click();
    await page.waitForFunction(() => document.querySelector('#f-STAGE1_IMAGE').placeholder === 'not set');
    console.log('ok: definition and 412');

    await open('#/new-definition', 'New definition');
    await page.fill('#dn', 'staging');
    await page.fill('#f-STAGE1_IMAGE', 'docker.io/config0/ec2-boot-image-rocky:10-stage1');
    await page.fill('#f-STAGE2_IMAGE', 'docker.io/config0/ec2-boot-image-rocky:10-stage2');
    await page.fill('#f-KERNEL_OPTIONS', 'quiet');
    await page.getByRole('group', { name: 'Stage 2 scripts' }).locator('input[value="30-agent.sh"]').check();
    await page.getByRole('button', { name: 'Create the definition' }).click();
    await page.locator('main h1', { hasText: 'staging' }).waitFor();
    await page.locator('#f-KERNEL_OPTIONS').waitFor();
    same(await page.inputValue('#f-KERNEL_OPTIONS'), 'quiet', 'staging kernel options');
    await page.locator('#nav a[data-page=definitions] .num', { hasText: '4' }).waitFor();
    await page.getByRole('button', { name: 'Delete staging' }).click();
    await dialog.getByText('definitions/staging/definition.env', { exact: true }).waitFor();
    await dialog.getByRole('button', { name: 'Delete staging' }).click();
    await page.locator('main h1', { hasText: 'Definitions' }).waitFor();
    await page.locator('.card').nth(2).waitFor();
    same(await page.locator('.card', { hasText: 'staging' }).count(), 0, 'the deleted definition');
    console.log('ok: create and delete a definition');

    // The delete of a definition in use is refused
    await open('#/definitions/web', 'web');
    await page.getByRole('button', { name: 'Delete web' }).click();
    await dialog.getByRole('button', { name: 'Delete web' }).click();
    await dialog.getByText('in use by').waitFor();
    await dialog.getByText('web-01').waitFor();
    await dialog.getByRole('button', { name: 'Close' }).click();

    // A script: upload with a file, edit, delete; the refusal names the definition
    await open('#/new-script', 'Upload a script');
    await page.setInputFiles('#script-file', { name: 'upload.sh', mimeType: 'text/x-shellscript', buffer: Buffer.from('#!/bin/bash\necho hello\n') });
    await page.waitForFunction(() => document.querySelector('#script-body').value.includes('echo hello'));
    same(await page.inputValue('#sn'), 'upload.sh', 'the name from the file');
    await page.getByRole('button', { name: 'Upload the script' }).click();
    await page.locator('main h1', { hasText: 'upload.sh' }).waitFor();
    await page.locator('#nav a[data-page=scripts] .num', { hasText: '4' }).waitFor();
    await page.fill('#script-body', '#!/bin/bash\necho changed\n');
    await page.getByRole('button', { name: 'Save the script' }).click();
    await dialog.getByText('has other content').waitFor();
    await dialog.getByRole('button', { name: 'Replace the script' }).click();
    await page.locator('.note.is-ok', { hasText: 'Stage 2 gets it only at the next install' }).waitFor();
    await page.fill('#script-body', '#!/bin/bash\necho again\n');
    // Pause the second save's read so Delete cannot race it using the first save's success message.
    const scriptURL = BASE + 'api/scripts/upload.sh';
    const refreshing = page.waitForRequest(r => r.url() === scriptURL && r.method() === 'GET');
    let release;
    const gate = new Promise(resolve => { release = resolve; });
    await page.route(scriptURL, async route => {
      if (route.request().method() === 'GET') await gate;
      await route.continue();
    });
    await page.getByRole('button', { name: 'Save the script' }).click();
    await dialog.getByRole('button', { name: 'Replace the script' }).click();
    await refreshing;
    try {
      same(await page.locator('.note.is-ok').count(), 0, 'the first save message is gone');
      same(await page.getByRole('button', { name: 'Delete', exact: true }).isDisabled(), true, 'no delete during save');
      same(await page.getByRole('button', { name: 'Save the script' }).isDisabled(), true, 'no second save during save');
    } finally {
      release();
    }
    await page.locator('.note.is-ok', { hasText: 'written to scripts/upload.sh' }).waitFor();
    await page.unroute(scriptURL);
    await page.getByRole('button', { name: 'Delete', exact: true }).click();
    await dialog.getByRole('button', { name: 'Delete upload.sh' }).click();
    await page.locator('main h1', { hasText: 'Scripts' }).waitFor();
    await page.locator('#main tbody tr').first().waitFor();
    same(await page.locator('#main tbody tr', { hasText: 'upload.sh' }).count(), 0, 'the deleted script');

    await open('#/scripts/10-hostname.sh', '10-hostname.sh');
    await page.getByRole('button', { name: 'Delete', exact: true }).click();
    await dialog.getByRole('button', { name: 'Delete 10-hostname.sh' }).click();
    await dialog.getByText('is named by definitions/web/definition.env').waitFor();
    await dialog.getByRole('button', { name: 'Close' }).click();
    console.log('ok: scripts');

    // The machine that failed shows its report
    await open('#/machines/' + API1, 'api-01');
    await page.locator('#s-now .mono', { hasText: 'stays' }).first().waitFor();
    same(await page.locator('.note', { hasText: 'Reading again' }).count(), 0, 'a recovered stays machine does not auto watch');
    await page.locator('.said p', { hasText: 'stage 1 could not boot stage 2' }).waitFor();
    await page.locator('#machine pre.lines.raw', { hasText: 'staying in the memory OS' }).waitFor();
    same(await page.locator('.head .btn.bad').innerText(), 'Install', 'install warns on a failed machine');
    console.log('ok: a failed machine');

    // Mocked instance show for disk 2 participation vs attachment (no writes).
    const web1Api = '**/api/instances/' + WEB1;
    const routeWeb1Get = patch => page.route(web1Api, async route => {
      if (route.request().method() !== 'GET') {
        await route.continue();
        return;
      }
      const response = await route.fetch();
      const body = await response.json();
      patch(body);
      await route.fulfill({
        status: response.status(),
        contentType: 'application/json',
        body: JSON.stringify(body),
      });
    });
    const wfDisk2Opts = () => page.locator('#workflow-disk option[value="2"]').count();
    const disk2Settings = () => page.locator('#s-own-2').count();

    await routeWeb1Get(body => {
      body.DISK2_ATTACHED = true;
      body.DISK2_DEFINITION = null;
    });
    await open('#/machines/' + WEB1, 'web-01');
    await page.locator('#s-workflows').waitFor();
    same(await wfDisk2Opts(), 1, 'disk 2 attached, broken own file: workflow offers disk 2');
    same(await disk2Settings(), 1, 'disk 2 attached, broken own file: disk 2 settings');
    await page.unroute(web1Api);

    await routeWeb1Get(body => {
      body.DISK2_ATTACHED = false;
      body.DISK2_DEFINITION = 'web';
    });
    await page.reload();
    await page.locator('#s-workflows').waitFor();
    same(await wfDisk2Opts(), 0, 'disk 2 detached, definition kept: workflow hides disk 2');
    same(await disk2Settings(), 1, 'disk 2 detached, definition kept: disk 2 settings');
    await page.unroute(web1Api);
    console.log('ok: disk 2 UI states');

    // The API decides membership permissions even when a role is still visible.
    const missing = 'instances/' + WEB1 + '/assigned/demo/app/web is missing used/' + WEB1;
    const restricted = {
      HOLD: true, USED: false, ALLOWED_ACTIONS: ['hold', 'repair'], BOOT_TARGETS: [],
      ACTION_LIMIT: missing, ERRORS: [missing], DEFINITION_NAMES: [],
    };
    for (const patch of [restricted, {
      ...restricted, ROLE: '', ROLE_ID: '', MEMBERSHIP: 'unassigned', ERRORS: [],
      ACTION_LIMIT: 'membership "unassigned" requires a verified role assignment',
    }]) {
      await open('#/machines/' + WEB2, 'web-02');
      await routeWeb1Get(body => Object.assign(body, patch));
      await open('#/machines/' + WEB1, 'web-01');
      await page.locator('#machine .note', { hasText: patch.ACTION_LIMIT }).waitFor();
      same((await page.locator('#machine button[data-act]').allInnerTexts()).join(), 'Hold,Advice,Repair,Watch', 'recovery and inspection only');
      same(await page.locator('#s-values form, #s-workflows select').count(), 0, 'no settings or workflow choices');
      await page.getByRole('button', { name: 'Hold', exact: true }).click();
      await dialog.getByRole('button', { name: 'Cancel' }).click();
      await page.unroute(web1Api);
    }

    // web-02 names api on its only disk but still inherits the web template.
    await page.route('**/api/instances', async route => {
      const response = await route.fetch();
      const rows = await response.json();
      Object.assign(rows.find(m => m.INSTANCE_ID === WEB1), restricted);
      Object.assign(rows.find(m => m.INSTANCE_ID === WEB2), { DISK1_DEFINITION: 'api', DEFINITION_NAMES: ['api', 'web'] });
      Object.assign(rows.find(m => m.INSTANCE_ID === DB1), { ROLE: '', ROLE_ID: '', MEMBERSHIP: 'unassigned/demo', USED: false, DEFINITION_NAMES: [] });
      await route.fulfill({ response, json: rows });
    });
    await open('#/machines', 'Machines');
    await page.getByLabel('Select web-02', { exact: true }).check();
    await page.getByLabel('Select web-01', { exact: true }).check();
    same((await page.locator('.tools button[data-act]').allInnerTexts()).join(), 'Hold', 'mixed selection permits only hold');
    await page.locator('.tools', { hasText: missing }).waitFor();
    await page.getByRole('button', { name: 'Clear the selection' }).click();
    await page.selectOption('#def', 'web');
    const inherited = page.locator('#rows tr', { hasText: 'web-02' });
    same(await inherited.count(), 1, 'filter includes the inherited template');
    await inherited.locator('[data-l="Disks"]', { hasText: 'api' }).waitFor();
    await mapView.click();
    const references = map.locator('.map-machine', { hasText: 'web-02' }).locator('.paths a');
    same((await references.allTextContents()).join(), 'definitions/api/,definitions/web/', 'both definition references on the map');
    await page.selectOption('#def', '');
    const pool = map.locator('.branch.logical', { hasText: 'unassigned/demo' });
    await pool.locator('summary').click();
    await pool.getByText(`instances/${DB1}/unassigned/demo`, { exact: true }).waitFor();
    same(await pool.getByText(/used\/|teams\//).count(), 0, 'pool membership implies no claim or role prefix');
    await open('#/definitions/web', 'web');
    await page.locator('#s-machines tr', { hasText: 'web-02' }).waitFor();
    await page.unroute('**/api/instances');
    console.log('ok: membership permissions and inherited definitions');
  } catch (e) {
    problems.push(`the test stopped: ${e.stack}`);
    await page.screenshot({ path: '/shots/failure.png', fullPage: true }).catch(() => {});
  }
  await browser.close();
  if (problems.length) {
    console.error(problems.join('\n'));
    process.exit(1);
  }
  console.log('all steps passed, and the log of the browser has no error');
})();
