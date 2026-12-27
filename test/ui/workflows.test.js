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
const expected = /Failed to load resource: the server responded with a status of (409|412)/;

const same = (got, want, what) => {
  if (JSON.stringify(got) !== JSON.stringify(want)) throw new Error(`${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
};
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
  (await (await control(`launch?name=${encodeURIComponent(name)}&group=workflow${disk2 ? '&disk2=1' : ''}`, 'POST')).text());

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
    await wfWatchNote().locator('.note', { hasText: 'Workflow done.' }).waitFor({ timeout: SLOW });
  };
  const confirmOk = async () => {
    await dialog.locator('button[value=ok]').waitFor();
    await dialog.locator('button[value=ok]').click();
    try {
      await dialog.locator('button[value=ok]').waitFor({ timeout: 5000 });
      await dialog.locator('button[value=ok]').click();
    } catch { /* no second confirmation */ }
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
    same((await keys('instances/' + id + '/')).includes(`instances/${id}/hold`), true, 'repair writes hold');
    await runWorkflow('Resume');

    // Manual watch after resume should still report done on a settled machine.
    await calls();
    await workflows().getByRole('button', { name: 'Watch' }).click();
    await wfWatchNote().locator('.note', { hasText: 'Workflow done.' }).waitFor({ timeout: SLOW });

    same((await keys('instances/' + id + '/')).includes(`instances/${id}/hold`), false, 'final S3 has no hold');
    same((await keys('instances/' + id + '/')).includes(`instances/${id}/disk1/install`), false, 'final S3 has no disk1 install');
    same((await keys('instances/' + id + '/')).includes(`instances/${id}/disk2/install`), false, 'final S3 has no disk2 install');
    has(await file(`instances/${id}/status`), 'starts', 'final status says the OS started');

    const inst = await (await fetch(BASE + 'api/instances/' + id)).json();
    if (inst.SSM !== 'Online') throw new Error(`SSM: got ${JSON.stringify(inst.SSM)}, want Online`);
    if (!inst.SSM_LAST_PING) throw new Error('SSM_LAST_PING is missing after workflow watch');
    has(inst.CURRENT_BOOT, 'disk1', 'SSM read sees disk 1 running');

    same((await keys('instances/' + id + '/')).includes(`instances/${id}/boot/disk1`), true, 'final S3 boots disk 1');

    // Cancel sends nothing.
    await wfDisk().selectOption('2');
    await wfDef().selectOption('web');
    await workflows().getByRole('button', { name: 'Deploy' }).click();
    await dialog.locator('button[value=cancel]').click();
    same(await calls(), [], 'deploy cancel makes no call');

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
  } catch (e) {
    problems.push(`the test stopped: ${e.stack}`);
  }
  await browser.close();
  if (problems.length) {
    console.error(problems.join('\n'));
    process.exit(1);
  }
  console.log('workflow UI paths passed, and the log of the browser has no error');
})();