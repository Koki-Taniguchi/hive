export CGO_ENABLED := 0
export GOWORK := off
export GOTOOLCHAIN := local

GO_VERSION := go1.27.5
GOMUTATOR_VERSION := v0.0.0-20261207001618-f165e8904c72
GOMUTATOR ?= $(CURDIR)/.tools/gomutator
MUTATE_JOBS ?= 3
COVERAGE_MIN ?= 95
MUTATE_FLAGS := -j $(MUTATE_JOBS) --test-cpu 1 --reporter text

.PHONY: build verify-go test coverage vet check race spec fuzz stress tools verify-tool mutate mutate-review

build: verify-go
	go build -trimpath -o bin/hive ./cmd/hive

verify-go:
	@test "$$(go env GOVERSION)" = "$(GO_VERSION)" || { echo "Go 1.27.5 required" >&2; exit 1; }

test: verify-go
	go test ./...

coverage: verify-go
	go test -count=1 -covermode=atomic -coverprofile=coverage.out ./...
	@awk -v minimum="$(COVERAGE_MIN)" 'NR > 1 { total += $$2; if ($$3 > 0) hit += $$2 } \
		END { if (!total) exit 1; printf "UT coverage: %d/%d (%.2f%%), target %.1f%%\n", hit, total, 100*hit/total, minimum; \
			if (100*hit < minimum*total) exit 1 }' coverage.out

vet: verify-go
	go vet ./...

check: vet coverage spec mutate

# The race detector needs cgo on these hosts. Release binaries never do.
race: verify-go
	CGO_ENABLED=1 go test -race -shuffle=on ./...

spec:
	@set -eu; cd spec; lake build --wfail; \
	temp=$$(mktemp -d); trap 'rm -f "$$temp/decisions" "$$temp/leases"; rmdir "$$temp"' EXIT; \
	lake env lean --run Export.lean > "$$temp/decisions"; \
	lake env lean --run ExportLocks.lean > "$$temp/leases"; \
	cmp ../internal/policy/testdata/decisions.txt "$$temp/decisions"; \
	cmp ../internal/infra/journal/testdata/leases.txt "$$temp/leases"

fuzz: verify-go
	go test -run='^$$' -fuzz=FuzzBuild -fuzztime=20s -parallel=2 ./internal/history

stress: verify-go
	HIVE_TEST_STRESS=1 go test -count=1 -v -run='^TestConcurrentProcesses$$' ./cmd/hive

tools: verify-go
	GOBIN="$(CURDIR)/.tools" go install github.com/Koki-Taniguchi/gomutator/cmd/gomutator@$(GOMUTATOR_VERSION)

verify-tool: verify-go
	@test -x "$(GOMUTATOR)" || { echo "Run make tools first" >&2; exit 1; }
	@go version -m "$(GOMUTATOR)" | grep -Fq '$(GO_VERSION)'
	@go version -m "$(GOMUTATOR)" | grep -F 'github.com/Koki-Taniguchi/gomutator' | grep -Fq '$(GOMUTATOR_VERSION)'

mutate: verify-tool
	"$(GOMUTATOR)" $(MUTATE_FLAGS) --fail-on-survived ./internal/policy ./internal/upgrade

# Exploratory scores, separate from the strict decision tests.
mutate-review: verify-tool
	"$(GOMUTATOR)" $(MUTATE_FLAGS) ./internal/history ./internal/provider
