// Invoked only by TestCodexNativeLogin, with a disposable profile and passkey.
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
  stage = 'panel web login and management'
  await page.goto(f.origin+'/')
  await page.getByRole('button',{name:'Войти',exact:true}).click()
  await page.getByRole('link',{name:'Codex',exact:true}).click()
  await page.getByRole('heading',{name:'Подключения Codex'}).waitFor()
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
  stage = 'reconnect after revocation'
  await call('config/mcpServer/reload')
  const after = await call('mcpServerStatus/list',{detail:'full',serverName:'utbpanel_direct'})
  const ended = after.data.find(s=>s.name==='utbpanel_direct')
  assert.ok(!ended?.tools?.list_bots)
  console.log('no available tools after reconnect')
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
