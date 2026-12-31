#!/bin/sh
# Updates a running installation to a published image version. Runs on the
# server, in the directory with docker-compose.yml and .env:
#
#   ssh server 'sh -s -- 1.2.3 [panel,core,edge]' < deploy/update.sh
#
# The deploy workflow sends it this way, so the server's own checkout may be
# older than the script.
#
# - panel: the container is recreated; bots keep running.
# - core: swapped in place with `core upgrade`, bots keep running; when the
#   old core cannot do that, the container is recreated (a short pause for
#   bots, updates wait at the edge).
# - edge: recreated only when asked for, Telegram retries what it missed.
#
# .env gets the new *_VERSION, and a copy of the previous .env is kept.
set -eu
umask 077

version="${1:?usage: update.sh <version> [services]}"
version="${version#v}"
services="${2:-panel,core}"

[ -f docker-compose.yml ] && [ -f .env ] || {
  echo "update: run in the directory with docker-compose.yml and .env (now $(pwd))" >&2
  exit 1
}

dc() { docker compose "$@"; }
log() { echo "update: $*"; }

# The published image. An installation built on the server has a local name
# in IMAGE (e.g. "utbpanel"); it is switched to the registry here.
image="${UPDATE_IMAGE:-ghcr.io/snimanoff/utbpanel}"
was="$(sed -n 's/^IMAGE=//p' .env | tail -n 1)"

setenv() { # NAME VALUE
  if grep -q "^$1=" .env; then
    sed -i "s|^$1=.*|$1=$2|" .env
  else
    printf '%s=%s\n' "$1" "$2" >> .env
  fi
}

has() { case ",$services," in *",$1,"*) return 0 ;; *) return 1 ;; esac; }

# A separate, explicit operation for an already installed version. A tag
# release must never silently opt a server into a new authentication method.
abort() { echo "update: $*" >&2; exit 1; }

panel_up() { dc up -d --no-deps --no-build --pull never panel >/dev/null 2>&1; }

restore_codex() {
  result=$?
  trap - EXIT HUP INT TERM
  if [ "$result" -ne 0 ] && [ "$edited" = yes ]; then
    log "restoring previous Codex settings"
    cp -p "$scratch/env" .env && cp -p "$scratch/compose" docker-compose.yml ||
      abort "could not restore settings; keep $scratch for recovery"
    if [ "$restarted" = yes ]; then
      panel_up || abort "settings restored but panel restart failed; keep $scratch"
    fi
  fi
  rm -f "$scratch"/env "$scratch"/compose "$scratch"/before "$scratch"/after "$scratch"/config
  rmdir "$scratch"
  exit "$result"
}

probe_codex() {
  # Resolve only the web listener locally, with normal HTTPS verification and
  # the public Host/SNI. Never send a credential or follow a redirect.
  code="$(curl -q -s --noproxy '*' --max-time 4 --resolve "$domain:$port:127.0.0.1" \
    -o /dev/null -w '%{http_code}' "https://$domain:$port/codex/mcp")" || return 1
  [ "$code" = "$expected" ] &&
    [ "$(dc exec -T panel printenv TGPANEL_CODEX_MCP 2>/dev/null)" = "$flag" ]
}

