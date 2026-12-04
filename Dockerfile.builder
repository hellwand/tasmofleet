# syntax=docker/dockerfile:1
# tasmofleet-builder image (#896): the optional firmware builder (cmd/tasmofleet-builder), a service that
# compiles a Tasmota profile with PlatformIO. It is a file of its own, built by _builder-image.yml, so the
# main image (Dockerfile, _image.yml) does not change and a failure here never stops it.
#  - build:   static Go binary (CGO off), the same flags as the main Dockerfile
#  - runtime: python:3.13-slim pinned by digest, git and a pinned PlatformIO (a virtualenv, root-owned, so the
#             user that runs profile code cannot change PlatformIO itself), user 65532 as in the main image.
#             PlatformIO downloads the Tasmota sources and the toolchains at build time into /cache, so the
#             image holds no Tasmota code (docs/firmware-builder.md, NOTICE).
# linux/amd64 only (decided in #896): the toolchains are fetched at run time, and only amd64 was measured.
# Python is pinned to a minor (3.13), not to the floating 3-slim: Tasmota's PlatformIO platforms refuse a Python
# they do not list ("Python version must be 3.10 ... 3.14"), and 3-slim moved to 3.15 first. Raise the minor only
# when a real build with the new one passes: a rule in renovate.json switches off major and minor updates of this
# image (a grouped base-image PR with 3.15 would pass the check, which does not compile Tasmota, and then break every
# build). The digest and PLATFORMIO_VERSION are bumped by Renovate.

ARG GO_VERSION=1.27
ARG PLATFORMIO_VERSION=6.2.0

FROM docker.io/library/golang:${GO_VERSION}-trixie AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY cmd/tasmofleet-builder ./cmd/tasmofleet-builder
COPY internal/builderapi ./internal/builderapi
COPY internal/builderd ./internal/builderd
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/tasmofleet-builder ./cmd/tasmofleet-builder

FROM docker.io/library/python:3.13-slim@sha256:168d3a5d10f2152f8e8d77b6843ac82c22a846cfefeef7afdf9aa630404e82a7
ARG PLATFORMIO_VERSION
# git clones the Tasmota tag (internal/builderd/source.go); nice comes with the base image (coreutils).
RUN apt-get update \
 && apt-get install -y --no-install-recommends git ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && python -m venv /opt/platformio \
 && /opt/platformio/bin/pip install --no-cache-dir "platformio==${PLATFORMIO_VERSION}" \
 && groupadd --gid 65532 builder \
 && useradd --uid 65532 --gid 65532 --create-home --home-dir /home/builder --shell /usr/sbin/nologin builder \
 && mkdir -p /cache /work \
 && chown 65532:65532 /cache /work
COPY --from=build /out/tasmofleet-builder /usr/local/bin/tasmofleet-builder
# PLATFORMIO_CORE_DIR is set by the builder itself for every pio it starts, the startup `pio --version` included
# (ChildEnv in internal/builderd/build.go, under /cache); HOME is a writable home for tools that expect one.
ENV PATH=/opt/platformio/bin:$PATH \
    HOME=/home/builder
USER 65532:65532
# /cache: Tasmota clones and PlatformIO's toolchains, kept across builds. /work: one directory per build,
# emptied by the builder at startup and when a build ends.
VOLUME ["/cache", "/work"]
# The API (bearer token required on every route, TASMOFLEET_BUILDER_TOKEN). Plain HTTP: keep it on a private network.
EXPOSE 8095
# No HEALTHCHECK, on purpose: /v1/health needs the token (B1), and docker runs a health check with docker exec, which
# hands the check the container's environment, token included, as user 65532: the user build code runs as, which can
# read that process's /proc/<pid>/environ. TasmoFleet learns whether the builder answers from its own API calls.
# The builder itself hides its /proc entries from builds (internal/builderd/dumpable_linux.go).
ENTRYPOINT ["/usr/local/bin/tasmofleet-builder"]
