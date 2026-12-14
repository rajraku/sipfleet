# SipFleet developer tasks. Run "make help" for the list.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
PBX     := sipfleet-asterisk

.PHONY: help all web build test test-web vet lint run e2e pbx-up pbx-down e2e-asterisk docker

help: ## Show this help
	@grep -E '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*## "}{printf "  %-13s %s\n",$$1,$$2}'

all: web build ## Build the UI, then the binary with the UI inside

web: ## Build the React app into web/dist
	cd web && npm ci && npm run build

build: ## Build bin/sipfleet (run "make web" first to include the UI)
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sipfleet ./cmd/sipfleet

test: ## Go unit tests with the race detector (includes the Lab end-to-end test)
	go test -race -cover ./...

test-web: ## Frontend type check and unit tests
	cd web && npm run typecheck && npm test

vet: ## go vet
	go vet ./...

lint: ## golangci-lint (install: https://golangci-lint.run)
	golangci-lint run

run: build ## Run locally with .env
	./bin/sipfleet

e2e: build ## End-to-end test of bin/sipfleet against its built-in Lab
	test/e2e/run.sh lab

pbx-up: ## Build and start the Asterisk 24 test server (host network, SIP on 127.0.0.1:5060)
	docker build -t $(PBX):24 deploy/asterisk
	docker rm -f $(PBX) >/dev/null 2>&1 || true
	docker run -d --name $(PBX) --network host $(PBX):24
	@for i in $$(seq 1 60); do docker exec $(PBX) asterisk -rx 'core waitfullybooted' >/dev/null 2>&1 && exit 0; sleep 1; done; \
		docker logs $(PBX); exit 1

pbx-down: ## Stop and remove the Asterisk test server container
	docker rm -f $(PBX)

e2e-asterisk: build ## End-to-end test of bin/sipfleet against the Asterisk test server (run "make pbx-up" first)
	test/e2e/run.sh asterisk

docker: ## Build the sipfleet:local image
	docker build --build-arg VERSION=$(VERSION) -t sipfleet:local .
