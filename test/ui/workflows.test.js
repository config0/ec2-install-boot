// Blue-green workflows in Chromium against `task ui-demo`: advice, setup both disks, deploy disk 2,
// rollback to disk 1, repair, resume, and workflow watch. Reads fake S3 and the instance API for SSM.
// Used by: task ui-test
'use strict';
const { chromium } = require('playwright');

const BASE = 'http://127.0.0.1:8484/';
const CONTROL = 'http://127.0.0.1:8486/control/';
const SLOW = 120000;
const ROCKY9S2 = 'docker.io/config0/ec2-boot-image-rocky:9-stage2';
const UBUNTU26S2 = 'docker.io/config0/ec2-boot-image-ubuntu:26.04-stage2';

const problems = [];
const expected = /Failed to load resource: the server responded with a status of (409|412|502)/;

const same = (got, want, what) => {
  if (JSON.stringify(got) !== JSON.stringify(want)) throw new Error(`${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
};
const fieldsEq = (raw, want) => {
  const got = JSON.parse(raw);
  const wk = Object.keys(want).sort();
  const gk = Object.keys(got).sort();
  if (JSON.stringify(gk) !== JSON.stringify(wk)) throw new Error(`JSON keys: got ${gk.join()}, want ${wk.join()}`);
  for (const k of wk) {
    if (got[k] !== want[k]) throw new Error(`${k}: got ${JSON.stringify(got[k])}, want ${JSON.stringify(want[k])}`);
  }
};
const rebootCalls = calls => calls.filter(c => c.startsWith('ec2:RebootInstances ') && !c.includes('(dry run)'));
const s3Mutations = calls => calls.filter(c => c.startsWith('s3:PutObject ') || c.startsWith('s3:DeleteObject '));
const has = (text, part, what) => {
  if (!text.includes(part)) throw new Error(`${what}: ${JSON.stringify(text)} has no ${JSON.stringify(part)}`);
};

const control = async (path, method = 'GET') => {
  const r = await fetch(CONTROL + path, { method });
  if (!r.ok) throw new Error(`${path}: ${r.status}`);
  return r;
};
const keys = async prefix => (await control('keys?prefix=' + encodeURIComponent(prefix))).json();
const file = async key => (await control('file?key=' + encodeURIComponent(key))).text();
const calls = async () => (await (await control('calls')).json()).filter(c => !c.includes('(dry run)'));
const launch = async (name, disk2 = false) =>
  (await (await control(`launch?name=${encodeURIComponent(name)}${disk2 ? '&disk2=1' : ''}`, 'POST')).text());

const diskImages = async id => {
  const st = await file(`instances/${id}/status`);
  const out = { disk1: '', disk2: '' };
  for (const line of st.split('\n')) {
    if (line.startsWith('DISK1=')) out.disk1 = line.slice(6);
    if (line.startsWith('DISK2=')) out.disk2 = line.slice(6);
  }
  return out;
};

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
  page.on('console', m => {
    if ((m.type() === 'error' || m.type() === 'warning') && !expected.test(m.text())) problems.push(`console ${m.type()}: ${m.text()}`);
  });
  page.on('pageerror', e => problems.push(`page error: ${e.message}`));
  page.on('requestfailed', r => r.failure()?.errorText !== 'net::ERR_ABORTED' && problems.push(`request failed: ${r.url()} ${r.failure()?.errorText}`));

  const dialog = page.locator('#dlg');
  const workflows = () => page.locator('#s-workflows');
  const wfDisk = () => page.locator('#workflow-disk');
  const wfDef = () => page.locator('#workflow-definition');
  const wfBoot = () => page.locator('#workflow-boot');
  const wfWatchNote = () => page.locator('#workflow-watch-note');
  const machinePill = text => page.locator('#machine .title .pill').filter({ hasText: text });

  const open = async (hash, heading) => {
    await page.goto(BASE + hash);
    await page.locator('main h1', { hasText: heading }).first().waitFor();
  };
  const settled = async label => {
    await machinePill(label).waitFor({ timeout: SLOW });
    await page.locator('.note', { hasText: 'Reading again' }).waitFor({ state: 'detached', timeout: SLOW });
  };
  const workflowDone = async () => {
    await wfWatchNote().locator('.note', { hasText: 'Watch goal matched.' }).waitFor({ timeout: SLOW });
  };
  const confirmOk = async () => {
    await dialog.locator('button[value=ok]').waitFor();
    await dialog.locator('button[value=ok]').click();
    try {
      await dialog.locator('button[value=ok]').waitFor({ timeout: 5000 });
      await dialog.locator('button[value=ok]').click();
    } catch { /* no second confirmation */ }
  };
  const confirmOnce = async () => {
    await dialog.locator('button[value=ok]').waitFor();
    await dialog.locator('button[value=ok]').click();
  };
  const pillAfter = { Setup: 'OS 1', Deploy: 'OS 2', 'Boot now': 'OS 1', Repair: 'Holding', Resume: 'OS 1' };
  const runWorkflow = async (name, { disk, definition, boot } = {}) => {
    await workflows().scrollIntoViewIfNeeded();
    if (disk !== undefined) await wfDisk().selectOption(String(disk));
    if (definition !== undefined) await wfDef().selectOption(definition);
    if (boot !== undefined) await wfBoot().selectOption(boot);
    await workflows().getByRole('button', { name, exact: true }).click();
    await confirmOk();
    await workflowDone();
    await settled(pillAfter[name]);
  };

  try {
    await calls();
    const id = await launch('wf-two-disk', true);
    const title = 'wf-two-disk';
    await open('#/machines/' + id, title);

    // Advice is read-only.
    const keysBefore = await keys('instances/' + id + '/');
    await calls();
    await workflows().getByRole('button', { name: 'Advice' }).click();
    await page.locator('#workflow-out pre').waitFor({ timeout: 15000 });
    has(await page.locator('#workflow-out').innerText(), 'workflow', 'advice names workflow');
    same(await keys('instances/' + id + '/'), keysBefore, 'advice leaves S3');
    same(await calls(), [], 'advice makes no write');

    // Setup both attached OS disks with definition web, then boot disk 1.
    same(await wfDef().isVisible(), false, 'workflow fields are folded until requested');
    await workflows().locator('#s-deploy summary').click();
    await wfDef().selectOption('web');
    await runWorkflow('Setup');

    const afterSetup = await diskImages(id);
    has(afterSetup.disk1, ROCKY9S2, 'setup installed disk 1');
    has(afterSetup.disk2, ROCKY9S2, 'setup installed disk 2');
    same(await file(`instances/${id}/disk1/definition.env`), 'DEFINITION=web\n', 'setup disk 1 definition');
    same(await file(`instances/${id}/disk2/definition.env`), 'DEFINITION=web\n', 'setup disk 2 definition');
    same(await page.locator('#own-2-DEFINITION option').first().textContent(), 'no change (now web)', 'setup refreshes disk 2 definition menu');

    const disk1AfterSetup = afterSetup.disk1;

    // Deploy disk 2 with definition api. Disk 1 image must stay.
    await runWorkflow('Deploy', { disk: '2', definition: 'api' });
    const afterDeploy = await diskImages(id);
    same(afterDeploy.disk1, disk1AfterSetup, 'deploy disk 2 leaves disk 1 image');
    has(afterDeploy.disk2, UBUNTU26S2, 'deploy disk 2 installs api');
    same(await file(`instances/${id}/disk2/definition.env`), 'DEFINITION=api\n', 'deploy sets disk 2 definition only');
    same(await page.locator('#own-2-DEFINITION option').first().textContent(), 'no change (now api)', 'deploy refreshes disk 2 definition menu');

    // Boot now disk 1: rollback without reinstalling disk 2 image on disk 1.
    await runWorkflow('Boot now', { disk: '1' });
    same((await diskImages(id)).disk2, UBUNTU26S2, 'rollback keeps disk 2 image');

    // Repair to the memory OS, then resume the request in S3.
    await runWorkflow('Repair');
    const holdingSnap = await (await fetch(BASE + 'api/instances/' + id)).json();
    same((await keys('instances/' + id + '/')).includes(`instances/${id}/hold`), true, 'repair writes hold');
    await runWorkflow('Resume');

    // Manual watch after resume should still report done on a settled machine.
    await calls();
    const manual = page.waitForResponse(r => r.url().endsWith('/watch'));
    await workflows().getByRole('button', { name: 'Watch' }).click();
    same((await (await manual).json()).code, 0, 'manual watch matched');
    await workflowDone();

    same((await keys('instances/' + id + '/')).includes(`instances/${id}/hold`), false, 'final S3 has no hold');
    same((await keys('instances/' + id + '/')).includes(`instances/${id}/disk1/install`), false, 'final S3 has no disk1 install');
    same((await keys('instances/' + id + '/')).includes(`instances/${id}/disk2/install`), false, 'final S3 has no disk2 install');
    has(await file(`instances/${id}/status`), 'starts', 'stage 1 reported the boot attempt');

    const inst = await (await fetch(BASE + 'api/instances/' + id)).json();
    if (inst.SSM !== 'Online') throw new Error(`SSM: got ${JSON.stringify(inst.SSM)}, want Online`);
    if (!inst.SSM_LAST_PING) throw new Error('SSM_LAST_PING is missing after workflow watch');
    has(inst.CURRENT_BOOT, 'disk1', 'stage 1 tried disk 1');

    same((await keys('instances/' + id + '/')).includes(`instances/${id}/boot/disk1`), true, 'final S3 boots disk 1');

    // Cancel sends nothing.
    await wfDisk().selectOption('2');
    await wfDef().selectOption('web');
    await workflows().getByRole('button', { name: 'Deploy' }).click();
    await dialog.locator('button[value=cancel]').click();
    same(await calls(), [], 'deploy cancel makes no call');

    // Go can write the install request before EC2 refuses the reboot.
    const instPath = '**/api/instances/' + id;
    const deployPath = '**/api/workflows/' + id + '/deploy';
    const refusedReboot = 'The request is already in S3, but EC2 did not confirm the reboot.';
    const queued = { ...inst, REQUESTED_BOOT: 'disk0', DISK2_INSTALL: true, NEXTBOOT: 'disk2', SYNC: 'needs a reboot' };
    let attempts = 0;
    await page.route(deployPath, route => {
      attempts++;
      return route.fulfill({ status: 502, json: { error: refusedReboot, output: 'Deploy disk 2' } });
    });
    await page.route(instPath, route => route.fulfill({ json: queued }), { times: 1 });
    await page.locator('#wf-deploy').click();
    await confirmOnce();
    await dialog.getByText(refusedReboot).waitFor();
    await dialog.getByRole('button', { name: 'Close' }).click();
    await page.locator('#wf-deploy:enabled').waitFor();
    same(await wfWatchNote().innerText(), '', 'failed deploy retires disk 1 success');
    same(await page.locator('#s-next', { hasText: 'Wipe requested' }).getByText('Disk 2', { exact: true }).isVisible(), true, 'failed deploy shows the queued wipe');
    has(await page.locator('#workflow-out').innerText(), refusedReboot, 'reading the request keeps the error');
    same(attempts, 1, 'failed deploy is not replayed');
    await page.unroute(deployPath);
    await page.locator('#refresh').click();
    await settled('OS 1');

    // While workflow watch polls code 3, Repair then cancel must not stop the watch.
    const watchPath = '**/api/workflows/' + id + '/watch';
    let mockCode3 = true;
    const onWatchCode3 = async route => {
      if (mockCode3) {
        await route.fulfill({ json: { code: 3, output: 'the memory OS runs\n' } });
        return;
      }
      await route.continue();
    };
    await page.route(watchPath, onWatchCode3);
    let repairPosts = 0;
    const countRepair = r => {
      if (r.method() === 'POST' && r.url().includes('/api/workflows/' + id + '/repair')) repairPosts++;
    };
    page.on('request', countRepair);
    const pendingRepair = { ...inst, HOLD: true, REQUESTED_BOOT: 'disk0', SYNC: 'needs a reboot' };
    await page.route(instPath, route => route.fulfill({ json: pendingRepair }), { times: 2 });
    await workflows().getByRole('button', { name: 'Repair', exact: true }).click();
    await confirmOk();
    await wfWatchNote().locator('.note', { hasText: 'Not finished yet' }).waitFor({ timeout: 15000 });
    const checkPending = async () => {
      same(await page.locator('#machine .boot').getByText('Last 1').isVisible(), true, 'previous boot remains historical');
      same(await machinePill('Workflow in progress').isVisible(), true, 'workflow header waits for completion');
      same(await page.locator('#s-now .pill').count(), 0, 'old report is historical while watch is pending');
      same(await wfDisk().inputValue(), '2', 'workflow keeps chosen disk');
      same(await wfDef().inputValue(), 'web', 'workflow keeps chosen definition');
      same(await page.getByText('the memory OS runs', { exact: true }).count(), 1, 'watch output appears once');
    };
    await checkPending();
    await page.locator('#machine .rail button').nth(1).click();
    await page.fill('#own-1-KERNEL_OPTIONS', 'quiet');
    await page.route('**/api/instances', route => {
      pendingRepair.DISK1_KERNEL_OPTIONS = route.request().postDataJSON().keys.KERNEL_OPTIONS;
      pendingRepair.DISK1_KERNEL_OPTIONS_FROM = `instances/${id}/disk1/definition.env`;
      return route.fulfill({ json: { output: 'Saved' } });
    }, { times: 1 });
    await page.getByRole('button', { name: 'Save disk 1 settings' }).click();
    await page.locator('#s-values tr', { hasText: 'KERNEL_OPTIONS' }).first().getByText('quiet').waitFor();
    await checkPending();
    const readAt = await page.locator('#read-age time').getAttribute('datetime');
    await workflows().locator('#s-deploy > summary').click();
    same(await wfDisk().isVisible(), false, 'workflow form folds during watch');
    await workflows().getByRole('button', { name: 'Repair', exact: true }).click();
    await dialog.locator('button[value=cancel]').click();
    same(repairPosts, 1, 'repair cancel sends no second workflow');
    await page.route('**/api/workflows/' + id + '/resume', route =>
      route.fulfill({ status: 409, json: { error: 'Confirm the pending install', need_yes: true } }), { times: 1 });
    await page.locator('#wf-resume').click();
    await confirmOnce();
    await dialog.getByText('Confirm the pending install').waitFor();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await page.waitForResponse(r => r.request().method() === 'GET' && r.url().includes('/watch'));
    await wfWatchNote().locator('.note', { hasText: 'Not finished yet' }).waitFor({ timeout: 15000 });
    same(await page.locator('#read-age time').getAttribute('datetime'), readAt, 'pending watch does not refresh the machine snapshot');
    // A refusal before writing must leave the previous workflow under observation.
    await page.route('**/api/workflows/' + id + '/resume', route =>
      route.fulfill({ status: 409, json: { error: 'Resume refused' } }), { times: 1 });
    await page.locator('#wf-resume').click();
    await confirmOnce();
    await dialog.getByText('Resume refused').waitFor();
    await dialog.getByRole('button', { name: 'Close' }).click();
    await page.locator('#wf-resume:enabled').waitFor();
    same(await page.locator('#wf-watch').isDisabled(), true, 'automatic watch continues after refusal');
    // A single install can write S3 even while a different workflow is being watched.
    await page.route('**/api/instances/install', route =>
      route.fulfill({ status: 502, json: { error: refusedReboot, output: 'Install disk 2' } }), { times: 1 });
    await page.route(instPath, route => route.fulfill({ json: queued }), { times: 1 });
    await page.locator('#machine-install').click();
    await page.selectOption('#action-disk', '2');
    await confirmOnce();
    await dialog.getByText(refusedReboot).waitFor();
    await dialog.getByRole('button', { name: 'Close' }).click();
    await page.locator('#s-next', { hasText: 'Wipe requested' }).getByText('Disk 2', { exact: true }).waitFor();
    same(await page.locator('#wf-watch').isDisabled(), true, 'reading the queued install preserves the watch');

    // A completed watch can mean hold won while an install remains pending.
    await page.route(instPath, route => route.fulfill({ json: { ...holdingSnap, DISK2_INSTALL: true } }));
    mockCode3 = false;
    page.off('request', countRepair);
    await page.unroute(watchPath, onWatchCode3);
    await wfWatchNote().locator('.note.is-warn', { hasText: 'reported a hold. An install is still pending' }).waitFor();
    same((await wfWatchNote().innerText()).includes('Watch goal matched.'), false, 'hold is not deployment success');
    await page.locator('#s-next', { hasText: 'Hold blocks the wipe' }).getByText('Disk 2').waitFor();
    for (const name of ['Clear hold', 'Resume']) {
      await page.getByRole('button', { name, exact: true }).click();
      await dialog.getByText(/wipes disk 2/).waitFor();
      await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
    }
    await workflows().locator('#s-deploy > summary').click();
    same(await wfDisk().inputValue(), '2', 'terminal read retains the folded disk choice');
    await page.unroute(instPath);
    await settled('Holding');

    // A late instance read from the first workflow must not beat a newer workflow watch.
    await runWorkflow('Resume');
    const staleSnap = await (await fetch(BASE + 'api/instances/' + id)).json();
    same(!!staleSnap.HOLD, false, 'stale snapshot is not holding');
    has(staleSnap.CURRENT_BOOT || '', 'disk1', 'stale snapshot is OS 1');
    let holdStaleGet = false;
    let releaseStale;
    const staleGate = new Promise(r => { releaseStale = r; });
    let staleRequest;
    let resolveStaleArrived;
    const staleGetArrived = new Promise(r => { resolveStaleArrived = r; });
    let serveHolding = false;
    await page.route(instPath, async route => {
      if (route.request().method() !== 'GET') return route.continue();
      if (holdStaleGet) {
        holdStaleGet = false;
        staleRequest = route.request();
        resolveStaleArrived();
        await staleGate;
        await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(staleSnap) });
        return;
      }
      if (serveHolding) {
        await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(holdingSnap) });
        return;
      }
      await route.continue();
    });
    let watchPoll = 0;
    let firstWatchFinished = false;
    let secondWatchPolls = false;
    const onWatchRace = async route => {
      if (!firstWatchFinished) {
        watchPoll++;
        if (watchPoll < 2) {
          await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ code: 3, output: 'first pending\n' }) });
          return;
        }
        firstWatchFinished = true;
        holdStaleGet = true;
        await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ code: 0, output: 'first done\n' }) });
        return;
      }
      if (secondWatchPolls) {
        await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ code: 3, output: 'second pending\n' }) });
        return;
      }
      await route.continue();
    };
    await page.route(watchPath, onWatchRace);
    await workflows().getByRole('button', { name: 'Repair', exact: true }).click();
    await confirmOnce();
    await wfWatchNote().locator('.note', { hasText: 'Not finished yet' }).waitFor({ timeout: 15000 });
    await staleGetArrived;
    const staleDone = page.waitForResponse(r => r.request() === staleRequest);
    secondWatchPolls = true;
    serveHolding = true;
    const repair2 = page.waitForResponse(r => r.request().method() === 'POST' && r.url().includes('/api/workflows/' + id + '/repair') && r.ok());
    await workflows().getByRole('button', { name: 'Repair', exact: true }).click();
    await confirmOnce();
    await repair2;
    await wfWatchNote().locator('.note', { hasText: 'second pending' }).waitFor({ timeout: 15000 });
    releaseStale();
    const staleResp = await staleDone;
    await staleResp.finished();
    await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
    has(await wfWatchNote().innerText(), 'second pending', 'stale refresh keeps second watch visible');
    same((await wfWatchNote().innerText()).includes('Watch goal matched.'), false, 'stale refresh does not paint old workflow success');
    await machinePill('Workflow in progress').waitFor({ timeout: 15000 });
    same(await page.locator('#machine .boot').getByText('Last 0 · Memory OS').isVisible(), true, 'second watch keeps the newer memory OS report');
    same(!!(await (await fetch(BASE + 'api/instances/' + id)).json()).HOLD, true, 'second repair still owns the machine');
    await page.unroute(instPath);
    await page.unroute(watchPath, onWatchRace);
    await runWorkflow('Resume');

    // Mocked workflow watch code 2 (could not read).
    await page.route('**/api/workflows/' + id + '/watch', route =>
      route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ code: 2, output: 's3:ListBucket AccessDenied\n' }) }));
    await workflows().getByRole('button', { name: 'Watch' }).click();
    await wfWatchNote().locator('.note.is-warn', { hasText: 'Could not read the machine for workflow watch.' }).waitFor({ timeout: 15000 });
    await page.unroute('**/api/workflows/' + id + '/watch');

    // Mocked workflow watch code 1 (failed), distinct from code 2.
    await page.route('**/api/workflows/' + id + '/watch', route =>
      route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ code: 1, output: 'the memory OS stayed\n' }) }));
    await workflows().getByRole('button', { name: 'Watch' }).click();
    await wfWatchNote().locator('.note.is-bad', { hasText: 'Workflow failed.' }).waitFor({ timeout: 15000 });
    await page.unroute('**/api/workflows/' + id + '/watch');

    // Deploy disk 1 while OS 1 runs needs yes. Cancel the second dialog, then accept.
    await settled('OS 1');
    await wfDisk().selectOption('1');
    await wfDef().selectOption('web');
    await wfBoot().selectOption('1');
    const wantDeploy = { disk: '1', definition: 'web', boot: '1' };
    const deployAPI = '/api/workflows/' + id + '/deploy';
    const deployResponse = (wantYes, ok, confirmation) => page.waitForResponse(r => {
      const req = r.request();
      if (req.method() !== 'POST' || !req.url().includes(deployAPI)) return false;
      const expected = { ...wantDeploy, yes: wantYes };
      if (confirmation) expected.confirmation = confirmation;
      fieldsEq(req.postData(), expected);
      return ok ? r.ok() : r.status() === 409;
    });
    let deployPosts = 0;
    const countDeploy = r => {
      if (r.method() === 'POST' && r.url().includes(deployAPI)) deployPosts++;
    };
    page.on('request', countDeploy);
    const keysBeforeDeploy = (await keys('instances/' + id + '/')).slice().sort();
    await calls();
    await workflows().getByRole('button', { name: 'Deploy', exact: true }).click();
    await dialog.locator('button[value=ok]').waitFor();
    const needYes = deployResponse(false, false);
    await dialog.locator('button[value=ok]').click();
    const refused = await needYes;
    same((await refused.json()).need_yes, true, 'deploy disk 1 running need_yes');
    const needYesSide = await calls();
    same([...rebootCalls(needYesSide), ...s3Mutations(needYesSide)], [], 'need_yes wrote and rebooted nothing');
    same((await keys('instances/' + id + '/')).slice().sort(), keysBeforeDeploy, 'need_yes left S3');
    await dialog.locator('button[value=ok]').waitFor();
    await dialog.locator('button[value=cancel]').click();
    same(deployPosts, 1, 'cancel need_yes sends no retry');

    deployPosts = 0;
    await calls();
    await workflows().getByRole('button', { name: 'Deploy', exact: true }).click();
    await dialog.locator('button[value=ok]').waitFor();
    const needYes2 = deployResponse(false, false);
    await dialog.locator('button[value=ok]').click();
    const refused2 = await needYes2;
    const preview = await refused2.json();
    same(preview.need_yes, true, 'deploy disk 1 need_yes on retry');
    await dialog.locator('button[value=ok]').waitFor();
    const accepted = deployResponse(true, true, preview.confirmation);
    await dialog.locator('button[value=ok]').click();
    await accepted;
    same(rebootCalls(await calls()), [`ec2:RebootInstances ${id}`], 'deploy disk 1 yes one reboot');
    page.off('request', countDeploy);

    await workflowDone();
    await settled('OS 1');
    has((await (await fetch(BASE + 'api/instances/' + id)).json()).CURRENT_BOOT || '', 'disk1', 'deploy disk 1 ends on OS 1');

    // Go reports an unreadable watch as HTTP 200 with exit code 2.
    let failPoll;
    const poll = new Promise(resolve => { failPoll = resolve; });
    await page.route(watchPath, failPoll, { times: 1 });
    await page.locator('#wf-repair').click();
    await confirmOnce();
    const pending = await poll;
    await page.locator('#machine-install').click();
    await dialog.locator('#action-disk').waitFor();
    await pending.fulfill({ json: { code: 2, output: 'SSM read failed' } });
    await page.locator('main .note', { hasText: 'SSM read failed' }).waitFor();
    same(await dialog.isVisible(), false, 'failed workflow poll expires the install confirmation');
    same(await page.locator('#machine-install').isDisabled(), true, 'failed workflow poll locks changes');
    await page.getByRole('button', { name: 'Read it again' }).click();
    await page.locator('#machine-install:enabled').waitFor();

    // Navigation must neither hide a failed reboot nor offer to confirm on the wrong page.
    for (const [button, path, status, json] of [
      ['#wf-repair', 'workflows/' + id + '/repair', 502, { error: refusedReboot }],
      ['#machine-install', 'instances/install', 409, { error: 'Confirm install', need_yes: true }],
    ]) {
      let release;
      const post = new Promise(resolve => { release = resolve; });
      await page.route('**/api/' + path, release, { times: 1 });
      await page.locator(button).click();
      await confirmOnce();
      const request = await post;
      await open('#/scripts', 'Scripts');
      await request.fulfill({ status, json });
      await dialog.getByText(json.error).waitFor();
      await dialog.getByText(id, { exact: true }).waitFor();
      same(await dialog.locator('button[value=ok]').count(), 0, 'late reply offers no retry');
      if (json.need_yes) await dialog.getByText(/No changes were made/).waitFor();
      await dialog.getByRole('button', { name: 'Close' }).click();
      await open('#/machines/' + id, title);
    }
  } catch (e) {
    problems.push(`the test stopped: ${e.stack}`);
    await page.screenshot({ path: '/shots/workflow-failure.png', fullPage: true }).catch(() => {});
  }
  await browser.close();
  if (problems.length) {
    console.error(problems.join('\n'));
    process.exit(1);
  }
  console.log('workflow UI paths passed, and the log of the browser has no error');
})();
