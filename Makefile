GO      ?= go
BIN     := bin/nexus
ADDR    ?= :8080

.PHONY: build test race vet fmt fmt-check run seed clean e2e admin-e2e e2e-all perf verify

build:
	mkdir -p bin
	$(GO) build -o $(BIN) ./cmd/nexus

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -s -w cmd internal scripts
	$(GO) mod tidy

# fmt-check fails when any file is not gofmt-clean (used by `make verify`).
fmt-check:
	@out="$$(gofmt -s -l cmd internal)"; \
	if [ -n "$$out" ]; then echo "not gofmt-clean:"; echo "$$out"; exit 1; fi
	@echo "gofmt: clean"

run: build
	NEXUS_ADDR=$(ADDR) NEXUS_DB=data/nexus.db NEXUS_SEED=true ./$(BIN)

# seed starts the server with a fresh, fully populated demo database.
seed: build
	NEXUS_ADDR=$(ADDR) NEXUS_DB=data/nexus.db NEXUS_SEED=true ./$(BIN) -reset

e2e:
	bash scripts/e2e.sh

admin-e2e:
	bash scripts/admin-e2e.sh

e2e-all: e2e admin-e2e

perf:
	bash scripts/perf.sh

smoke:
	bash scripts/smoke.sh

# verify is the release gate: formatting, vet, race-enabled tests and both
# end-to-end walks, in that order. `make perf` is deliberately separate because
# it measures latency instead of correctness.
verify: fmt-check vet race e2e admin-e2e
	@echo "verify: all gates green"

clean:
	rm -rf bin data coverage.out
