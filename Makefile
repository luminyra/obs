# Development tasks. Run `make` or `make help` to list them.
#
# The repository holds eleven modules: the root module, telemetry, otelcask, oteldove, oteltrans,
# otelmemo, otelresil, otelmoor, oteltick, oteltide and otelhail.
# Set GOWORK to the development workspace to include local dependency versions.

GO    ?= go
BENCH ?= .
COUNT ?= 6
COVER_MIN ?= 95

MODULES := . telemetry otelcask oteldove oteltrans otelmemo otelresil otelmoor oteltick oteltide otelhail
export GOWORK := off
comma := ,
COVER_TARGETS := $(addprefix cover-,$(MODULES))

# in_modules runs $(1) in every module, or only those listed in $(2).
define in_modules
	@set -eu; tmp=$$(mktemp -d); trap 'rm -r "$$tmp"' EXIT; \
	for module in $(or $(2),$(MODULES)); do ( cd "$$module"; echo "== $$module"; $(1) ); done
endef

.DEFAULT_GOAL := help
.PHONY: $(COVER_TARGETS)
.PHONY: help fmt fmt-check tidy vet fix test race cover bench check clean

help: ## List the available targets
	@awk 'BEGIN { FS = ":.*## " } /^[a-z-]+:.*## / { printf "  %-10s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

fmt: ## Format all Go files
	gofmt -w .

fmt-check: ## Fail if a Go file is not formatted
	@files="$$(gofmt -l .)" || exit 1; \
	test -z "$$files" || { echo "Run gofmt on:"; echo "$$files"; exit 1; }

TIDY = GOWORK=off $(GO) mod tidy -diff

tidy: ## Fail if a go.mod or go.sum needs tidying
	$(call in_modules,$(TIDY);)

vet: ## Run go vet
	$(call in_modules,$(GO) vet ./...;)

fix: ## Fail if go fix would change a file in any module (the CI gate)
	@test -f go.mod && find . -name go.mod -not -path './.git/*' -exec sh -c ' \
		status=0; for mod do \
			dir=$${mod%/*}; out=$$(cd "$$dir" && $(GO) fix -diff ./...) || status=1; \
			if [ -n "$$out" ]; then printf "%s\n" "$$out"; status=1; fi; \
		done; exit $$status' sh {} +

test: ## Run the tests
	$(call in_modules,$(GO) test -count=1 ./...;)

race: ## Run the tests with the race detector, in random order
	$(call in_modules,$(GO) test -race -count=1 -shuffle=on ./...;)

# Coverage counts the library packages; the example programs are excluded
# but their tests still exercise the library.
cover: $(COVER_TARGETS) ## Fail if a module's statement coverage is below COVER_MIN

$(COVER_TARGETS): cover-%:
	$(call in_modules, \
		$(GO) list ./... > "$$tmp/packages"; \
		cover=$$(grep -v /examples/ "$$tmp/packages" | paste -sd$(comma) -); \
		test -n "$$cover"; \
		$(GO) test -race -count=1 -shuffle=on -coverpkg="$$cover" -coverprofile="$$tmp/coverage.out" ./... > "$$tmp/coverage.log" || { cat "$$tmp/coverage.log"; exit 1; }; \
		$(GO) tool cover -func="$$tmp/coverage.out" > "$$tmp/report"; \
		awk -v min="$(COVER_MIN)" '/^total:/ { print "coverage: " $$NF " (minimum " min "%)"; ok = ($$NF+0 >= min) } END { exit !ok }' "$$tmp/report";,$*)

bench: ## Run benchmarks (BENCH=regexp, COUNT=runs) and save them to bench.txt
	$(GO) test -run='^$$' -bench='$(BENCH)' -benchmem -count=$(COUNT) ./... > bench.txt && cat bench.txt

ifneq ($(filter telemetry,$(MODULES)),)
	cd telemetry && $(GO) run ./examples/gateway
endif

check: fmt-check tidy vet fix cover ## Run the same checks as CI

clean: ## Remove files created by bench
	rm -f coverage.out bench.txt
