<script lang="ts">
  import { api, ApiError } from '../lib/api/client'
  import { get, passkeyError, supported } from '../lib/passkey'

  const request = location.search.slice(1)
  let busy = $state(false)
  let error = $state('')

  async function decide(allow: boolean) {
    if (busy) return
    busy = true
    error = ''
    try {
      let body: object = { request }
      if (allow) {
        const b = await api.post<{ challenge_id: string; public_key: object }>('/web/codex/begin', body)
        const assertion = await get(b.public_key)
        body = { request, challenge_id: b.challenge_id, ...assertion }
      }
      const result = await api.post<{ redirect: string }>(allow ? '/web/codex/finish' : '/web/codex/deny', body)
      // Navigate only to the loopback callback validated and built by UTBPanel.
      const dest = new URL(result.redirect)
      if (dest.protocol !== 'http:' || !['127.0.0.1', '[::1]'].includes(dest.hostname) || dest.username || dest.password ||
        !dest.port || !/^\/callback(\/[A-Za-z0-9_-]+)?$/.test(dest.pathname)) throw new Error()
      location.replace(dest.href)
    } catch (e) {
      error = e instanceof DOMException ? passkeyError(e) :
        e instanceof ApiError && e.status === 403 ? 'Ключ не подтверждён или доступ закончился.' :
        'Не удалось завершить подключение. Запустите вход ещё раз из Codex.'
      busy = false
    }
  }
</script>

<svelte:head><title>Подключить Codex · UTBPanel</title></svelte:head>
<main>
  <section aria-labelledby="consent-title">
    <div class="brand mono">UTBPANEL <span>/</span> MCP</div>
    <h1 id="consent-title">Подключить Codex</h1>
    <p>Локальное приложение запрашивает доступ к ботам на срок до 12 часов.</p>
    <div class="scope">
      <strong>Какие действия будут доступны</strong>
      <ul>
        <li>Просмотр статуса, версий, настроек и журналов доступных ботов, включая сведения о пользователях и платежах.</li>
        <li>Перезапуск, загрузка версий и другие действия в пределах вашей роли и режима группы.</li>
        <li>Для остановки и смены версии по-прежнему потребуется подтверждение владельца.</li>
      </ul>
    </div>
    <p class="notice">Продолжайте, только если сами начали вход в Codex на этом компьютере. Панель не может проверить имя локального приложения.</p>
    {#if !supported()}<p class="danger">Откройте ссылку в браузере с поддержкой ключей доступа.</p>{/if}
    {#if error}<p class="danger" role="alert">{error}</p>{/if}
    <div class="actions">
      <button onclick={() => decide(false)} disabled={busy}>Отмена</button>
      <button class="primary" onclick={() => decide(true)} disabled={busy || !supported()}>{busy ? 'Ожидание…' : 'Разрешить с ключом доступа'}</button>
    </div>
    <p class="foot">Отозвать доступ можно в разделе «Codex» веб-панели.</p>
  </section>
</main>

<style>
  main { display: grid; min-height: 100dvh; place-items: center; padding: var(--s4); }
  section { width: min(100%, 520px); display: grid; gap: var(--s4); padding: clamp(18px, 5vw, 32px); background: var(--surface); border: var(--line); }
  .brand { font-size: var(--fs-s); letter-spacing: 0.1em; color: var(--accent-text); }
  .brand span { margin: 0 var(--s1); color: var(--muted); }
  h1 { font-size: 24px; }
  p, ul { margin: 0; }
  .scope { border-block: var(--line); padding-block: var(--s4); }
  ul { padding-left: 18px; }
  li { margin-top: var(--s2); }
  li::marker { color: var(--accent-text); }
  .notice { border-left: 2px solid var(--warn); padding-left: var(--s3); }
  .actions { display: flex; flex-wrap: wrap-reverse; gap: var(--s2); }
  button { min-height: 42px; flex: 1 1 auto; }
  .primary { flex-grow: 3; }
  .foot { color: #b6adbf; font-size: var(--fs-s); }
</style>
