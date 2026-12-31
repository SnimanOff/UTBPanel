#!/bin/sh
# Exercise the real deploy script in a disposable installation. No daemon,
# registry, SSH or real panel is used. CI can delegate config rendering only
# to the installed Docker Compose parser with --compose.
set -eu
root="$(cd "$(dirname "$0")/.." && pwd)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/utb-update.XXXXXXXX")"
case "$tmp" in /*/utb-update.????????|[A-Za-z]:[\\/]*[\\/]utb-update.????????) ;; *) exit 2 ;; esac
trap 'rm -rf "$tmp"' EXIT
if [ "${1:-}" = --compose ]; then
  REAL_DOCKER="$(command -v docker)"
  export REAL_DOCKER
else
  unset REAL_DOCKER
fi
cd "$tmp"
export PATH="$tmp:$PATH" COMPOSE_PROJECT_NAME=testpanel
unset COMPOSE_FILE CODEX_MCP IMAGE PANEL_VERSION DOMAIN WEB_PORT
cat > docker <<'EOF'
#!/bin/sh
set -eu
echo "$*" >> called
case "$*" in
  'compose config')
    if [ -n "${REAL_DOCKER:-}" ]; then exec "$REAL_DOCKER" compose config; fi
    # Like compose config, render inherited and explicitly merged env identically.
    sed '/^    environment:$/d; /^      <<: \*env$/d; /TGPANEL_CODEX_MCP:/d' docker-compose.yml
    if grep -q 'TGPANEL_CODEX_MCP:' docker-compose.yml; then
      printf '      TGPANEL_CODEX_MCP: "%s"\n' "$(sed -n 's/^CODEX_MCP=//p' .env)"
    fi
    if [ -f drift ] && grep -q '^CODEX_MCP=' .env; then echo '      extra: changed'; fi ;;
  'compose ps -q panel') echo panel_container ;;
  'inspect '*panel_container) if [ -f stale ]; then echo stale; else echo ghcr.io/snimanoff/utbpanel:0.4.0; fi ;;
  'compose exec -T panel printenv TGPANEL_DOMAIN') if [ ! -f nohost ]; then echo panel.example; fi ;;
  'compose exec -T panel printenv TGPANEL_WEB_LISTEN') echo :9443 ;;
  'compose exec -T panel printenv TGPANEL_CODEX_MCP') sed -n 's/^CODEX_MCP=//p' running ;;
  'compose up '*panel) echo restart >> restarts; if [ -f failstart ]; then rm failstart; exit 1; fi; cp .env running ;;
  'compose ps --services '*|'compose ps --format '*|pull*|images*|'image prune '*) : ;;
  *) echo unexpected-docker-command >&2; exit 31 ;;
esac
EOF
cat > curl <<'EOF'
#!/bin/sh
echo "curl $*" >> called
case "$*" in *--insecure*|*' -k '*|*' -k') exit 32 ;; esac
if [ -f unavailable ]; then printf 503
elif grep -q '^CODEX_MCP=true$' running; then printf 401
else printf 404; fi
EOF
printf '#!/bin/sh\nexit 0\n' > sleep
chmod +x docker curl sleep
cat > base <<'EOF'
IMAGE=ghcr.io/snimanoff/utbpanel
PANEL_VERSION=0.4.0
CORE_VERSION=0.3.1
EDGE_VERSION=0.2.0
DOMAIN=panel.example
PUBLIC_ADDR=panel.example
WEB_PORT=9443
OTHER_SETTING=sample
EOF
cat > override <<'EOF'
services:
  panel:
    ports: !override
      - "127.0.0.1:4141:443"
      - "${WEB_PORT:-9443}:${WEB_PORT:-9443}"
EOF
fresh() {
  cp base .env
  cp base running
  cp override docker-compose.override.yml
  # The previous official Compose file inherited the entire common environment.
  sed '/^    environment:$/,+2d' "$root/docker-compose.yml" > docker-compose.yml
  cp docker-compose.yml before
  : > called
  : > restarts
  rm -f drift unavailable nohost stale failstart
}
run() { sh "$root/deploy/update.sh" "$@" > output 2>&1; }
safe() {
  cmp override docker-compose.override.yml &&
  ! grep -Eq '^(pull|image prune|compose up .* (core|edge)|compose exec -T core)' called
}
unchanged() {
  cmp base .env && cmp before docker-compose.yml && safe
}
testNormalRelease() {
  fresh
  run 0.4.0 panel && cmp base .env && cmp before docker-compose.yml &&
  grep -q '^pull ' called && grep -qx 'compose up -d --no-deps panel' called
}
testWorkflowIsExplicit() {
  file="$root/.github/workflows/deploy.yml"
  grep -q 'inputs.operation' "$file" && grep -q 'default: update' "$file" &&
  grep -q 'codex-on' "$file" && grep -q 'codex-off' "$file" &&
  grep -q 'shell_quote "$OPERATION"' "$file" && grep -q 'refs/heads/main' "$file"
}
testOldCompose() {
  fresh
  run 0.4.0 panel codex-on && grep -qx CODEX_MCP=true .env &&
  cmp "$root/docker-compose.yml" docker-compose.yml &&
  sed '/^CODEX_MCP=/d' .env | cmp base - &&
  grep -q '^curl .*https://panel.example:9443/codex/mcp' called &&
  grep -q '^compose up -d --no-deps .*panel$' called &&
  [ "$(wc -l < restarts)" -eq 1 ] && safe
}
testRepeatAndDisable() {
  fresh
  cp "$root/docker-compose.yml" docker-compose.yml
  printf 'CODEX_MCP=true\n' >> .env
  cp .env running
  run 0.4.0 panel codex-on && [ ! -s restarts ] &&
  run 0.4.0 panel codex-off && grep -qx CODEX_MCP=false .env &&
  [ "$(grep -c '^CODEX_MCP=' .env)" -eq 1 ] && [ "$(wc -l < restarts)" -eq 1 ] &&
  cmp "$root/docker-compose.yml" docker-compose.yml && safe
}
testWrongVersion() {
  fresh
  ! run 0.5.0 panel codex-on && unchanged && [ ! -s restarts ]
}
testWrongService() {
  fresh
  ! run 0.4.0 panel,core codex-on && unchanged && [ ! -s called ]
}
testUnrecognisedConfiguration() {
  fresh
  sed 's/command: \["panel", "serve"\]/command: ["custom"]/' before > docker-compose.yml
  cp docker-compose.yml before
  ! run 0.4.0 panel codex-on && unchanged && [ ! -s restarts ]
}
testOnlyFlagMayChange() {
  fresh
  # Even a hidden override must not change any other setting when enabling.
  if [ -n "${REAL_DOCKER:-}" ]; then
    printf '    labels:\n      unexpected: "${CODEX_MCP:-unset}"\n' >> docker-compose.override.yml
    cp docker-compose.override.yml custom
    ! run 0.4.0 panel codex-on && cmp custom docker-compose.override.yml &&
    cmp base .env && cmp before docker-compose.yml && [ ! -s restarts ]
  else
    touch drift
    ! run 0.4.0 panel codex-on && unchanged && [ ! -s restarts ]
  fi
}
testFailedProbeRollsBack() {
  fresh
  touch unavailable
  ! run 0.4.0 panel codex-on && unchanged && [ "$(wc -l < restarts)" -eq 2 ]
}
testWrongRunningImage() {
  fresh
  touch stale
  ! run 0.4.0 panel codex-on && unchanged && [ ! -s restarts ]
}
testInvalidChoice() {
  fresh
  ! run 0.4.0 panel other && unchanged && [ ! -s called ]
}
testDuplicateSetting() {
  fresh
  printf 'CODEX_MCP=true\nCODEX_MCP=false\n' >> .env
  cp .env duplicate
  ! run 0.4.0 panel codex-on && cmp duplicate .env && cmp before docker-compose.yml &&
  safe && [ ! -s restarts ]
}
testUnusableDomain() {
  fresh
  touch nohost
  ! run 0.4.0 panel codex-on && unchanged && [ ! -s restarts ]
}
testFailedStartRollsBack() {
  fresh
  touch failstart
  ! run 0.4.0 panel codex-on && unchanged && [ "$(wc -l < restarts)" -eq 2 ]
}
testStreamedDeploy() {
  fresh
  sh -s -- 0.4.0 panel codex-on < "$root/deploy/update.sh" > output 2>&1 &&
  grep -qx CODEX_MCP=true running && cmp "$root/docker-compose.yml" docker-compose.yml &&
  grep -q '^compose up -d --no-deps --no-build --pull never panel$' called &&
  grep -q '^curl -q .*--resolve panel.example:9443:127.0.0.1 ' called && safe
}
failed=0
for t in testNormalRelease testWorkflowIsExplicit testOldCompose testRepeatAndDisable \
  testWrongVersion testWrongService testUnrecognisedConfiguration testOnlyFlagMayChange testFailedProbeRollsBack \
  testWrongRunningImage testInvalidChoice testDuplicateSetting testUnusableDomain testFailedStartRollsBack testStreamedDeploy; do
  if "$t"; then echo "PASS $t"; else echo "FAIL $t"; failed=1; fi
done
exit "$failed"