change_codex() {
  [ "$services" = panel ] || abort "select panel alone for Codex settings"
  [ ! -L .env ] && [ ! -L docker-compose.yml ] && [ -z "${CODEX_MCP+x}" ] ||
    abort "expected regular settings files without an exported CODEX_MCP"
  [ "$(sed -n 's/^PANEL_VERSION=//p' .env)" = "$version" ] || abort "panel version mismatch"
  cid="$(dc ps -q panel 2>/dev/null)"
  [ -n "$cid" ] && [ "$(docker inspect -f '{{.Config.Image}}' "$cid" 2>/dev/null)" = "$image:$version" ] ||
    abort "running panel image does not match the requested release"
  command -v curl >/dev/null || abort "curl is required for the HTTPS check"
  domain="$(dc exec -T panel printenv TGPANEL_DOMAIN 2>/dev/null)"
  listen="$(dc exec -T panel printenv TGPANEL_WEB_LISTEN 2>/dev/null)"
  port="${listen#:}"
  case "$domain" in ''|[!A-Za-z0-9]*|*[!A-Za-z0-9.-]*) abort "invalid web domain" ;; esac
  case "$port" in ''|*[!0-9]*) abort "invalid web port" ;; esac
  [ "$listen" = ":$port" ] && [ "$port" -ge 1 ] && [ "$port" -le 65535 ] || abort "invalid web listener"
  [ "$(grep -Ec '^[[:space:]]*(export[[:space:]]+)?CODEX_MCP[[:space:]]*=' .env || :)" -le 1 ] ||
    abort "duplicate CODEX_MCP"
  if grep -Eq '^[[:space:]]*(export[[:space:]]+)?CODEX_MCP[[:space:]]*=' .env; then
    grep -Eq '^CODEX_MCP=(true|false)$' .env || abort "custom CODEX_MCP syntax"
  fi
  scratch="$(mktemp -d ./.utb-codex.XXXXXXXX)"
  edited=no
  restarted=no
  trap restore_codex EXIT
  trap 'exit 1' HUP INT TERM
  cp -p .env "$scratch/env"
  cp -p docker-compose.yml "$scratch/compose"
  dc config > "$scratch/config" 2>/dev/null || abort "invalid Compose configuration"
  sed '/^ *TGPANEL_CODEX_MCP: /d' "$scratch/config" > "$scratch/before"
  edited=yes
  if ! grep -q 'TGPANEL_CODEX_MCP:' docker-compose.yml; then
    # Only update the exact former panel stanza. Leave custom overrides alone.
    [ "$(grep -Fxc '    command: ["panel", "serve"]' docker-compose.yml || :)" = 1 ] ||
      abort "unrecognized panel configuration"
    sed '/^    command: \["panel", "serve"\]$/a\
    environment:\
      <<: *env\
      TGPANEL_CODEX_MCP: ${CODEX_MCP:-false}' "$scratch/compose" > docker-compose.yml
  fi
  if [ -n "$(tail -c 1 .env)" ]; then printf '\n' >> .env; fi
  setenv CODEX_MCP "$flag"
  dc config > "$scratch/config" 2>/dev/null || abort "invalid Codex configuration"
  sed '/^ *TGPANEL_CODEX_MCP: /d' "$scratch/config" > "$scratch/after"
  cmp -s "$scratch/before" "$scratch/after" || abort "settings outside Codex would change"
  [ "$(grep -Ec '^ *TGPANEL_CODEX_MCP: ' "$scratch/config" || :)" = 1 ] &&
    grep -Eq "^ *TGPANEL_CODEX_MCP: \"?$flag\"?$" "$scratch/config" || abort "Codex setting is overridden"
  if ! probe_codex; then
    restarted=yes
    panel_up || abort "panel startup failed"
    retries=15
    until probe_codex; do
      retries=$((retries - 1))
      [ "$retries" -gt 0 ] || abort "HTTPS check failed"
      sleep 1
    done
  fi
  log "verified panel $version over HTTPS, CODEX_MCP=$flag"
}

operation="${3:-update}"
case "$operation" in
  update) ;;
  codex-on|codex-off)
    if [ "$operation" = codex-on ]; then flag=true; expected=401; else flag=false; expected=404; fi
    change_codex </dev/null
    exit 0 ;;
  *) abort "unknown operation" ;;
esac

cp .env ".env.before-$version"
log "pulling $image:$version"
docker pull -q "$image:$version" >/dev/null

if [ "$was" != "$image" ]; then
  # IMAGE is shared by all three services. Services not updated now get the
  # same version too, so whenever compose recreates them it finds the image
  # in the registry instead of a local tag.
  log "IMAGE ${was:-<default>} → $image"
  setenv IMAGE "$image"
  for v in PANEL_VERSION CORE_VERSION EDGE_VERSION; do setenv "$v" "$version"; done
fi

if has panel; then
  setenv PANEL_VERSION "$version"
  dc up -d --no-deps panel
  log "panel → $version"
fi

if has core; then
  tmp="$(mktemp)"
  cid="$(docker create "$image:$version")"
  docker cp "$cid:/usr/local/bin/core" "$tmp" >/dev/null
  docker rm "$cid" >/dev/null
  if dc exec -T core core upgrade < "$tmp"; then
    # The container keeps running the new binary; the next recreation takes
    # the same version from the image.
    setenv CORE_VERSION "$version"
    log "core → $version (in place, bots kept running)"
  else
    log "core upgrade in place failed, recreating the container"
    setenv CORE_VERSION "$version"
    dc up -d --no-deps core
    log "core → $version (recreated)"
  fi
  rm -f "$tmp"
fi

if has edge; then
  setenv EDGE_VERSION "$version"
  dc up -d --no-deps edge
  log "edge → $version"
fi

# Every service must be up after the update.
sleep 5
down="$(dc ps --services --status exited --status dead --status restarting 2>/dev/null || true)"
dc ps --format '{{.Service}}\t{{.Image}}\t{{.Status}}'
if [ -n "$down" ]; then
  echo "update: not running: $down (previous settings: .env.before-$version)" >&2
  exit 1
fi

# Old images of the panel are not needed: each one is ~190 MB and every
# update leaves one more. Kept: the versions in .env (compose recreates
# services from them) and images of running containers (a core upgraded in
# place still runs from its old image; docker refuses to remove those).
keep=" $(sed -n 's/^\(PANEL\|CORE\|EDGE\)_VERSION=//p' .env | tr '\n' ' ') "
docker images "$image" --format '{{.Tag}}' | while read -r tag; do
  case "$keep" in *" $tag "*) continue ;; esac
  if docker rmi "$image:$tag" >/dev/null 2>&1; then log "removed old image $image:$tag"; fi
done || true
docker image prune -f >/dev/null 2>&1 || true
log "done"
