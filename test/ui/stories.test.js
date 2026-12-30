// The user stories of docs/user-stories.md, in Chromium against `task ui-demo`. The operator only clicks and types. After each step the test reads the
// files in the fake S3 and the calls that reached the fake EC2 and S3, through the control of the demo. What the fake cannot show (a real boot, disk 1,
// the SSM shell, a script that runs) is not tested here. Used by: task ui-test
'use strict';
const { chromium } = require('playwright');

const BASE = 'http://127.0.0.1:8484/';
const CONTROL = 'http://127.0.0.1:8486/control/';
const SLOW = 90000;
const COMMIT = '5f0c1b8e7a3d49a6b2c1e8f04d7a9b3c6e1f2a85';
const ROCKY = 'docker.io/config0/ec2-boot-image-rocky';
const UBUNTU = 'docker.io/config0/ec2-boot-image-ubuntu';

const problems = [];
// The refusals of the API are answers with status 409 and 412. The browser logs them as errors, and the test asks for them.
const expected = /Failed to load resource: the server responded with a status of (409|412)/;
let instances400ConsoleRemaining = 0;
const instancesPut400Console = m => {
  if (m.type() !== 'error') return false;
  if (!/Failed to load resource: the server responded with a status of 400/.test(m.text())) return false;
  const url = m.location()?.url ?? '';
  return !url || url.includes('/api/instances');
};

