#!/bin/sh
set -eu

CDPATH= cd -- "$(dirname -- "$0")"
mkdir -p build
docker run --rm \
    --volume "$PWD:/src:ro" \
    --volume "$PWD/build:/out" \
    --workdir /src \
    --env CGO_ENABLED=0 \
    golang:1.25-alpine \
    go build -buildvcs=false -trimpath -o /out/xapt ./cmd/xapt
printf 'Built %s/build/xapt\n' "$PWD"
