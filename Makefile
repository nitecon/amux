GO ?= go

ifeq ($(OS),Windows_NT)
EXE := .exe
endif

.DEFAULT_GOAL := build

.PHONY: build cli desktop binaries

build: desktop

binaries:
	GO="$(GO)" ./scripts/build-binaries.sh

cli: | bin
	CGO_ENABLED=1 $(GO) build -trimpath -o bin/amux$(EXE) ./cmd

desktop: | bin
	GO="$(GO)" sh scripts/build-launchers.sh bin

bin:
	mkdir -p bin
