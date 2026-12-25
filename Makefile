# Maître De Serveur developer entry points. See docs/v1-build-order.md.

GO      ?= go
CARGO   ?= cargo
PNPM    ?= pnpm
BUF     ?= buf
STATE   ?= $(HOME)/.maitre
# Evaluated once: with `?=` make re-runs git describe at every use, so a
# commit made during `make image publish` built one version and published
# another ("image not known").
ifndef VERSION
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
endif
TAG     ?= dev
# DEBUG=1: publish and depot use the image-debug build (localhost/maitre-server:$(VERSION)-debug).
IMAGE_TAG = $(VERSION)$(if $(DEBUG),-debug)
# Every intermediate image of a build carries this label, so image-prune can
# tell this project's build layers from other projects' in a shared store.
LAYER_LABEL = --layer-label dev.maitre.build=maitre-server

.PHONY: help gen gen-check build sidecar test lint dev dev-trust vm desktop info m0-check m1-check m3-check tunnel-check relay-check image image-debug image-boot image-prune publish depot depot-debug depot-serve clean

help:
	@grep -E '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-12s %s\n", $$1, $$2}'

gen: ## Regenerate Go and TypeScript from api/, and the Catalog index the Desktop bundles (decision 78)
	cd api && $(BUF) lint && $(BUF) generate
	$(MAKE) build
	./server/bin/maitre catalog-index --out desktop/src/catalog/index.json catalog/entries
	./server/bin/maitre catalog-notice --out catalog/NOTICE catalog/entries
	./server/bin/maitre names-index --out desktop/src/names.json

gen-check: gen ## Fail if generated code is stale
	git diff --exit-code -- server/gen desktop/src/gen desktop/src/catalog desktop/src/names.json
	git -C catalog diff --exit-code -- NOTICE

build: server/bin/maitre ## Build the agent binary
server/bin/maitre: $(shell find server -name '*.go') server/go.mod
	cd server && $(GO) build -ldflags "-X main.version=$(VERSION)" -o bin/maitre ./cmd/maitre

test: sidecar ## Run Go, Rust, and TypeScript checks
	cd server && $(GO) vet ./... && $(GO) test ./...
	cd desktop && $(PNPM) exec tsc --noEmit && $(PNPM) test
	cd desktop/src-tauri && $(CARGO) test --lib

lint: ## gofmt, buf lint, and the Go cross-compiles the Desktop helper needs (macOS, Windows)
	@test -z "$$(cd server && gofmt -l .)" || (cd server && gofmt -l . && exit 1)
	cd api && $(BUF) lint
	cd server && GOOS=windows $(GO) build ./... && GOOS=darwin $(GO) build ./...

dev: build ## Run a dev Node on 127.0.0.1:7443 using $(STATE)
	MAITRE_STATE=$(STATE) ./server/bin/maitre dev

dev-trust: ## Trust Maître Desktop's device key (DEVICE_PUB=path/to/identity.pub)
	@test -n "$(DEVICE_PUB)" || (echo "usage: make dev-trust DEVICE_PUB=~/.local/share/dev.maitre.desktop/device/identity.pub"; exit 1)
	mkdir -p $(STATE)/trusted && cp "$(DEVICE_PUB)" $(STATE)/trusted/desktop.pub
	@echo "trusted. Restart 'make dev'. Node fingerprint:"; ./server/bin/maitre keygen --out $(STATE)/node | awk '/^identity/{print $$2}'

vm: build ## Boot Maître Server in QEMU from CI's installer media; Ctrl-C stops it (FRESH=1 wipes the VM disk)
	FRESH=$(FRESH) RUN=$(RUN) ./scripts/vm.sh

TRIPLE  := $(shell rustc -vV 2>/dev/null | sed -n 's/^host: //p')

sidecar: build ## Place the maitre binary where the Desktop bundles it as its netboot helper (Tauri needs it to compile at all)
	mkdir -p desktop/src-tauri/binaries && cp server/bin/maitre desktop/src-tauri/binaries/maitre-$(TRIPLE)$(if $(findstring windows,$(TRIPLE)),.exe)

desktop: sidecar ## Run Maître Desktop with live reload
	cd desktop && MAITRE_BIN=$(CURDIR)/server/bin/maitre $(PNPM) tauri dev

info: build ## Call GetNodeInfo as the CLI device in $(STATE)/device
	MAITRE_STATE=$(STATE) ./server/bin/maitre info

tunnel-check: sidecar ## End-to-end: Console's Service tunnel (HTTP + WebSocket) against a dev Node with an echo Service, directly and through another's Relay
	./scripts/tunnel-check.sh

