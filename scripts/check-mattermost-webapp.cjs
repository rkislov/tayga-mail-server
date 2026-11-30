// Start the isolated fixture first:
// TMS_MM_SMOKE=1 go test ./internal/mattermost -run '^TestBrowserSmokeServer$' -v -timeout 20m
const {chromium} = require('playwright-core');
const assert = require('node:assert/strict');
const fs = require('node:fs');
(async () => {
 const executablePath = process.env.CHROME_PATH || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';
 const browser = await chromium.launch({executablePath, headless:true});
 try {
  const page = await browser.newPage({viewport:{width:1440,height:960}});
  const errors = [];
  page.on('pageerror', e => errors.push(e.message));
  page.on('response', r => {if(r.status()>=400) errors.push(`${r.status()} ${r.url()}`)});
  await page.goto('http://127.0.0.1:18087/mattermost/');
  await page.fill('#input_loginId','alice@example.com');
  await page.fill('#input_password-input','secret');
  await page.locator('button[type=submit]').click();
  await page.waitForSelector('#post_textbox');
  const message = `TMS Web App smoke ${Date.now()}`;
  await page.fill('#post_textbox',message);
  const sent = page.waitForResponse(r=>r.url().endsWith('/api/v4/posts') && r.request().method()==='POST');
  await page.getByTestId('SendMessageButton').click();
  assert.equal((await sent).status(),201);
  await page.reload();
  await page.locator('.post-message__text').filter({hasText:message}).first().waitFor();
  await page.waitForSelector('#post_textbox');
  assert(page.url().includes('/mattermost/'));
  const productMenu = page.locator('#global-header button[aria-controls="product-switcher-menu"]');
  assert(await productMenu.isVisible());
  assert(await productMenu.locator('svg[viewBox="0 0 182 30"]').isVisible());
  assert.equal(await productMenu.getByText('FREE EDITION', {exact: true}).isVisible(), false);
  assert.deepEqual(errors,[]);
  fs.mkdirSync('output/mattermost',{recursive:true});
  await page.screenshot({path:'output/mattermost/standard-webapp.png'});
  console.log('Official Web App: login, send, session reload, persisted history, no failed requests: OK');
 } finally { await browser.close() }
})().catch(e=>{console.error(e);process.exitCode=1});
