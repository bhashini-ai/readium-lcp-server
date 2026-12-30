#!/usr/bin/env bash
# One local host at a time. Never contact a remote Docker daemon or source a release file.
set -euo pipefail
unset DOCKER_CONTEXT
export DOCKER_HOST=unix:///var/run/docker.sock
network=readium-books
store=/data2/books/publications
owner=ai.bhashini.readium
services=(lsd lcp)

die() { echo "STOP: $*" >&2; exit 1; }

read_release() {
  local line key value
  unset IMAGE WRITER SIGNER_SHA256 PROFILE CONFIG
  while IFS= read -r line || [[ -n $line ]]; do
    case "$line" in
      ''|'#'*) continue ;;
      IMAGE=*|WRITER=*|SIGNER_SHA256=*|PROFILE=*|CONFIG=*) ;;
      *) die "Invalid release entry" ;;
    esac
    key=${line%%=*}
    value=${line#*=}
    [[ -z ${!key+x} ]] || die "Duplicate release entry: $key"
    printf -v "$key" '%s' "$value"
  done < "$1"
  [[ ${IMAGE:-} =~ ^registry\.bhashini\.ai/readium@sha256:[a-f0-9]{64}$ ]] || die "Expected a pinned Readium manifest"
  [[ ${WRITER:-} =~ ^[a-zA-Z0-9][a-zA-Z0-9.-]*$ ]] || die "Invalid writer name"
  [[ ${SIGNER_SHA256:-} =~ ^[a-f0-9]{64}$ ]] || die "Missing approved signing fingerprint"
  [[ ${PROFILE:-} == basic-test || ${PROFILE:-} == 1.0 ]] || die "Explicit profile required"
  [[ ${CONFIG:-} =~ ^[a-zA-Z0-9_-]+$ ]] || die "Invalid configuration version"
  secrets=/etc/jnanavahini/readium/$CONFIG
  release="$IMAGE:$WRITER:$SIGNER_SHA256:$PROFILE:$CONFIG"
}

check_host() {
  case "$(hostname -s)" in bhashini-ai-1|bhashini-ai-2) ;; *) die "Unsupported host" ;; esac
  mountpoint -q /data2 || die "/data2 is not mounted"
  [[ -d $store && $(realpath -e "$store") == "$store" ]] || die "Missing or redirected publication store"
  exec 9</data2/books
  flock -n 9 || die "Another Readium operation is running"
  local svc
  for svc in "${services[@]}"; do
    [[ -d $secrets/$svc && $(realpath -e "$secrets/$svc") == "$secrets/$svc" ]] ||
      die "Missing or redirected $svc configuration"
    [[ -f $secrets/$svc/htpasswd && ! -L $secrets/$svc/htpasswd ]] || die "Missing $svc htpasswd"
  done
}

# Do not use -v: Docker must fail rather than creating an empty source.
container_args() {
  local svc=$1 variable=READIUM_LSD_DATABASE_FILE
  if [[ $svc == lcp ]]; then variable=READIUM_LCP_DATABASE_FILE; fi
  port=8990
  args=(--user 10001:10001 --read-only --cap-drop ALL --security-opt no-new-privileges
    --pids-limit 128 --tmpfs /tmp:rw,nosuid,nodev,noexec,size=32m
    --env "$variable=/run/readium/database.url"
    --env "READIUM_WRITER=$WRITER"
    --mount "type=bind,src=$secrets/$svc,dst=/run/readium,readonly")
  if [[ $svc == lcp ]]; then
    port=8989
    args+=(--env "READIUM_SIGNER_SHA256=$SIGNER_SHA256" --env "READIUM_PROFILE=$PROFILE"
      --mount "type=bind,src=$store,dst=$store,readonly")
  fi
}

preflight() {
  local svc other
  docker pull --platform linux/amd64 "$IMAGE"
  for svc in "${services[@]}"; do
    echo "Checking $svc configuration and PostgreSQL writer"
    container_args "$svc"
    other=lcp
    if [[ $svc == lcp ]]; then other=lsd; fi
    docker run --rm --pull never "${args[@]}" \
      --mount "type=bind,src=$secrets/$other/htpasswd,dst=/run/peer-htpasswd,readonly" \
      "$IMAGE" "/app/${svc}server" check
  done
}

inspect() { docker container inspect --format "$2" "$1"; }
managed() {
  [[ $(inspect "$1" "{{index .Config.Labels \"$owner.service\"}}") == "$2" ]]
}

