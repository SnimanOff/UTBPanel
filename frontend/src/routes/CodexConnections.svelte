<script lang="ts">
  import { onMount } from 'svelte'
  import { api, ApiError } from '../lib/api/client'

  type Connection = { id: string; role: 'view' | 'manage'; created_at: string; expires_at: string }
  const format = (value: string) => new Date(value).toLocaleString('ru-RU', { dateStyle: 'short', timeStyle: 'short' })
  let items = $state<Connection[]>([])
  let loading = $state(true)
  let disabled = $state(false)
  let error = $state('')
  let selected = $state('')
  let busy = $state(false)

  async function load() {
    loading = true
    error = ''
    try {
      const result = await api.get<{ connections: Connection[] }>('/web/codex')
      items = result.connections
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) disabled = true
      else error = 'Не удалось получить список подключений. Проверьте вход в панель.'
    } finally {
      loading = false
    }
  }

  async function revoke(id: string) {
    if (busy) return
    busy = true
    error = ''
    try {
      await api.post('/web/codex/' + encodeURIComponent(id) + '/revoke', {})
      items = items.filter(item => item.id !== id)
      selected = ''
    } catch {
      error = 'Не удалось подтвердить отзыв. Обновите список и проверьте подключение.'
    } finally {
      busy = false
    }
  }

  onMount(() => { void load() })
</script>

<svelte:head><title>Подключения Codex · UTBPanel</title></svelte:head>
<section aria-labelledby="connections-title">
  <h1 id="connections-title">Подключения Codex</h1>
  {#if disabled}
    <p>Прямой доступ MCP отключён на сервере. Его можно включить в настройках запуска панели.</p>
  {:else}
    <p>Доступ действует до 12 часов. Выход из браузера сохраняет подключение. Чтобы завершить его раньше, отзовите доступ здесь.</p>
    {#if error}
      <p class="danger" role="alert">{error}</p>
      <button onclick={load}>Обновить список</button>
    {/if}
    {#if loading}
      <p role="status">Загружаем подключения…</p>
    {:else if items.length === 0 && !error}
      <div class="empty" role="status">Нет активных подключений.</div>
    {:else}
      <div class="list">
        {#each items as item (item.id)}
          <article>
            <div>
              <strong>{item.role === 'manage' ? 'Просмотр и управление' : 'Только просмотр'}</strong>
              <p>Подключено {format(item.created_at)} · до {format(item.expires_at)}</p>
            </div>
            {#if selected === item.id}
              <div class="actions">
                <button disabled={busy} onclick={() => (selected = '')}>Отмена</button>
                <button class="danger" disabled={busy} onclick={() => revoke(item.id)}>Подтвердить отзыв</button>
              </div>
            {:else}
              <button disabled={busy} onclick={() => (selected = item.id)}>Отозвать</button>
            {/if}
          </article>
        {/each}
      </div>
    {/if}
    {#if !loading && !error}
      <div class="instructions">
        <h2>Подключить на этом компьютере</h2>
        <p>Один раз добавьте сервер из терминала. Когда откроется браузер, подтвердите вход ключом доступа.</p>
        <code>codex mcp add utbpanel_direct --url {location.origin}/codex/mcp</code>
        <p>Если окно входа не открылось или срок доступа истёк, выполните</p>
        <code>codex mcp login utbpanel_direct</code>
        <p class="detail">Набор действий зависит от вашей роли и режима MCP для каждой группы.</p>
      </div>
    {/if}
  {/if}
</section>

<style>
  section { max-width: 820px; margin: var(--s4) auto; display: grid; gap: var(--s4); min-width: 0; grid-template-columns: minmax(0, 1fr); }
  h1 { font-size: 22px; }
  p { margin: 0; color: #beb5c8; }
  .list, .empty, .instructions { background: var(--surface); border: var(--line); }
  .empty, article { padding: var(--s4); }
  article, .actions { display: flex; align-items: center; gap: var(--s3); flex-wrap: wrap; }
  article { justify-content: space-between; border-left: 2px solid var(--accent-hi); }
  article + article { border-top: var(--line); }
  article p { margin-top: var(--s1); font-size: var(--fs-s); }
  button { min-height: 36px; }
  .instructions { display: grid; gap: var(--s3); padding: var(--s4); grid-template-columns: minmax(0, 1fr); }
  h2 { color: var(--accent-text); }
  code { display: block; padding: var(--s3); background: var(--bg); border: var(--line); overflow-wrap: anywhere; user-select: all; }
  .detail { font-size: var(--fs-s); }
</style>
