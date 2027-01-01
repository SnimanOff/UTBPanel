<script lang="ts">
  import { link, router } from '../lib/router.svelte'
  import { live } from '../lib/live.svelte'
  import Feed from '../lib/ui/Feed.svelte'
  import { notifications } from '../lib/notifications.svelte'
  import { actions } from '../lib/actions.svelte'
  import PendingActions from '../lib/ui/PendingActions.svelte'
  import { fadeSlide } from '../lib/ui/motion'
  import NewBot from './NewBot.svelte'
  import { session } from '../lib/session.svelte'

  const all = [
    { href: '/', label: 'Главная', name: 'home' },
    { href: '/server', label: 'Сервер', name: 'server' },
    { href: '/audit', label: 'Аудит', name: 'audit' },
    { href: '/keys', label: 'Ключи', name: 'keys' },
    { href: '/access', label: 'Доступ', name: 'access', owner: true },
    { href: '/ai', label: 'Нейросети', name: 'ai' },
  ]
  // A person with some bots sees only the bots; "Доступ" is the owner's.
  const nav = $derived(session.limited ? all.slice(0, 1) : all.filter((n) => !n.owner || session.owner))
  let adding = $state(false)
  let feedOpen = $state(false)
  let bell = $state<HTMLButtonElement>()
  let addBtn = $state<HTMLButtonElement>()
  const s = $derived(live.server)
  const pct = (v?: number) => (v === undefined ? '—' : Math.round(v) + '%')
  const mbs = (v?: number) => (v === undefined ? '—' : (v / 1048576).toFixed(1))
  // The emoji and the counters are not a name on their own: a screen reader
  // would read "bell 3". The counts live in the label instead.
  const bellLabel = $derived(
    `Уведомления: непрочитанных ${notifications.unread}` +
      (actions.pending.length ? `, ждут подтверждения ${actions.pending.length}` : ''),
  )

  function closeFeed() {
    feedOpen = false
    bell?.focus()
  }

  function closeAdd() {
    adding = false
    queueMicrotask(() => addBtn?.focus())
  }
  // The bell shows how many AI requests wait for the owner.
  $effect(() => {
    if (session.owner) return actions.start()
  })
</script>

<svelte:window onkeydown={(e) => e.key === 'Escape' && feedOpen && !adding && closeFeed()} />

