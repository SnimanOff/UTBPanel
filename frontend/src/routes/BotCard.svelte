<script lang="ts">
  // Bot card: status, name (click to rename in place), @username, uptime,
  // version, panics badge, live mini chart, users; ▶/■ is one button by
  // status (stop by holding), ↻ restart and maintenance. Red border on a problem.
  import { api, errorText, type BotView } from '../lib/api/client'
  import { store } from '../lib/api/stores.svelte'
  import { notifications } from '../lib/notifications.svelte'
  import { compact, uptime } from '../lib/format'
  import { live } from '../lib/live.svelte'
  import { session } from '../lib/session.svelte'
  import { router } from '../lib/router.svelte'
  import HoldButton from '../lib/ui/HoldButton.svelte'
  import MaintenanceButton from '../lib/ui/MaintenanceButton.svelte'
  import Spark from '../lib/ui/Spark.svelte'
  import StatusSquare, { stateTitles } from '../lib/ui/StatusSquare.svelte'

  let { bot }: { bot: BotView & { panics_24h?: number; users?: number } } = $props()
  let editing = $state(false)
  let name = $state('')
  let busy = $state(false)
  let error = $state('')

  const canManage = $derived(session.scope?.role !== 'view')
  const running = $derived(bot.state === 'running' || bot.state === 'paused')
  const problem = $derived(bot.state === 'crashed' || bot.state === 'error' || !!error || notifications.hasProblem(bot.id))
  const l = $derived(live.bots[bot.id])

  async function act(op: string) {
    busy = true
    error = ''
    try {
      await api.post(`/api/bots/${bot.id}/${op}`)
    } catch (e) {
      error = errorText(e)
    } finally {
      await store.refresh(bot.id)
      busy = false
    }
  }

  function startRename(e: Event) {
    e.stopPropagation()
    name = bot.name
    editing = true
  }

  async function rename() {
    editing = false
    if (!name.trim() || name === bot.name) return
    try {
      await api.patch(`/api/bots/${bot.id}`, { name: name.trim() })
      store.refresh(bot.id)
    } catch (e) {
      error = errorText(e)
    }
  }

  function open(e: MouseEvent | KeyboardEvent) {
    if ((e.target as HTMLElement).closest('button, input')) return
    router.go(`/bots/${bot.id}`)
  }
</script>

<div class="card" class:problem role="link" tabindex="0" onclick={open} onkeydown={(e) => e.key === 'Enter' && open(e)}>
  <div class="identity">
    <StatusSquare state={bot.state} />
    {#if editing}
      <!-- svelte-ignore a11y_autofocus -->
      <input class="rename" aria-label="Имя бота" bind:value={name} autofocus onblur={rename} onkeydown={(e) => e.key === 'Enter' && rename()} />
    {:else if canManage}
      <button class="name" title="Переименовать" onclick={startRename}>{bot.name}</button>
    {:else}
      <span class="name">{bot.name}</span>
    {/if}
    <span class="muted user">@{bot.username}</span>
  </div>
  <div class="row muted small">
    {#if bot.status?.running}
      <span class="num">{uptime(bot.status.started)}</span>
    {:else}
      <span class="state" class:bad={bot.state === 'crashed' || bot.state === 'error'}>{stateTitles[bot.state] ?? bot.state}</span>
    {/if}
    <span class="num">{bot.version || 'нет версии'}</span>
    {#if bot.maintenance}<span class="maint">{bot.maintenance}</span>{/if}
    {#if bot.canary}<span class="canary">{bot.canary}</span>{/if}
    {#if store.panics[String(bot.id)]}<span class="panics" title="паник за сутки">⚠ {store.panics[String(bot.id)]}</span>{/if}
    {#if (bot.panics_24h ?? 0) > 0}<span class="panics" title="Паники за 24 ч">⚠ {bot.panics_24h}</span>{/if}
  </div>
  <div class="row small">
    <Spark values={l?.history ?? []} />
    <span class="num muted">{l ? l.ups.toFixed(1) : '0'} апд/с</span>
    {#if bot.users !== undefined}<span class="num muted">{compact(bot.users)} польз</span>{/if}
  </div>
  {#if canManage}
    <div class="row buttons">
      {#if running}
        <HoldButton disabled={busy} onconfirm={() => act('stop')} title="Стоп — удерживайте" label="Стоп — удерживайте">■</HoldButton>
      {:else}
        <button disabled={busy} onclick={() => act('start')} title="Старт" aria-label="Старт">▶</button>
      {/if}
      <button disabled={busy || !running} onclick={() => act('restart')} title="Рестарт" aria-label="Рестарт">↻</button>
      <MaintenanceButton {bot} disabled={busy} onaction={act} />
    </div>
  {/if}
  {#if error}<div class="danger small err">{error}</div>{/if}
</div>

<style>
  .state.bad {
    color: var(--danger-text);
  }
  .card {
    background: var(--surface);
    border: var(--line);
    padding: var(--s3);
    display: flex;
    flex-direction: column;
    gap: var(--s2);
    cursor: pointer;
    transition: border-color var(--motion-fast) var(--motion-ease);
  }
  .card:hover,
  .card:focus-visible {
    border-color: var(--accent);
  }
  .card.problem {
    border-color: var(--danger);
  }
  /* A card with a problem answers the pointer and the keyboard too; the dark
     red would drop under 3:1 on the raised surface, the text one holds. */
  .card.problem:hover,
  .card.problem:focus-visible {
    border-color: var(--danger-text);
  }
  .row {
    display: flex;
    align-items: center;
    gap: var(--s2);
    flex-wrap: wrap;
  }
  .identity {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    align-items: center;
    column-gap: var(--s2);
    overflow-wrap: anywhere;
  }
  .small {
    font-size: var(--fs-s);
  }
  .name {
    border: none;
    background: none;
    padding: 0;
    min-height: 24px;
    text-align: left;
    justify-self: start;
    max-width: 100%;
    font-weight: 500;
  }
  button.name {
    cursor: text;
  }
  .rename {
    min-height: 22px;
    padding: 0 var(--s1);
    width: 160px;
    max-width: 100%;
  }
  .user {
    grid-column: 2;
  }
  .panics {
    color: var(--danger-text);
    margin-left: auto;
  }
  .canary {
    color: var(--accent-text);
  }
  .maint {
    color: var(--warn);
  }
  .buttons :global(button) {
    min-width: 34px;
  }
  .buttons {
    margin-top: auto;
  }
  .err {
    white-space: pre-wrap;
  }
  /* Phones: card buttons big enough for a finger. */
  @media (max-width: 700px) {
    .name {
      min-height: 40px;
    }
    .buttons :global(button) {
      min-width: 44px;
    }
  }
</style>
