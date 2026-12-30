#!/usr/bin/env bash
# Build once. Publication is opt-in; deployment only consumes a registry digest.
set -euo pipefail
cd "$(dirname "$0")/.."
if (( $# > 1 )) || [[ ${1:-} != "" && $1 != --publish ]]; then
  echo "Usage: bash docker/dockerbuild.sh [--publish]" >&2
  exit 2
fi
changes=$(git status --porcelain)
[[ -z $changes ]] || { echo "Use a clean, committed checkout." >&2; exit 1; }
revision=$(git rev-parse --verify HEAD)
image=registry.bhashini.ai/readium:$revision
git archive --format=tar "$revision" go.mod go.sum docker/readium.Dockerfile \
  ':(glob)**/*.go' ':(exclude)frontend' ':(exclude)lcpencrypt' ':(exclude)internal/postgrestest' |
  docker build --platform linux/amd64 --build-arg REVISION="$revision" \
    -f docker/readium.Dockerfile -t "$image" -
echo "Built $image"
if [[ ${1:-} == --publish ]]; then
  docker push "$image"
  echo "Use the manifest digest printed by docker push, not the tag or local image ID."
fi