<header class:phoneOwner={session.web && session.owner}>
  <a class="logo mono" href="/" use:link>TG PANEL</a>
  {#if session.web && session.owner}<span class="owner">Владелец</span>{/if}
  <div class="grow">
    {#if !session.limited}
      <a class="metrics num" href="/server" use:link title="Сервер">
        CPU {pct(s?.cpu)} · RAM {pct(s?.ram)} · диск {pct(s?.disk)} · ↓{mbs(s?.rx)} ↑{mbs(s?.tx)} МБ/с · {s?.ups ?? '—'} апд/с
      </a>
    {/if}
    <nav>
      {#each nav as n}
        <a href={n.href} use:link class:active={router.route.name === n.name} aria-current={router.route.name === n.name ? 'page' : undefined}>{n.label}</a>
      {/each}
      {#if session.web}
        <a href="/codex" use:link class:active={router.route.name === 'codex'} aria-current={router.route.name === 'codex' ? 'page' : undefined}>Codex</a>
      {/if}
    </nav>
  </div>
  <div class="right">
    {#if !session.limited}
      <button
        class="bell"
        class:has={notifications.unread > 0}
        aria-expanded={feedOpen}
        aria-controls="notif-feed"
        aria-label={bellLabel}
        bind:this={bell}
        onclick={() => (feedOpen = !feedOpen)}
        title="Уведомления"
      >
        <span aria-hidden="true">🔔</span>
        {#key notifications.latestUnreadId}
          <span class="num" class:arrived={notifications.latestUnreadId !== undefined}>{notifications.unread}</span>
        {/key}
        {#if actions.pending.length}<span class="num ask" aria-hidden="true" title="Нейросеть ждёт подтверждения">· {actions.pending.length}?</span>{/if}
      </button>
      <!-- A new notification is announced from here: the counter above is
           re-created for the pulse, and a live region must already exist. -->
      <span class="sr" role="status" aria-live="polite" aria-atomic="true">{notifications.announce}</span>
      <button class="primary" bind:this={addBtn} onclick={() => (adding = true)}>+ Бот</button>
    {/if}
    {#if session.web}<button onclick={() => session.logout()} title={session.name}>Выйти</button>{/if}
    {#if session.version}
      <span class="ver num" title={session.commit && session.commit !== 'none' ? `коммит ${session.commit}` : 'версия панели'}>
        {session.version}
      </span>
    {/if}
  </div>
  {#if feedOpen}
    <div
      class="feed"
      id="notif-feed"
      role="region"
      aria-label="Уведомления"
      transition:fadeSlide={{ y: -6 }}
    >
      <PendingActions />
      {#if notifications.unread}<button class="readall" onclick={() => notifications.readAll()}>прочитать все</button>{/if}
      <Feed
        items={notifications.items}
        onopen={(i) => {
          notifications.read(i.id)
          feedOpen = false
          if (i.href) router.go(i.href)
        }}
      />
    </div>
  {/if}
</header>

{#if adding}<NewBot onclose={closeAdd} />{/if}

<style>
  .ask {
    color: var(--warn);
  }
  header {
    position: relative;
    display: flex;
    align-items: center;
    gap: var(--s5);
    padding: var(--s2) var(--s5);
    border-bottom: var(--line);
    background: var(--surface);
  }
  .logo {
    font-size: var(--fs-m);
    letter-spacing: 0.12em;
    border: 1px solid var(--accent);
    padding: 2px var(--s2);
    white-space: nowrap;
  }
  .owner {
    color: var(--accent-text);
    font-size: var(--fs-s);
  }
  .grow {
    flex: 1 1 auto;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .metrics {
    color: var(--muted);
    font-size: var(--fs-s);
  }
  .metrics:hover {
    color: var(--text);
  }
  nav {
    display: flex;
    gap: var(--s4);
  }
  nav a {
    color: var(--muted);
    border-bottom: 1px solid transparent;
    transition: color var(--motion-fast) var(--motion-ease), border-color var(--motion-fast) var(--motion-ease);
  }
  nav a:hover,
  nav a.active {
    color: var(--text);
    border-bottom-color: var(--accent);
  }
  .right {
    display: flex;
    align-items: center;
    gap: var(--s2);
  }
  .right button {
    flex: none;
    white-space: nowrap;
  }
  .ver {
    color: var(--muted);
    font-size: var(--fs-s);
    white-space: nowrap;
  }
  .bell.has {
    border-color: var(--danger);
  }
  /* Visible to screen readers only. */
  .sr {
    position: absolute;
    width: 1px;
    height: 1px;
    overflow: hidden;
    clip-path: inset(50%);
    white-space: nowrap;
  }
  @media (prefers-reduced-motion: no-preference) {
    .arrived {
      display: inline-block;
      animation: arrive 260ms var(--motion-ease);
    }
    @keyframes arrive {
      40% { transform: scale(1.25); }
    }
  }
  .readall {
    width: 100%;
    border: none;
    border-bottom: var(--line);
    font-size: var(--fs-s);
  }
  .feed {
    position: absolute;
    right: var(--s5);
    top: 100%;
    width: min(380px, calc(100vw - 2 * var(--s3)));
    background: var(--surface);
    border: var(--line);
    z-index: 5;
  }
  /* Phones: the navigation goes to its own scrolling line under the logo
     and the buttons. */
  @media (max-width: 900px) {
    header {
      flex-wrap: wrap;
      gap: var(--s2) var(--s3);
      padding: var(--s2) var(--s3);
    }
    .grow {
      order: 3;
      flex-basis: 100%;
      min-width: 0;
    }
    .right {
      margin-left: auto;
      flex-wrap: wrap;
      max-width: 100%;
    }
    nav {
      overflow-x: auto;
      white-space: nowrap;
      padding-bottom: 2px;
    }
    nav a {
      display: inline-flex;
      align-items: center;
      padding: var(--s1) 0;
    }
    .metrics {
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    }
    .feed {
      right: var(--s3);
    }
  }
  .phoneOwner nav {
    flex-wrap: wrap;
    row-gap: 0;
  }
  @media (max-width: 700px) {
    .right {
      gap: var(--s1);
    }
    .right button {
      padding-inline: var(--s2);
    }
    nav a {
      min-height: 40px;
    }
  }
</style>