relay-check: sidecar ## End-to-end: a Node the Desktop cannot reach, used through the anchor's Relay (two Nodes of one Fleet)
	./scripts/relay-check.sh ./server/bin/maitre

m0-check: sidecar ## End-to-end: Go dev Node <-> Rust client over mTLS, both directions of refusal
	./scripts/m0-check.sh ./server/bin/maitre

m3-check: build ## End-to-end: two Nodes of one Fleet sync, forward writes, queue for an offline owner
	./scripts/m3-check.sh ./server/bin/maitre

m1-check: build ## End-to-end: pair and provision a (fake-install) Installer, then start the agent from its config
	./scripts/m1-check.sh ./server/bin/maitre

image: build ## Build the Maître Server bootc image (needs podman)
	podman build --retry 6 --retry-delay 30s $(LAYER_LABEL) --build-arg VERSION=$(VERSION) -t localhost/maitre-server:$(VERSION) -f image/Containerfile .

image-debug: build ## Build the image with the debug console's remote surface (decision 323); the Console and the Desktop both say so loudly
	podman build --retry 6 --retry-delay 30s $(LAYER_LABEL) --build-arg VERSION=$(VERSION)-debug --build-arg GOTAGS=maitredebug -t localhost/maitre-server:$(VERSION)-debug -f image/Containerfile .
	@echo
	@echo 'Built localhost/maitre-server:$(VERSION)-debug. This image answers "maitre debug read"'
	@echo 'and "maitre debug run" over the network, and the Console and the Desktop both say so in'
	@echo 'amber. Install a normal image once the diagnosis is done.'

publish: build ## Publish the local image build into the Depot as maitre-server:$(TAG) (TAG=dev; DEBUG=1 publishes the image-debug build; NETBOOT=1 also builds netboot files; they are rebuilt anyway when the Depot already has some)
	./server/bin/maitre depot publish localhost/maitre-server:$(IMAGE_TAG) --tag $(TAG) $(if $(NETBOOT),--netboot)
	@./scripts/image-prune.sh --keep localhost/maitre-server:$(IMAGE_TAG) || echo 'warning: image-prune failed; the publish itself succeeded'
	@./server/bin/maitre depot prune || echo 'warning: depot prune failed; the publish itself succeeded'

image-prune: build ## Remove old localhost/maitre-server builds and their build layers, this project's only; keeps the IMAGE_KEEP (3) newest, anything under IMAGE_MIN_AGE_HOURS (24) old, and KEEP=<ref>. Then drop Depot images no tag has pointed at for a day (DRY=1 lists without removing; publish runs both)
	@./scripts/image-prune.sh $(if $(DRY),-n) $(if $(KEEP),--keep $(KEEP))
	@./server/bin/maitre depot prune $(if $(DRY),-n)

depot: build ## Build the image, publish it, and serve the Depot to Nodes on the LAN; Enter rebuilds and republishes. With a Depot already serving, only builds and publishes (DEBUG=1 for the debug image, as depot-debug; NETBOOT=1 answers PXE, asks for sudo; SERIAL=1 gives netbooted VMs a serial console)
	$(MAKE) image$(if $(DEBUG),-debug) publish VERSION=$(VERSION) DEBUG=$(DEBUG) TAG=$(TAG) NETBOOT=$(NETBOOT)
	@if curl -sf -o /dev/null http://localhost:8080/v2/; then \
		echo; echo 'A Depot is already serving on :8080, and now serves maitre-server:$(TAG) = $(IMAGE_TAG).'; \
	else \
		$(MAKE) depot-serve DEBUG=$(DEBUG) TAG=$(TAG) NETBOOT=$(NETBOOT) SERIAL=$(SERIAL); \
	fi

depot-debug: ## make depot with the debug image (decision 323): build, publish, serve
	$(MAKE) depot DEBUG=1

depot-serve: build ## Only serve the Depot, publishing nothing first; Enter builds and publishes (DEBUG=1 for the debug image)
	$(if $(NETBOOT),sudo ./server/bin/maitre depot serve --netboot --dir $(HOME)/.maitre/depot,./server/bin/maitre depot serve) $(if $(SERIAL),--serial) --rebuild "$(MAKE) -C $(CURDIR) image$(if $(DEBUG),-debug) publish NETBOOT=$(NETBOOT) TAG=$(TAG) DEBUG=$(DEBUG)"

image-boot: build ## Install from the image in QEMU and reboot into a Node (needs rootful podman, qemu, KVM)
	MAITRE=./server/bin/maitre ./image/boot-test.sh localhost/maitre-server:$(VERSION)

clean:
	rm -rf server/bin desktop/dist
