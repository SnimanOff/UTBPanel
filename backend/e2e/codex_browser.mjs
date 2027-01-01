// Invoked only by the local Go tests with a disposable profile and passkey.
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { spawn } from 'node:child_process'
import { createInterface } from 'node:readline'
import { once } from 'node:events'
import assert from 'node:assert/strict'

const { chromium } = createRequire(import.meta.url)(process.env.UTBP_PLAYWRIGHT)
const f = JSON.parse(readFileSync(0, 'utf8'))
assert.match(f.origin, /^https:\/\/localhost:\d+$/)
const client = spawn(process.env.UTBP_CLI, ['app-server', '--listen', 'stdio://'], { windowsHide: true })
const pending = new Map()
const updates = []
let sequence = 0
let stage = 'initialize'
const clean = value => String(value).replace(/https?:\S+/g, '[url]').replace(/[\w=-]{24,}/g, '[redacted]').slice(0, 360)
const lines = createInterface({ input: client.stdout })
lines.on('line', line => {
  const message = JSON.parse(line)
  if (message.method) updates.push(message)
  else pending.get(message.id)?.(message)
})
const errors = []
createInterface({ input: client.stderr }).on('line', line => {
  if (/certificate|invalid config|parse.*toml|tls error/i.test(line)) errors.push(clean(line))
})
function send(message) {
  client.stdin.write(JSON.stringify(message) + '\n')
}
function call(method, params = {}) {
  const id = ++sequence
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error('timeout ' + method)), 18000)
    pending.set(id, m => {
      clearTimeout(timer)
      pending.delete(id)
      if (m.error) reject(new Error(method + ' ' + clean(m.error.message)))
      else resolve(m.result)
    })
    send({ id, method, params })
  })
}
async function shot(page, name) {
  if (process.env.UTBP_SCREENSHOTS) await page.screenshot({path:join(process.env.UTBP_SCREENSHOTS, name+'.png'),fullPage:true})
}
let browser
try {
  await call('initialize', {clientInfo:{name:'local_test',version:'1'},capabilities:{experimentalApi:true}})
  send({method:'initialized'})
  stage = 'native OAuth discovery and DCR'
  let login = await call('mcpServer/oauth/login', {name:'utbpanel_direct',timeoutSecs:60})
  const url = new URL(login.authorizationUrl)
  assert.equal(url.origin, f.origin)
  assert.equal(url.pathname, '/oauth/authorize')
  let redirect = new URL(url.searchParams.get('redirect_uri'))
  assert.ok(['127.0.0.1','[::1]'].includes(redirect.hostname))
  console.log('native request fields', [...url.searchParams.keys()].sort().join(','))
  stage = 'headless browser'
  const context = await chromium.launchPersistentContext(join(process.cwd(),'browser-profile'),{
    executablePath:process.env.UTBP_BROWSER,headless:true,timeout:14000,viewport:{width:1100,height:770},locale:'ru-RU',
    args:['--disable-background-networking','--no-first-run','--disable-sync','--ignore-certificate-errors-spki-list='+f.pin]})
  browser = context
  await context.route('**/*', route => {
    const u = new URL(route.request().url())
    return u.origin===f.origin || (u.origin===redirect.origin && u.pathname===redirect.pathname) ? route.continue() : route.abort()
  })
  const page = context.pages()[0] ?? await context.newPage()
  page.setDefaultTimeout(5500)
  const cdp = await context.newCDPSession(page)
  await cdp.send('WebAuthn.enable')
  const {authenticatorId} = await cdp.send('WebAuthn.addVirtualAuthenticator',{options:{
    protocol:'ctap2',transport:'internal',hasResidentKey:true,hasUserVerification:true,isUserVerified:true,automaticPresenceSimulation:true,
  }})
  await cdp.send('WebAuthn.addCredential',{authenticatorId,credential:{
    credentialId:f.credential,privateKey:f.fixture,signCount:0,userHandle:f.credential,isResidentCredential:true,rpId:'localhost',
  }})
  stage = 'ordinary passkey sign-in'
  await page.goto(f.origin+'/')
  await page.getByRole('button',{name:'Войти',exact:true}).click()
  await page.getByRole('button',{name:'Выйти',exact:true}).waitFor()
  stage = 'owner navigation on a phone'
  const access = page.getByRole('link',{name:'Доступ',exact:true})
  const ai = page.getByRole('link',{name:'Нейросети',exact:true})
  const keys = page.getByRole('link',{name:'Ключи',exact:true})
  const overflow = () => page.evaluate(()=>document.documentElement.scrollWidth>innerWidth)
  const clipped = []
  async function checkLayout(name) {
    if (await overflow()) {
      clipped.push(name)
      console.log('mobile overflow',name)
      await shot(page,name)
    }
  }
  if (f.full) {
    await page.setViewportSize({width:360,height:800})
    if (f.owner) {
      await access.waitFor()
      await page.getByText('Владелец',{exact:true}).waitFor()
      const pos = await ai.boundingBox()
      assert.ok(pos && pos.x>=0 && pos.x+pos.width<=360,'owner must see the review link without side scrolling')
      await access.click()
      await page.getByRole('heading',{name:'Доступ по passkey'}).waitFor()
      await page.getByPlaceholder(/имя, например/).waitFor()
      stage = 'owner scope and expiry disclosure'
      await page.getByText(/Изменение срока.*снимает права владельца/).waitFor()
      assert.equal(await page.getByText(/как дочерний ключ/).count(),0)
      stage = 'owner access layout'
      await checkLayout('access360')
      await page.setViewportSize({width:320,height:680})
      await shot(page,'access-narrow')
      await checkLayout('access320')
      await page.setViewportSize({width:360,height:800})
    } else {
      assert.equal(await access.count(),0)
      assert.equal(await page.getByText('Владелец',{exact:true}).count(),0)
    }
    stage = 'owner key management on a phone'
    await keys.click()
    const issue = page.getByRole('button',{name:'Новый ключ'})
    if (f.owner) await issue.waitFor()
    else assert.equal(await issue.count(),0)
    await ai.click()
    stage = 'owner confirmations on a phone'
    await page.getByRole('heading',{name:'Нейросети',exact:true}).waitFor()
    const review = page.getByText('Подтверждения',{exact:true})
    if (f.owner) await review.waitFor()
    else {
      await page.getByText('Менять режимы может владелец ключа.').waitFor()
      assert.equal(await review.count(),0)
    }
    assert.equal(await page.getByText(/Запустите gate/).count(),0,'web instructions must not require Gate')
    if (f.owner) {
      await page.getByRole('combobox',{name:/Режим MCP/}).waitFor()
      await page.setViewportSize({width:320,height:680})
      await shot(page,'groups-narrow')
      await checkLayout('groups320')
      const modeVisible = await page.getByRole('combobox',{name:/Режим MCP/}).evaluate(el=>{
        const row = el.closest('tr')
        const save = row.querySelector('button').getBoundingClientRect()
        return row.getBoundingClientRect().right <= innerWidth && save.right <= innerWidth && save.left >= 0
      })
      if (!modeVisible) {
        console.log('mobile group controls offscreen')
        clipped.push('group-controls')
      }
    }
    await checkLayout('phone')
    await page.setViewportSize({width:1100,height:770})
  } else assert.equal(await access.count(),0)
  stage = 'web connection list before consent'
  await page.getByRole('link',{name:'Codex',exact:true}).click()
  await page.getByRole('heading',{name:'Подключения Codex'}).waitFor()
  await page.getByText('Нет активных подключений.').waitFor()
  stage = 'one-time setup and reauthentication guidance'
  await page.getByText('codex mcp add utbpanel_direct --url '+f.origin+'/codex/mcp',{exact:true}).waitFor()
  await page.getByText(/Если окно входа не открылось/).waitFor()
  await page.getByRole('button',{name:'Выйти',exact:true}).click()
  await page.getByRole('button',{name:'Войти',exact:true}).waitFor()
  stage = 'explicit consent screen'
  const authPage = await page.goto(login.authorizationUrl)
  assert.equal(authPage.status(),200)
  await page.getByRole('heading',{name:'Подключить Codex'}).waitFor()
  await page.getByRole('button',{name:'Отмена'}).waitFor()
  stage = 'scope disclosure before consent'
  await page.getByText(/пользователях и платежах/).waitFor()
  assert.equal(updates.filter(e=>e.method==='mcpServer/oauthLogin/completed').length,0)
  stage = 'deny without signing'
  await page.getByRole('button',{name:'Отмена'}).click()
  for(let i=0;i<60 && !updates.some(e=>e.method==='mcpServer/oauthLogin/completed');i++){
    await new Promise(resolve=>setTimeout(resolve,100))
  }
  assert.equal(updates.find(e=>e.method==='mcpServer/oauthLogin/completed')?.params.success,false)
  console.log('native login cancelled')
  updates.length=0
  login = await call('mcpServer/oauth/login', {name:'utbpanel_direct',timeoutSecs:60})
  const next = new URL(login.authorizationUrl)
  assert.equal(next.origin,f.origin)
  redirect = new URL(next.searchParams.get('redirect_uri'))
  assert.ok(['127.0.0.1','[::1]'].includes(redirect.hostname))
  await page.goto(next.href)
  await page.getByRole('heading',{name:'Подключить Codex'}).waitFor()
  await shot(page,'consent')
  await page.setViewportSize({width:360,height:800})
  assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth>innerWidth),false)
  await shot(page,'consent-mobile')
  await page.setViewportSize({width:1100,height:770})
  stage = 'user verified passkey'
  await page.getByRole('button',{name:'Разрешить с ключом доступа'}).click()
  stage = 'oauth callback'
  let completed
  for(let i=0;i<80 && !completed;i++){
    completed=updates.find(e=>e.method==='mcpServer/oauthLogin/completed')
    if(!completed) await new Promise(resolve=>setTimeout(resolve,100))
  }
  if(!completed?.params.success) throw new Error('login failed '+clean(completed?.params.error))
  stage = 'Codex refresh and MCP tools'
  await new Promise(resolve=>setTimeout(resolve,1600))
  await call('config/mcpServer/reload')
  const result = await call('mcpServerStatus/list',{detail:'full',serverName:'utbpanel_direct'})
  const status = result.data.find(s=>s.name==='utbpanel_direct')
  assert.ok(status?.tools?.list_bots && status.tools.get_logs && status.tools.restart && status.tools.deploy_release)
  assert.ok(!status.tools.create_bot && !status.tools.get_audit)
  console.log('native Codex authorized, tools', Object.keys(status.tools).length)
  stage = 'ephemeral read-only check'
  const thread = await call('thread/start',{cwd:process.cwd(),ephemeral:true,sandbox:'read-only',approvalPolicy:'on-request'})
  const read = (tool,args={}) => call('mcpServer/tool/call',{threadId:thread.thread.id,server:'utbpanel_direct',tool,arguments:args})
  stage = 'read only ping'
  const ping = await read('ping')
  assert.ok(!ping.isError, 'ping should succeed')
  const payload = answer=> (answer.structuredContent ?? JSON.parse(answer.content.find(b=>b.type==='text').text)).result
  assert.ok('version' in payload(ping) && !('scope' in payload(ping)) && !payload(ping).owner, 'filtered ping')
  console.log('native ping passed without raw scope')
  stage = 'read only list'
  const bots = await read('list_bots')
  assert.ok(!bots.isError && Array.isArray(payload(bots)) && payload(bots).length===0,'synthetic list')
  console.log('native list_bots succeeded')
  if (f.owner) {
    stage = 'owner login must not authorize the native client to self-confirm'
    assert.ok(!status.tools.confirm && !status.tools.confirm_action)
    for (let n=0;n<2;n++) {
      const queued = await read('stop',{id:22})
      assert.ok(!queued.isError && queued.structuredContent?.status==='pending','approval required')
    }
  }
  stage = 'panel web login and management'
  await page.goto(f.origin+'/')
  await page.getByRole('button',{name:'Войти',exact:true}).click()
  await page.getByRole('link',{name:'Codex',exact:true}).click()
  await page.getByRole('heading',{name:'Подключения Codex'}).waitFor()
  if (f.owner) {
    stage = 'owner touch decisions'
    await page.setViewportSize({width:360,height:800})
    await ai.click()
    const accept = page.getByRole('button',{name:'Подтвердить',exact:true})
    const decline = page.getByRole('button',{name:'Отклонить',exact:true})
    await accept.nth(1).waitFor()
    await page.setViewportSize({width:320,height:680})
    await shot(page,'pending-narrow')
    await checkLayout('buttons320')
    await page.setViewportSize({width:360,height:800})
    await checkLayout('buttons360')
    await shot(page,'owner')
    await decline.first().click()
    await page.getByText(/·\s*отклонено/).waitFor()
    assert.equal(await accept.count(),1)
    await cdp.send('Emulation.setTouchEmulationEnabled',{enabled:true})
    const touch = async ms => {
      await accept.scrollIntoViewIfNeeded()
      const box = await accept.boundingBox()
      const pt = {x:box.x+box.width/2,y:box.y+box.height/2}
      assert.ok(pt.x>0 && pt.x<360 && pt.y>0 && pt.y<800)
      await cdp.send('Input.dispatchTouchEvent',{type:'touchStart',touchPoints:[pt]})
      await new Promise(resolve=>setTimeout(resolve,ms))
      await cdp.send('Input.dispatchTouchEvent',{type:'touchEnd',touchPoints:[]})
    }
    await touch(90)
    await page.waitForTimeout(900)
    assert.equal(await accept.count(),1,'brief tap must not approve')
    await touch(1050)
    await page.getByText(/·\s*выполнено/).waitFor()
    assert.equal(await accept.count(),0)
    console.log('owner rejected and confirmed mock requests, tap ignored')
    await cdp.send('Emulation.setTouchEmulationEnabled',{enabled:false})
    await page.getByRole('link',{name:'Codex',exact:true}).click()
  }
  const revoke = page.getByRole('button',{name:'Отозвать',exact:true})
  await revoke.waitFor()
  await shot(page,'connections')
  await page.setViewportSize({width:390,height:820})
  await shot(page,'mobile')
  assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth>innerWidth),false)
  stage = 'revocation from the web panel'
  await revoke.click()
  await page.getByRole('button',{name:'Подтвердить отзыв'}).click()
  await page.getByText('Нет активных подключений.').waitFor()
  console.log('revoked from the panel')
  stage = 'post revoke active thread'
  let blocked
  try {
    const again = await read('list_bots')
    blocked = again.isError===true
  } catch(e) { blocked = /unauthorized|authorization|login|401|auth.*required|revoked|unauthenticated|access denied/i.test(e.message) }
  assert.ok(blocked, 'old thread must no longer read list_bots')
  console.log('revoked thread cannot read bots')
  stage = 'reconnect after revocation'
  await call('config/mcpServer/reload')
  const after = await call('mcpServerStatus/list',{detail:'full',serverName:'utbpanel_direct'})
  const ended = after.data.find(s=>s.name==='utbpanel_direct')
  assert.ok(!ended?.tools?.list_bots)
  console.log('no available tools after reconnect')
  assert.deepEqual(clipped,[],'no mobile layout may overflow')
} catch(error) {
  console.error(stage,clean(error.message.split('\n')[0]),...errors.slice(-2))
  if (stage==='headless browser') console.error(error.message.split('\n').filter(l=>l.includes('[err]')||l.includes('exitCode=')||l.includes('failed')).slice(-6).map(clean).join('\n'))
  process.exitCode = 1
} finally {
  if (browser) await browser.close()
  client.stdin.end()
  if(client.exitCode===null){
    const killer = setTimeout(()=>client.kill(),2000)
    await once(client,'exit')
    clearTimeout(killer)
  }
  lines.close()
}
