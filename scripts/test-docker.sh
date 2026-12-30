#!/usr/bin/env bash
# Shell-only deployment simulation. Never contact Docker, registry, mounts or PostgreSQL.
set -euo pipefail
cd "$(dirname "$0")/.."
source docker/dockerrun.sh
digest=$(printf '%064d' 1)
fixture() {
  printf '%s\n' "IMAGE=registry.bhashini.ai/readium@sha256:$digest" "WRITER=writer.example.org" \
    "SIGNER_SHA256=$digest" "PROFILE=basic-test" "CONFIG=v1"
}
read_release <(fixture)
[[ $secrets == /etc/jnanavahini/readium/v1 ]]
for line in 'IMAGE=bad' 'UNKNOWN=value' 'CONFIG=../unsafe'; do
  if (read_release <(fixture; echo "$line")) 2>/dev/null; then exit 1; fi
done
if (read_release <(fixture | sed 's/@sha256:.*/:latest/')) 2>/dev/null; then exit 1; fi
if (read_release <(fixture | grep -v PROFILE)) 2>/dev/null; then exit 1; fi

log=$(mktemp)
trap 'rm -- "$log"' EXIT
build() (
  git() {
    case $1 in
      status) ;;
      rev-parse) echo test-revision ;;
      archive)
        [[ $* == *'go.mod go.sum docker/readium.Dockerfile :(glob)**/*.go'* ]]
        printf 'tracked sources' ;;
      *) return 2 ;;
    esac
  }
  docker() {
    printf '%s\n' "$*" >> "$log"
    if [[ $1 == build ]]; then
      [[ $(cat) == 'tracked sources' ]]
    else
      [[ $1 == push ]]
    fi
  }
  source docker/dockerbuild.sh
)
build
grep -q '^build --platform linux/amd64 .* -t registry.bhashini.ai/readium:test-revision -$' "$log"
if grep -q '^push' "$log"; then exit 1; fi
build --publish
grep -q '^push registry.bhashini.ai/readium:test-revision$' "$log"

sleep() { :; }
docker() {
  printf '%s\n' "$*" >> "$log"
  case "$1 $2" in
    'pull --platform'|'network create'|'stop '*|'rename '*|'exec '*) ;;
    'run --rm') [[ $scenario != bad_config || $* != *lcpserver* ]] ;;
    'network ls') echo readium-books ;;
    'network inspect') echo bridge:1 ;;
    'container ls')
      if [[ $scenario != new ]]; then printf 'lcpserver\nlsdserver\n'; fi
      if [[ $scenario == retained ]]; then echo lcpserver.previous; fi ;;
    'container inspect')
      local svc=lsd
      if [[ $5 == *lcp* ]]; then svc=lcp; fi
      case $4 in
        *service*) if [[ $scenario != foreign ]]; then echo "$svc"; fi ;;
        *release*) echo "$release" ;;
        *Image*) echo "$IMAGE" ;;
        *Health*)
          if [[ $scenario == unhealthy ]] && grep -q '^start new-lcp' "$log" && ! grep -q '^start old-lcp' "$log"; then
            echo unhealthy
          else
            echo healthy
          fi ;;
        *Id*) echo "old-$svc" ;;
        *Name*) echo "/${svc}server.previous" ;;
        *) return 2 ;;
      esac ;;
    'create --pull') echo "new-${5%server}" ;;
    'start '*) [[ $scenario != failure || $2 != new-lcp ]] ;;
    *) echo "Unexpected command $1" >&2; return 2 ;;
  esac
}

run_case() {
  scenario=$1
  : > "$log"
  set +e
  (set -e; preflight; activate "$2") >/dev/null 2>&1
  local code=$?
  set -e
  if [[ $3 == pass ]]; then
    [[ $code == 0 ]] || die "Failed scenario $scenario"
  else
    [[ $code != 0 ]] || die "Unexpected success for $scenario"
  fi
}

run_case new install pass
[[ $(grep -c '^run --rm' "$log") == 2 ]]
[[ $(grep -c '^create .*--read-only .*--cap-drop ALL' "$log") == 2 ]]
grep -q '^create .*127.0.0.1:8989:8989 .*dst=/data2/books/publications,readonly' "$log"
grep -q '^create .*127.0.0.1:8990:8990 .*READIUM_LSD_DATABASE_FILE=' "$log"
if grep '^create .*--name lsdserver ' "$log" | grep -Eq '/data2|SIGNER|/lcp/|peer-htpasswd'; then exit 1; fi
if grep -Eq '^stop |^rm |^rename |--privileged|postgresql://' "$log"; then exit 1; fi
for scenario in foreign retained bad_config; do
  run_case "$scenario" replace-drained fail
  if grep -Eq '^(stop|rename|create|start) ' "$log"; then exit 1; fi
done
run_case occupied install fail
if grep -Eq '^(stop|rename|create|start) ' "$log"; then exit 1; fi
run_case upgrade replace-drained pass
grep -q '^rename old-lcp lcpserver.previous$' "$log"
grep -q '^rename old-lsd lsdserver.previous$' "$log"
for scenario in failure unhealthy; do
  run_case "$scenario" replace-drained fail
  for svc in lcp lsd; do
    grep -q "^rename new-$svc ${svc}server.failed." "$log"
    grep -q "^rename old-$svc ${svc}server$" "$log"
    grep -q "^start old-$svc$" "$log"
  done
done
echo "Readium deployment simulation passed"
