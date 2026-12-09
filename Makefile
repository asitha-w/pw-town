# Every Go target runs natively when go is on PATH, and in golang:<ver>-alpine through Docker
# otherwise. The Go version comes only from versions.env.
include versions.env
export

COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
VERSION ?= dev
LDFLAGS := -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)

ifeq ($(shell command -v go 2>/dev/null),)
GO := docker run --rm -v $(CURDIR):/src -w /src \
	-v pw-town-gocache:/root/.cache -v pw-town-gomod:/go/pkg/mod \
	-e PW_TEST_DATABASE_URL -e PW_REQUIRE_DB -e CGO_ENABLED=0 --network host \
	golang:$(GO_VERSION)-alpine go
else
GO := go
endif

.PHONY: build test vet deps size pins check fmt db-up db-down db-psql image

build:
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/pw ./cmd/pw

# The tests run on Postgres, always: the development one (started here when no URL is set) or
# the one PW_TEST_DATABASE_URL names (CI's). Each test gets its own database built from the schema.
test:
	@[ -n "$$PW_TEST_DATABASE_URL" ] || docker compose -f dev/compose.yaml up -d --wait >/dev/null 2>&1
	PW_TEST_DATABASE_URL="$${PW_TEST_DATABASE_URL:-$(DEV_DB_URL)}" PW_REQUIRE_DB=1 $(GO) test -timeout 20m ./...

vet:
	$(GO) vet ./...

deps:
	$(GO) test -run 'TestDependencyRules|TestRecvOnlyInAllowedFiles|TestOnlyCoreCommandImportsServer|TestWorkStartsOnlyInStartWork' -count=1 ./internal/

pins:
	sh scripts/pins.sh

size:
	sh scripts/size.sh

check: vet test deps size pins

fmt:
	$(GO) fmt ./...

# Development Postgres (dev/compose.yaml), kept running; make test uses it.
DEV_DB_URL := postgres://postgres:pw@127.0.0.1:55432/postgres?sslmode=disable

db-up:
	docker compose -f dev/compose.yaml up -d --wait
	@echo "export PW_TEST_DATABASE_URL='$(DEV_DB_URL)'"

db-down:
	docker compose -f dev/compose.yaml down

db-psql:
	docker compose -f dev/compose.yaml exec postgres psql -U postgres

IMAGE ?= pw-town:dev

image:
	docker build -f assets/Dockerfile -t $(IMAGE) \
		--build-arg GO_VERSION=$(GO_VERSION) --build-arg BASE_IMAGE=$(BASE_IMAGE) \
		--build-arg CLAUDE_CODE_VERSION=$(CLAUDE_CODE_VERSION) --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) \
		--label commit=$(COMMIT) .
