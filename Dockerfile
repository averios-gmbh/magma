# syntax=docker/dockerfile:1
# magma — generic harness-based agent service with shell + Python tools.
#
# Two stages: a Go builder that compiles the binary, and a Python runtime that
# carries the curated data libraries the agent's scripts use (pandas, numpy,
# openpyxl, requests). The runtime is python:3.12-slim rather than alpine so
# those libraries install from prebuilt wheels instead of compiling.

# ---- Builder: compile the Go binary -----------------------------------------
FROM golang:1.27-alpine AS builder

# A static binary runs on the slim runtime without a libc dependency.
ENV CGO_ENABLED=0

RUN apk add --no-cache ca-certificates

WORKDIR /app

# Resolve dependencies first so they stay cached across source-only changes.
COPY go.mod go.sum ./
RUN go mod download

# Copy the source and build.
COPY cmd cmd/
COPY internal internal/
COPY pkg pkg/
RUN go build -o bin/magma ./cmd/magma

# ---- Runtime: Python base for the agent's scripts ---------------------------
FROM python:3.12-slim

# Populated by the build pipeline; surfaced for traceability.
ARG COMMIT_HASH
ENV COMMIT_HASH=${COMMIT_HASH}
# The agent's work happens here; declared as a volume so it can be mounted.
ENV TOOLS_WORKSPACE_ROOT=/workspace

# Curated data libraries for the scripts the agent writes and runs.
RUN pip install --no-cache-dir \
        pandas \
        numpy \
        openpyxl \
        requests

# Run as a non-root user that owns the workspace and the app directory.
RUN useradd --create-home --shell /usr/sbin/nologin agent \
    && mkdir -p /workspace \
    && chown -R agent:agent /workspace

WORKDIR /app

COPY --from=builder --chown=agent:agent /app/bin/magma ./magma
COPY --chown=agent:agent config.yaml ./config.yaml

USER agent

EXPOSE 8080
VOLUME ["/workspace"]

# The root command is not runnable on its own; "serve" starts the HTTP API.
CMD ["./magma", "serve"]