verify() {
  local svc name
  for svc in "${services[@]}"; do
    name=${svc}server
    managed "$name" "$svc" || return 1
    [[ $(inspect "$name" '{{.State.Health.Status}}') == healthy ]] || return 1
    if [[ $1 == release ]]; then
      [[ $(inspect "$name" '{{.Config.Image}}') == "$IMAGE" ]] || return 1
      [[ $(inspect "$name" "{{index .Config.Labels \"$owner.release\"}}") == "$release" ]] || return 1
    fi
    docker exec "$name" "/app/$name" peer || return 1
    echo "$name: healthy; authenticated callback verified"
  done
}

wait_ready() {
  local i
  for ((i=0; i<30; i++)); do
    if verify "$1"; then return 0; fi
    sleep 2
  done
  return 1
}

# Only touch IDs captured by this invocation, never unrelated named containers.
previous_lcp= previous_lsd= created_lcp= created_lsd=
recover() {
  local rc=$? svc id slot
  trap - EXIT INT TERM
  echo "Activation interrupted. Keep this host out of routing." >&2
  for svc in "${services[@]}"; do
    slot=created_$svc
    id=${!slot}
    if [[ -n $id ]]; then
      docker stop "$id"
      docker rename "$id" "${svc}server.failed.${id:0:12}"
    fi
  done
  for svc in "${services[@]}"; do
    slot=previous_$svc
    id=${!slot}
    if [[ -n $id ]]; then
      if [[ $(inspect "$id" '{{.Name}}') != "/${svc}server" ]]; then
        docker rename "$id" "${svc}server"
      fi
      docker start "$id"
    fi
  done
  if [[ -n $previous_lcp ]]; then
    wait_ready previous || die "Previous pair needs manual recovery"
    echo "Previous pair restored. Verify before routing." >&2
  fi
  exit "$rc"
}

activate() {
  local mode=$1 names svc name id networks slot
  names=$(docker container ls -a --format '{{.Names}}')
  for svc in "${services[@]}"; do
    name=${svc}server
    if [[ $mode == install ]]; then
      ! grep -Fxq "$name" <<<"$names" || die "$name already exists"
    else
      id=$(inspect "$name" '{{.Id}}')
      managed "$id" "$svc" || die "Not a managed $name"
      ! grep -Fxq "$name.previous" <<<"$names" || die "Retained rollback exists: $name.previous"
      printf -v "previous_$svc" '%s' "$id"
    fi
  done
  if [[ $mode == replace-drained ]]; then
    verify previous || die "Current pair is not healthy"
  fi
  networks=$(docker network ls --format '{{.Name}}')
  if ! grep -Fxq "$network" <<<"$networks"; then
    docker network create --driver bridge --label "$owner.network=1" "$network"
  fi
  [[ $(docker network inspect --format "{{.Driver}}:{{index .Labels \"$owner.network\"}}" "$network") == bridge:1 ]] ||
    die "Unexpected network owner or driver"

  trap recover EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  if [[ $mode == replace-drained ]]; then
    for svc in "${services[@]}"; do
      slot=previous_$svc
      docker stop "${!slot}"
      docker rename "${!slot}" "${svc}server.previous"
    done
  fi
  for svc in "${services[@]}"; do
    name=${svc}server
    container_args "$svc"
    id=$(docker create --pull never --name "$name" --network "$network" --network-alias "$svc" \
      --label "$owner.service=$svc" --label "$owner.release=$release" \
      --publish "127.0.0.1:$port:$port" --restart unless-stopped \
      --health-cmd "/app/$name health" --health-interval 10s --health-timeout 7s --health-retries 3 \
      "${args[@]}" "$IMAGE" "/app/$name" serve)
    printf -v "created_$svc" '%s' "$id"
    docker start "$id"
  done
  wait_ready release || die "New Readium pair failed verification"
  trap - EXIT INT TERM
}

main() {
  [[ $# == 2 && -f $2 && -r $2 ]] || die "Usage: bash docker/dockerrun.sh check|install|verify|replace-drained RELEASE_FILE"
  case $1 in check|install|verify|replace-drained) ;; *) die "Unknown command" ;; esac
  read_release "$2"
  check_host
  if [[ $1 == verify ]]; then
    verify release || die "Readium verification failed"
    return
  fi
  preflight
  if [[ $1 != check ]]; then activate "$1"; fi
}
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then main "$@"; fi
