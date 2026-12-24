# Copyright (c) 2026 Red Hat Inc.
#
# Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except
# in compliance with the License. You may obtain a copy of the License at
#
#   http://www.apache.org/licenses/LICENSE-2.0

BINARY_NAME ?= osac-notifications
IMG ?= ghcr.io/osac-project/osac-notifications:latest
CONTAINER_TOOL ?= podman
GO_VERSION ?= $(shell grep '^go ' go.mod | cut -d' ' -f2)
GOTOOLCHAIN ?= go$(GO_VERSION)
# Stamped to the real release version by osac-build-and-publish.yaml before
# building; the committed default is only what a local/dev build sees.
VERSION ?= dev

include $(shell git rev-parse --show-toplevel)/tools/golangci-lint.mk

.PHONY: build test lint image-build image-push clean

build:
	GOTOOLCHAIN=$(GOTOOLCHAIN) go build -o bin/$(BINARY_NAME) ./cmd/osac-notifications

test:
	GOTOOLCHAIN=$(GOTOOLCHAIN) go test ./...

lint: golangci-lint
	$(GOLANGCI_LINT) run ./...

# Context is the repo root (`..`), not osac-notifications/ -- the Containerfile
# COPYs the top-level proto/ module, reachable only from the repo root via the
# go.mod replace directive. VERSION becomes the image's `version` OCI label.
image-build:
	$(CONTAINER_TOOL) build -t $(IMG) -f Containerfile --build-arg VERSION=$(VERSION) ..

image-push:
	$(CONTAINER_TOOL) push $(IMG)

clean:
	rm -rf bin/