const same = (got, want, what) => {
  if (JSON.stringify(got) !== JSON.stringify(want)) throw new Error(`${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
};
const has = (text, part, what) => {
  if (!text.includes(part)) throw new Error(`${what}: ${JSON.stringify(text)} has no ${JSON.stringify(part)}`);
};

// The control of the demo: the objects of the bucket, and the calls that changed something since the last read.
const control = async (path, method = 'GET') => {
  const r = await fetch(CONTROL + path, { method });
  if (!r.ok) throw new Error(`${path}: ${r.status}`);
  return r;
};
const keys = async prefix => (await control('keys?prefix=' + encodeURIComponent(prefix))).json();
const file = async key => (await control('file?key=' + encodeURIComponent(key))).text();
const calls = async () => (await (await control('calls')).json()).filter(c => !c.includes('(dry run)'));
const launch = async (name, disk2 = false) => {
  let q = `launch?name=${encodeURIComponent(name)}`;
  if (disk2) q += '&disk2=1';
  return (await (await control(q, 'POST')).text());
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
    if (instancesPut400Console(m)) {
      if (instances400ConsoleRemaining > 0) {
        instances400ConsoleRemaining--;
        return;
      }
      problems.push(`console ${m.type()}: ${m.text()}`);
      return;
    }
    if ((m.type() === 'error' || m.type() === 'warning') && !expected.test(m.text())) problems.push(`console ${m.type()}: ${m.text()}`);
  });
  page.on('pageerror', e => problems.push(`page error: ${e.message}`));
  // A reload aborts the reads of the page that it leaves.
  page.on('requestfailed', r => r.failure()?.errorText !== 'net::ERR_ABORTED' && problems.push(`request failed: ${r.url()} ${r.failure()?.errorText}`));

  const dialog = page.locator('#dlg');
  const open = async (hash, heading) => {
    await page.goto(BASE + hash);
    await page.locator('main h1', { hasText: heading }).first().waitFor();
  };
  const machinePill = text => page.locator('#machine .title .pill').filter({ hasText: text });
  const statusLog = () => page.locator('#machine pre.lines.raw');
  const disk1Image = async id => (await file(`instances/${id}/status`)).match(/^DISK1=(.*)$/m)?.[1] ?? '';
  // The page of a machine that is moving reads again by itself, until it has settled.
  const settled = async state => {
    await machinePill(state).waitFor({ timeout: SLOW });
    await page.locator('.note', { hasText: 'Reading again' }).waitFor({ state: 'detached', timeout: SLOW });
  };
  // A machine that was rebooted elsewhere may not update until the page is read again.
  const untilOS1 = async (id, name) => {
    await open('#/machines/' + id, name);
    for (let i = 0; i < 30; i++) {
      await page.reload();
      await page.locator('main h1', { hasText: name }).first().waitFor();
      if (await machinePill('OS 1').waitFor({ timeout: 3000 }).then(() => true, () => false)) return;
    }
    throw new Error(`${name} did not reach OS 1: ${await keys('instances/' + id + '/')} ${await file('instances/' + id + '/status')} ${await calls()}`);
  };
  const installDisk1Boot1 = async () => {
    await dialog.locator('#action-disk').selectOption('1');
    await dialog.locator('#action-boot').selectOption('1');
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install, then boot disk 1 and reboot' }).click();
  };
  const confirmInstallNoNextboot = async okName => {
    await dialog.getByText('no next boot disk is set').waitFor();
    await dialog.getByRole('button', { name: okName, exact: true }).click();
  };
  const queueDisk2Install = async () => {
    await dialog.locator('#action-disk').selectOption('2');
    await dialog.locator('#action-boot').selectOption('');
    await dialog.locator('input[type=checkbox]').uncheck();
    await dialog.getByRole('button', { name: 'Wipe disk 2 and install', exact: true }).click();
    await confirmInstallNoNextboot('Wipe disk 2 and install');
  };
  const bootDisk1 = async () => {
    await dialog.locator('#action-disk').selectOption('1');
    await dialog.getByRole('button', { name: 'Boot disk 1 and reboot' }).click();
  };
  const confirmWipeRunning = async () => {
    await dialog.getByRole('button', { name: 'Wipe disk 1 and install, then boot disk 1 and reboot' }).click();
  };
  const button = (name, exact = true) => page.getByRole('button', { name, exact });
  const done = what => console.log('ok:', what);

  try {
    await calls();

    // Story 1: a new machine starts in the memory OS.
    const m1 = await launch('story-01', true);
    const m3 = await launch('story-03');
    const m4 = await launch('story-04');
    await open('#/machines', 'Machines');
    const row = name => page.locator('#rows tr', { hasText: name });
    await row('story-01').waitFor();
    has(await row('story-01').innerText(), 'Memory OS stayed', 'story 1: the state of the new machine');
    same(await keys('instances/' + m1 + '/'), [`instances/${m1}/assigned/demo/app/default`, `instances/${m1}/boot/disk0`, `instances/${m1}/status`], 'story 1: the files of the new machine');
    has(await file(`instances/${m1}/status`), 'disk 0 has no stage 1', 'story 1: the status');
    same(await calls(), [], 'story 1: the list changed nothing');
    done('story 1: a new machine is in the list, in the memory OS');

    // Story 2: upload a stage 2 script, make a definition with a pair of commit tags and the script, give it to the machine.
    await open('#/new-script', 'Upload a script');
    await page.setInputFiles('#script-file', { name: 'story-hello.sh', mimeType: 'text/x-shellscript', buffer: Buffer.from('#!/bin/bash\necho hello > /etc/story\n') });
    await page.waitForFunction(() => document.querySelector('#script-body').value.includes('echo hello'));
    await page.getByRole('button', { name: 'Upload the script' }).click();
    await page.locator('main h1', { hasText: 'story-hello.sh' }).waitFor();
    same(await file('scripts/story-hello.sh'), '#!/bin/bash\necho hello > /etc/story\n', 'story 2: the script in S3');
    same(await calls(), ['s3:PutObject scripts/story-hello.sh'], 'story 2: the calls of the upload');
    await open('#/new-definition', 'New definition');
    await page.fill('#dn', 'rocky10');
    await page.fill('#f-STAGE1_IMAGE', `${ROCKY}:${COMMIT}-10-stage1`);
    await page.fill('#f-STAGE2_IMAGE', `${ROCKY}:${COMMIT}-10-stage2`);
    await page.getByRole('group', { name: 'Stage 2 scripts' }).locator('input[value="story-hello.sh"]').check();
    await page.getByRole('button', { name: 'Create the definition' }).click();
    await page.locator('main h1', { hasText: 'rocky10' }).waitFor();
    const written = await file('definitions/rocky10/definition.env');
    has(written, `STAGE1_IMAGE=${ROCKY}:${COMMIT}-10-stage1`, 'story 2: the definition');
    has(written, `STAGE2_IMAGE=${ROCKY}:${COMMIT}-10-stage2`, 'story 2: the definition');
    has(written, 'STAGE2_SCRIPTS=story-hello.sh', 'story 2: the definition');
    same(await calls(), ['s3:PutObject definitions/rocky10/definition.env'], 'story 2: the calls of the definition');
    const storyName = { [m1]: 'story-01', [m3]: 'story-03', [m4]: 'story-04' };
    for (const id of [m1, m3, m4]) {
      await open('#/machines/' + id, storyName[id]);
      await page.locator('#machine .rail button').nth(1).click();
      await page.locator('#own-1-DEFINITION option[value="rocky10"]').waitFor({ state: 'attached' });
      await page.locator('#own-1-DEFINITION').selectOption('rocky10');
      await page.getByRole('button', { name: 'Save disk 1 settings' }).click();
      await dialog.getByText(id).waitFor();
      await dialog.getByText(ROCKY + ':' + COMMIT + '-10-stage2', { exact: true }).waitFor();
      await dialog.getByText('Confirm disk change').click();
      await page.locator('#s-values tr', { hasText: 'STAGE2_SCRIPTS' }).filter({ hasText: 'story-hello.sh' }).waitFor();
      same(await file(`instances/${id}/disk1/definition.env`), 'DEFINITION=rocky10\n', 'story 2: the definition of the machine');
    }
    same(await calls(), [m1, m3, m4].map(id => `s3:PutObject instances/${id}/disk1/definition.env`), 'story 2: the calls of the three machines');
    done('story 2: script, definition and the machines that use it');

    // Story 3: install disk 1 and boot it. Cancel changes nothing.
    await open('#/machines/' + m1, 'story-01');
    await button('Install').click();
    has(await dialog.innerText(), 'story-01', 'story 3: the question names the machine');
    has(await dialog.innerText(), m1, 'story 3: the question has the id');
    has(await dialog.innerText(), 'What is on disk 1 is lost', 'story 3: the question says what is lost');
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    same(await calls(), [], 'story 3: cancel makes no call');
    same(
      await keys('instances/' + m1 + '/'),
      [`instances/${m1}/assigned/demo/app/default`, `instances/${m1}/boot/disk0`, `instances/${m1}/disk1/definition.env`, `instances/${m1}/status`],
      'story 3: cancel changes no file',
    );
    await button('Install').click();
    await installDisk1Boot1();
    await page.locator('.note', { hasText: 'Reading again' }).waitFor();
    same(
      await calls(),
      [
        `s3:PutObject instances/${m1}/boot/disk0`,
        `s3:PutObject instances/${m1}/disk1/nextboot`,
        `s3:PutObject instances/${m1}/disk1/install`,
        `ec2:RebootInstances ${m1}`,
      ],
      'story 3: the calls of the install',
    );
    await settled('OS 1');
    same(
      await keys('instances/' + m1 + '/'),
      [`instances/${m1}/assigned/demo/app/default`, `instances/${m1}/boot/disk1`, `instances/${m1}/disk1/definition.env`, `instances/${m1}/status`],
      'story 3: the memory OS cleared the install markers',
    );
    await page.locator('#s-stage1[open] #s-log summary').click();
    await statusLog().waitFor();
    has(await statusLog().innerText(), `installed ${ROCKY}:${COMMIT}-10-stage2`, 'story 3: the status log names the image');
    has(await file(`instances/${m1}/status`), `installed ${ROCKY}:${COMMIT}-10-stage2`, 'story 3: the status file');
    done('story 3: install disk 1 and boot it, with cancel first');

    // Story 4: hold with a reboot. The machine stays in the memory OS. Clear hold boots OS 1 again.
    await button('Hold').click();
    await dialog.getByRole('button', { name: 'Hold', exact: true }).click();
    await page.locator('.note', { hasText: 'Reading again' }).waitFor();
    same(await calls(), [`s3:PutObject instances/${m1}/hold`, `ec2:RebootInstances ${m1}`], 'story 4: the calls of the hold');
    await settled('Holding');
    has(
      await file(`instances/${m1}/status`),
      'hold is in S3: staying in the memory OS. No disk is touched',
      'story 4: the status',
    );
    await machinePill('Holding').waitFor();
    await page.locator('#s-stage0[open] #s-log[open] pre.raw').waitFor();
    has(await statusLog().innerText(), 'hold is in S3', 'story 4: the status log on the page');
    await page.locator('#s-log summary').click();
    await page.locator('#s-stage0 .tail', { hasText: 'hold is in S3' }).waitFor();
    same((await keys('instances/' + m1 + '/')).includes(`instances/${m1}/hold`), true, 'story 4: hold is in S3');
    await button('Clear hold').click();
    await dialog.getByRole('button', { name: 'Clear hold', exact: true }).click();
    await page.locator('.note', { hasText: 'Reading again' }).waitFor();
    same(await calls(), [`s3:DeleteObject instances/${m1}/hold`, `ec2:RebootInstances ${m1}`], 'story 4: the calls of clear hold');
    await settled('OS 1');
    same((await keys('instances/' + m1 + '/')).includes(`instances/${m1}/hold`), false, 'story 4: hold is gone');
    done('story 4: hold and clear hold, with a reboot');

    // Story 5: install two machines separately to Ubuntu 26.04 and boot disk 1 on each.
    await open('#/definitions/rocky10', 'rocky10');
    await page.fill('#f-STAGE1_IMAGE', `${UBUNTU}:26.04-stage1`);
    await page.fill('#f-STAGE2_IMAGE', `${UBUNTU}:26.04-stage2`);
    await page.getByRole('button', { name: 'Save the definition' }).click();
    for (const id of [m1, m3, m4]) await dialog.getByText(id, { exact: true }).waitFor();
    await dialog.getByText('Cancel').click();
    same(await file('definitions/rocky10/definition.env'), written, 'cancel leaves the shared definition unchanged');
    await page.getByRole('button', { name: 'Save the definition' }).click();
    await dialog.getByText('Confirm shared change').click();
    await page.locator('.note.is-ok', { hasText: 'Each instance that uses it gets this at the next install.' }).waitFor();
    has(await file('definitions/rocky10/definition.env'), `STAGE2_IMAGE=${UBUNTU}:26.04-stage2`, 'story 5: the changed definition');
    await calls();
    for (const [id, name] of [[m3, 'story-03'], [m4, 'story-04']]) {
      await open('#/machines/' + id, name);
      await button('Install').click();
      same(await dialog.locator('.who code').allTextContents(), [id], 'story 5: only one machine');
      await installDisk1Boot1();
      await page.locator('.note', { hasText: 'Reading again' }).waitFor();
      same(await calls(), [
        `s3:PutObject instances/${id}/boot/disk0`,
        `s3:PutObject instances/${id}/disk1/nextboot`,
        `s3:PutObject instances/${id}/disk1/install`,
        `ec2:RebootInstances ${id}`,
      ], 'story 5: only the confirmed machine changes');
      await untilOS1(id, name);
      has(await file(`instances/${id}/status`), `installed ${UBUNTU}:26.04-stage2`, 'story 5: the machine is Ubuntu');
    }
    done('story 5: install Ubuntu one machine at a time');

    // Story 6: queue install on disk 2, then cancel with boot disk 1. Disk 1 image stays, new boot/disk0, no wipe.
    await open('#/machines/' + m1, 'story-01');
    const disk1Before = await disk1Image(m1);
    has(disk1Before, `${ROCKY}:${COMMIT}-10-stage2`, 'story 6: disk 1 before the queue');
    await button('Install').click();
    await queueDisk2Install();
    await machinePill('Queued').waitFor({ timeout: SLOW });
    same(
      await calls(),
      [
        `s3:PutObject instances/${m1}/boot/disk0`,
        `s3:DeleteObject instances/${m1}/boot/disk1`,
        `s3:PutObject instances/${m1}/disk2/install`,
      ],
      'story 6: queue disk 2 install',
    );
    const queuedKeys = await keys('instances/' + m1 + '/');
    same(queuedKeys.includes(`instances/${m1}/boot/disk0`), true, 'story 6: fresh boot/disk0');
    same(queuedKeys.includes(`instances/${m1}/disk2/install`), true, 'story 6: disk2/install is set');
    same((await file(`instances/${m1}/boot/disk0`)).length > 0, true, 'story 6: boot/disk0 has a new body');
    same(await disk1Image(m1), disk1Before, 'story 6: disk 1 image unchanged while queued');
    same((await file(`instances/${m1}/status`)).match(/^DISK2=(.*)$/m)?.[1] ?? '', '', 'story 6: disk 2 not installed');
    await button('Boot').click();
    await bootDisk1();
    await page.locator('.note', { hasText: 'Reading again' }).waitFor();
    same(
      await calls(),
      [
        `s3:PutObject instances/${m1}/boot/disk1`,
        `s3:DeleteObject instances/${m1}/boot/disk0`,
        `s3:DeleteObject instances/${m1}/disk2/install`,
        `ec2:RebootInstances ${m1}`,
      ],
      'story 6: boot disk 1 clears the queue',
    );
    await settled('OS 1');
    same(await disk1Image(m1), disk1Before, 'story 6: disk 1 image after cancel');
    same((await keys('instances/' + m1 + '/')).includes(`instances/${m1}/disk2/install`), false, 'story 6: no queued install');
    done('story 6: queue disk 2 install, cancel with boot disk 1');

    // Story 7: a reboot asks first, and reboots only this machine.
    await button('Reboot').click();
    has(await dialog.innerText(), 'story-01', 'story 7: the question names the machine');
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    same(await calls(), [], 'story 7: cancel makes no call');
    await button('Reboot').click();
    await dialog.getByRole('button', { name: 'Reboot', exact: true }).click();
    await page.locator('.note', { hasText: 'Reading again' }).waitFor();
    same(await calls(), [`ec2:RebootInstances ${m1}`], 'story 7: only this machine');
    await settled('OS 1');
    done('story 7: reboot');

    // Story 8: disk 1 overrides win. Install with boot disk 1 needs yes while OS 1 runs.
    await page.locator('#machine .rail button').nth(1).click();
    await page.fill('#own-1-STAGE1_IMAGE', `${ROCKY}:9-stage1`);
    await page.fill('#own-1-STAGE2_IMAGE', `${ROCKY}:9-stage2`);
    await page.getByRole('button', { name: 'Save disk 1 settings' }).click();
    await dialog.getByText(ROCKY + ':9-stage2', { exact: true }).waitFor();
    await dialog.getByText('Cancel').click();
    same(await file(`instances/${m1}/disk1/definition.env`), 'DEFINITION=rocky10\n', 'cancel leaves the disk overrides unchanged');
    await page.getByRole('button', { name: 'Save disk 1 settings' }).click();
    await dialog.getByText('Confirm disk change').click();
    await page.locator('#s-values tr', { hasText: 'STAGE2_IMAGE' }).filter({ hasText: `instances/${m1}/disk1/definition.env` }).waitFor();
    has(await file(`instances/${m1}/disk1/definition.env`), `STAGE2_IMAGE=${ROCKY}:9-stage2`, 'story 8: the override file');
    await calls();
    await button('Install').click();
    await installDisk1Boot1();
    await confirmWipeRunning();
    await page.locator('.note', { hasText: 'Reading again' }).waitFor();
    same((await calls()).filter(c => c.startsWith('ec2:')), [`ec2:RebootInstances ${m1}`], 'story 8: one reboot');
    await settled('OS 1');
    has(await file(`instances/${m1}/status`), `DISK1=${ROCKY}:9-stage2`, 'story 8: the machine uses its override image');
    has(await file('definitions/rocky10/definition.env'), `STAGE2_IMAGE=${UBUNTU}:26.04-stage2`, 'story 8: the definition is as it was');
    await calls();
    done('story 8: disk 1 overrides and install with boot disk 1');

    // Story 9: registry typo in a definition. A script that is not in the bucket is refused before any write.
    await open('#/new-definition', 'New definition');
    await page.fill('#dn', 'typo');
    await page.fill('#f-STAGE1_IMAGE', `${ROCKY}:10-stage1`);
    await page.fill('#f-STAGE2_IMAGE', `${ROCKY}:10-stage3`);
    await page.getByRole('button', { name: 'Create the definition' }).click();
    await page.locator('main h1', { hasText: 'typo' }).waitFor();
    await open('#/machines/' + m3, 'story-03');
    await page.locator('#machine .rail button').nth(1).click();
    await calls();
    await page.fill('#own-1-STAGE2_SCRIPTS', 'story-nosuch.sh');
    instances400ConsoleRemaining = 1;
    const saveRefused = page.waitForResponse(r => r.request().method() === 'PUT' && r.url().includes('/api/instances') && r.status() === 400);
    const instancesPut400Logged = page.waitForEvent('console', instancesPut400Console);
    await page.getByRole('button', { name: 'Save disk 1 settings' }).click();
    same((await saveRefused).status(), 400, 'story 9: bad script refused');
    await instancesPut400Logged;
    same(instances400ConsoleRemaining, 0, 'story 9: one browser error for the refused PUT');
    const badNote = page.locator('#s-own-1 .note.is-bad');
    await badNote.waitFor();
    has(await badNote.innerText(), 'does not exist', 'story 9: the refusal names the script');
    same(await calls(), [], 'story 9: a bad script writes nothing');
    same(await file(`instances/${m3}/disk1/definition.env`), 'DEFINITION=rocky10\n', 'story 9: disk settings stay as before');
    await open('#/check', 'Bucket check');
    await page.locator('.finds li', { hasText: 'definitions/typo/definition.env' }).waitFor();
    has(await page.locator('.finds li', { hasText: 'definitions/typo/definition.env' }).innerText(), `${ROCKY}:10-stage3`, 'story 9: the finding names the image');
    await open('#/definitions/typo', 'typo');
    await page.fill('#f-STAGE2_IMAGE', `${ROCKY}:10-stage2`);
    await page.getByRole('button', { name: 'Save the definition' }).click();
    await dialog.getByText('Confirm shared change').click();
    await page.locator('.note.is-ok').waitFor();
    has(await file('definitions/typo/definition.env'), `STAGE2_IMAGE=${ROCKY}:10-stage2`, 'story 9: the image repair');
    await open('#/check', 'Bucket check');
    const checkFresh = page.waitForResponse(r => r.request().method() === 'GET' && r.url().includes('/api/check') && r.status() === 200);
    await page.getByRole('button', { name: 'Check again' }).click();
    await checkFresh;
    await page.locator('.finds li', { hasText: 'scratch/notes.txt' }).waitFor();
    same(await page.locator('.finds li.e').count(), 0, 'story 9: no error findings after repair');
    same(await page.locator('.finds li', { hasText: 'definitions/typo/definition.env' }).count(), 0, 'story 9: no image finding after repair');
    done('story 9: registry typo and refused script, found and repaired');

    // Story 10: forget with confirm, running refused, gone machines, and deletes.
    await calls();
    const forgetRunning = await page.request.post(BASE + 'api/instances/forget', { data: { ids: [m1] } });
    same(forgetRunning.status(), 409, 'story 10: running forget refused without yes');
    same((await forgetRunning.json()).need_yes === true, false, 'story 10: running forget is not need_yes');
    same(await calls(), [], 'story 10: running forget touches no file');
    same((await keys('instances/' + m1 + '/')).length > 0, true, 'story 10: the running folder stays');
    const forgetBadYes = await page.request.post(BASE + 'api/instances/forget', { data: { ids: [m1], yes: true } });
    same(forgetBadYes.status(), 400, 'story 10: forget rejects yes');
    has(await forgetBadYes.text(), 'yes is not allowed', 'story 10: forget names the bad field');
    const missing = await launch('story-missing');
    const folder = await keys('instances/' + missing + '/');
    const claim = await file('used/' + missing);
    await control(`state?id=${missing}&state=gone`, 'POST');
    const m6 = await launch('story-06');
    await control(`state?id=${m6}&state=terminated`, 'POST');
    await open('#/machines', 'Machines');
    has(await row(missing).innerText(), 'Gone', 'story 10: EC2 does not know the machine');
    same(await row(missing).getByRole('button', { name: 'Forget' }).count(), 0, 'story 10: no forget for a missing machine');
    await calls();
    const refused = await page.request.post(BASE + 'api/instances/forget', { data: { ids: [missing] } });
    same(refused.status(), 409, 'story 10: missing forget refused');
    has((await refused.json()).error, 'EC2 must confirm it is terminated', 'story 10: reason for refusal');
    same(await calls(), [], 'story 10: missing forget touches no file');
    same(await keys('instances/' + missing + '/'), folder, 'story 10: missing folder stays intact');
    same(await file('used/' + missing), claim, 'story 10: missing claim stays intact');

    has(await row('story-06').innerText(), 'Gone', 'story 10: a terminated machine is gone');
    await calls();
    await row('story-06').getByRole('button', { name: 'Forget' }).click();
    await dialog.getByRole('button', { name: 'Delete the folder' }).click();
    await row('story-06').waitFor({ state: 'detached' });
    same(await keys('instances/' + m6 + '/'), [], 'story 10: the folder is deleted');
    same(await keys('used/' + m6), [`used/${m6}`], 'story 10: forget retains the claim');
    same(
      await calls(),
      ['s3:PutObject membership.lock', `s3:DeleteObject instances/${m6}/assigned/demo/app/default`,
        `s3:DeleteObject instances/${m6}/boot/disk0`, `s3:DeleteObject instances/${m6}/status`, 's3:DeleteObject membership.lock'],
      'story 10: forget deletes from S3',
    );
    // A definition and a script that are in use are refused with the reason. Unused ones go.
    await open('#/definitions/rocky10', 'rocky10');
    await button('Delete rocky10').click();
    await dialog.getByRole('button', { name: 'Delete rocky10' }).click();
    await dialog.getByText('in use by').waitFor();
    await dialog.getByRole('button', { name: 'Close' }).click();
    await open('#/scripts/story-hello.sh', 'story-hello.sh');
    await button('Delete').click();
    await dialog.getByRole('button', { name: 'Delete story-hello.sh' }).click();
    await dialog.getByText('is named by definitions/rocky10/definition.env').waitFor();
    await dialog.getByRole('button', { name: 'Close' }).click();
    same(await calls(), ['s3:PutObject membership.lock', 's3:DeleteObject membership.lock'], 'story 10: refusals only take and release the lock');
    has((await keys('definitions/')).join(' '), 'definitions/rocky10/definition.env', 'story 10: the used definition is still there');
    has((await keys('scripts/')).join(' '), 'scripts/story-hello.sh', 'story 10: the used script is still there');
    await open('#/definitions/typo', 'typo');
    await button('Delete typo').click();
    await dialog.getByRole('button', { name: 'Delete typo' }).click();
    await page.locator('main h1', { hasText: 'Definitions' }).waitFor();
    same((await keys('definitions/typo/')), [], 'story 10: the unused definition is deleted');
    await open('#/new-script', 'Upload a script');
    await page.setInputFiles('#script-file', { name: 'story-unused.sh', mimeType: 'text/x-shellscript', buffer: Buffer.from('#!/bin/bash\ntrue\n') });
    await page.waitForFunction(() => document.querySelector('#script-body').value.includes('true'));
    await page.getByRole('button', { name: 'Upload the script' }).click();
    await page.locator('main h1', { hasText: 'story-unused.sh' }).waitFor();
    await button('Delete').click();
    await dialog.getByRole('button', { name: 'Delete story-unused.sh' }).click();
    await page.locator('main h1', { hasText: 'Scripts' }).waitFor();
    same(await keys('scripts/story-unused'), [], 'story 10: the unused script is deleted');
    done('story 10: gone machines, forget, and deletes');
  } catch (e) {
    problems.push(`the test stopped: ${e.stack}`);
    await page.screenshot({ path: '/shots/stories-failure.png', fullPage: true }).catch(() => {});
  }
  await browser.close();
  if (problems.length) {
    console.error(problems.join('\n'));
    process.exit(1);
  }
  console.log('all stories passed, and the log of the browser has no error');
})();
