// Start the isolated fixture first:
// TMS_MM_SMOKE=1 go test ./internal/mattermost -run '^TestBrowserSmokeServer$' -v -timeout 20m
const {chromium, request} = require('playwright-core');
const assert = require('node:assert/strict');
const fs = require('node:fs');
(async () => {
 const baseURL = 'http://127.0.0.1:18087';
 const executablePath = process.env.CHROME_PATH || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';
 const browser = await chromium.launch({executablePath, headless:true});
 try {
  const page = await browser.newPage({viewport:{width:1440,height:960}, permissions: ['notifications']});
  const errors = [];
  page.on('pageerror', e => errors.push(e.message));
  page.on('response', r => {if(r.status()>=400) errors.push(`${r.status()} ${r.url()}`)});
  await page.goto(baseURL + '/mattermost/');
  await page.fill('#input_loginId','alice@example.com');
  await page.fill('#input_password-input','secret');
  await page.locator('button[type=submit]').click();
  await page.waitForSelector('#post_textbox');
  const message = `TMS Web App smoke ${Date.now()}`;
  await page.fill('#post_textbox',message);
  const sent = page.waitForResponse(r=>r.url().endsWith('/api/v4/posts') && r.request().method()==='POST');
  await page.getByTestId('SendMessageButton').click();
  const postResponse = await sent;
  assert.equal(postResponse.status(),201);
  const post = await postResponse.json();
  const actions = page.locator('#channel-header .tms-channel-header-actions');
  await actions.getByRole('link', {name: /Открыть в новом окне|Open in new window/}).waitFor();
  assert.equal(await actions.locator('.tms-channel-popout').getAttribute('target'), '_blank');
  assert.equal(await actions.locator('.tms-channel-popout').getAttribute('href'), page.url());
  await page.locator('#emojiPickerButton').waitFor();
  await page.locator('button#messagePriority').waitFor();
  await page.locator('#SidebarChannelNavigatorButton').getByText(/Найти каналы и людей|Find channels and people/).waitFor();
  await page.locator('#channel-header .tms-insight-trigger').click();
  await page.getByRole('button', {name: /Сводка последних сообщений|Summarize recent messages/}).click();
  await page.locator('.tms-insight-answer').getByText('Ответ модели').waitFor();
  assert.equal(await page.locator('.post-message__text').filter({hasText: 'Ответ модели'}).count(), 0);

  const replyText = 'Reply in the native thread';
  await page.evaluate(async ({post, replyText}) => {
   const csrf = document.cookie.split('; ').find(value => value.startsWith('MMCSRF='))?.slice(7) || '';
   const headers = {'Content-Type': 'application/json', 'X-CSRF-Token': csrf};
   async function api(path, body) {
    const response = await fetch('/mattermost/api/v4' + path, {method: body ? 'POST' : 'GET', headers, body: JSON.stringify(body)});
    if (!response.ok) throw new Error(await response.text());
    return response.json();
   }
   const user = await api('/users/me');
   await api('/reactions', {user_id: user.id, post_id: post.id, emoji_name: 'fire'});
   await api('/posts', {channel_id: post.channel_id, root_id: post.id, message: replyText});
  }, {post, replyText});
  await page.reload();
  await page.locator('.post-message__text').filter({hasText:message}).first().waitFor();
  await page.waitForSelector('#post_textbox');
  assert(page.url().includes('/mattermost/'));
  const productMenu = page.locator('#global-header button[aria-controls="product-switcher-menu"]');
  assert(await productMenu.isVisible());
  await productMenu.locator('.tms-channels-brand').waitFor();
  assert.equal(await productMenu.locator('svg[viewBox="0 0 182 30"]').isVisible(), false);
  assert.equal(await productMenu.getByText('FREE EDITION', {exact: true}).isVisible(), false);
  await page.locator('#post_' + post.id + ' .post-reaction-list').waitFor();
  assert.equal(await page.locator('#post-list .post-message__text').filter({hasText: replyText}).count(), 0);
  const calls = page.locator('.post-message__text').getByText('Групповой видеозвонок');
  const previousCalls = await calls.count();
  await actions.getByRole('button', {name: /Позвонить|Start a call/}).click();
  await actions.getByRole('link', {name: /Присоединиться к звонку|Join the call/}).waitFor();
  await calls.nth(previousCalls).waitFor();
  await actions.getByRole('button', {name: /Закрыть|Dismiss/}).click();
  assert.deepEqual(errors,[]);
  fs.mkdirSync('output/mattermost',{recursive:true});
  await page.screenshot({path:'output/mattermost/standard-webapp.png'});
  const channelURL = page.url();
  await page.getByRole('link', {name: /Обсуждения|Threads/, exact: true}).click();
  const tour = page.locator('.CollapsedReplyThreadsModal');
  if (await tour.waitFor({timeout: 3000}).then(() => true, () => false)) {
   await tour.getByRole('button', {name: /Skip Tour|Пропустить/i}).click();
  }
  await page.getByTestId('threads_list').getByText(message).click();
  await page.getByText(replyText, {exact: true}).waitFor();
  const bob = await request.newContext({baseURL});
  try {
   const login = await bob.post('/mattermost/api/v4/users/login', {data: {login_id: 'bob@example.com', password: 'secret'}});
   assert.equal(login.status(), 200);
   const incoming = await bob.post('/mattermost/api/v4/posts', {
    headers: {Authorization: 'Bearer ' + login.headers().token},
    data: {channel_id: post.channel_id, message: 'Unread message from Bob ' + Date.now()},
   });
   assert.equal(incoming.status(), 201);
  } finally { await bob.dispose() }
  await page.goto(channelURL);
  await page.locator('.new-separator .tms-insight-trigger').click();
  await page.getByRole('button', {name: /Сводка новых сообщений|Summarize new messages/}).click();
  await page.locator('.tms-insight-answer').getByText('Ответ модели').waitFor();
  assert.deepEqual(errors,[]);
  console.log('Official Web App: channel layout, call, AI sidebar, thread inbox, emoji, priority, and persisted reactions: OK');
 } finally { await browser.close() }
})().catch(e=>{console.error(e);process.exitCode=1});
