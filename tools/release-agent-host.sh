#!/bin/bash
# Builds the personal agent host image (docker/agent-host) as a release asset (docs/anorak/releases.md): an OCI archive
# with zstd layers, for one architecture, from fresh Debian packages, with Docker (a throwaway BuildKit builder, so the
# daemon's image store doesn't matter and nothing is left in it) or Podman, as CONTAINER_RUNTIME says.
#
#   tools/release-agent-host.sh dist/agent-host/anorak-agent-host-1.2.3-linux-amd64.oci.tar 1.2.3 amd64
set -euo pipefail

out=$1 version=$2 arch=$3
runtime=${CONTAINER_RUNTIME:-$(command -v docker >/dev/null && echo docker || echo podman)}
buildkit=docker.io/moby/buildkit:v0.35.1@sha256:baf6138eb8c37644800c7c913fba051e840ebb9ba13eaf92d92ef9a1712d0b4c
ref=localhost/anorak-agent-host:$version # never a registry's name
name=anorak-release-$$-$RANDOM # this run's own builder or tag, so a build beside it is never touched
context=$(dirname "$0")/../docker/agent-host

command -v "$runtime" >/dev/null || { echo "release-agent-host: the image needs Docker or Podman" >&2; exit 1; }
mkdir -p "$(dirname "$out")"
rm -f "$out"
build=(--platform "linux/$arch" --no-cache --label "org.opencontainers.image.version=$version" -f "$context/Containerfile")

if [[ "$runtime" == docker ]]; then
  trap 'docker buildx rm --force "$name" >/dev/null 2>&1 || true' EXIT
  docker buildx create --name "$name" --driver docker-container --driver-opt "image=$buildkit" >/dev/null
  docker buildx build --builder "$name" "${build[@]}" --provenance=false --sbom=false \
    --output "type=oci,dest=$out,name=$ref,compression=zstd,compression-level=19,force-compression=true,oci-mediatypes=true" \
    "$context"
else
  trap 'podman rmi --force "localhost/$name:$version" >/dev/null 2>&1 || true' EXIT
  podman build "${build[@]}" -t "$name:$version" "$context"
  podman push --compression-format zstd --compression-level 19 --force-compression \
    "localhost/$name:$version" "oci-archive:$out:$ref"
fi
