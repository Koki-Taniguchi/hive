export CGO_ENABLED := 0
export GOWORK := off
export GOTOOLCHAIN := local

GO_VERSION := go1.27.5
GOMUTATOR_VERSION := v0.0.0-20261207001618-f165e8904c72
GOMUTATOR ?= $(CURDIR)/.tools/gomutator
LEANSTEP_VERSION := v0.1.0
MUTATE_JOBS ?= 3
COVERAGE_MIN ?= 95
UNIT_TAG := hiveunit
MUTATE_FLAGS := --tags $(UNIT_TAG) -j $(MUTATE_JOBS) --test-cpu 1 --reporter text --reporter json
MUTATE_CACHE ?= $(CURDIR)/.gomutator
UNIT_PACKAGES := $(addprefix ./internal/,acpclient activity agent catalog check domain domain/repository domain/tx extmcp gitview guardian history host lineinput managed mcp mcpconfig memimport memory mention meter models policy provider prwatch queue remote schedule service shell skills terminal transcript upgrade usecase webhook workflow)
STORE_PACKAGES := ./internal/teststore ./internal/usecase ./internal/host
UNIT_TESTS := $(UNIT_PACKAGES) ./internal/teststore ./internal/testprop
MUTABLE := $(filter-out ./internal/domain/repository ./internal/domain/tx,$(UNIT_PACKAGES))
MUTATION_SCOPE := $(if $(strip $(PKG)),$(PKG),./internal/usecase ./internal/host)
# Preserve literal $ in go test -run expressions passed on the command line.
export TEST_PATTERN := $(value RUN)

.PHONY: unit pbt integration contract verify-unit coverage-unit mutate-unit mutate-all build verify-go test coverage vet check race spec fuzz stress probe tools verify-tool mutate mutate-review

build: verify-go
	go build -trimpath -o bin/hive ./cmd/hive

verify-go:
	@test "$$(go env GOVERSION)" = "$(GO_VERSION)" || { echo "Go 1.27.5 required" >&2; exit 1; }

# Never include test helpers in application coverage. The standalone
# contract suite runs with both implementations.
define check_coverage
	@awk -v minimum="$(COVERAGE_MIN)" -v label="$(1)" 'NR > 1 { \
			pkg = $$1; if (pkg ~ /\/internal\/(teststore|testprop)\//) next; sub("/[^/]*$$", "", pkg); total += $$2; counts[pkg] += $$2; \
			if ($$3 > 0) { hit += $$2; hits[pkg] += $$2 } \
		} END { \
			if (!total) exit 1; \
			for (p in counts) if (100*hits[p] < minimum*counts[p]) { \
				printf "%s: %d/%d (%.2f%%), below %.1f%%\n", p, hits[p], counts[p], 100*hits[p]/counts[p], minimum; failed = 1 \
			} \
			printf "%s coverage: %d/%d (%.2f%%), target %.1f%% per package\n", label, hit, total, 100*hit/total, minimum; \
			if (failed || 100*hit < minimum*total) exit 1 \
		}' $(2)
endef

# Catch dependencies introduced indirectly by a helper or by a test.
verify-unit: verify-go
	go test ./internal/architecture
	@set -eu; inventory=$$(go list ./internal/...); registered=$$(go list $(UNIT_TESTS)); \
	packages=$$(printf '%s\n' "$$inventory" | grep -vE '/internal/(architecture$$|infra/)' | LC_ALL=C sort); \
	if test "$$packages" != "$$(printf '%s\n' "$$registered" | LC_ALL=C sort)"; then \
		echo 'UNIT_TESTS must include all and only the core packages' >&2; exit 1; \
	fi; \
	deps=$$(go list -tags=$(UNIT_TAG) -deps -test $(UNIT_TESTS)); \
	if printf '%s\n' "$$deps" | grep -E '/hive/(internal/infra/|cmd/)'; then \
		echo 'unit tests depend on external adapters' >&2; exit 1; \
	fi; \
	deps=$$(go list -tags=$(UNIT_TAG) -deps -test $(filter-out ./internal/usecase,$(UNIT_PACKAGES))); \
	if printf '%s\n' "$$deps" | grep -F '/internal/teststore'; then \
		echo 'only usecase unit tests may use teststore' >&2; exit 1; \
	fi; \
	deps=$$(go list -deps ./cmd/hive); \
	if printf '%s\n' "$$deps" | grep -E '/hive/internal/(teststore|testprop)$$'; then \
		echo 'production code depends on test helpers' >&2; exit 1; \
	fi

# go test exits successfully even when -run misses every test (including a
# misspelled subtest). Require at least one package to run the selection.
define test_scope
	@set -eu; if test -z "$$TEST_PATTERN"; then exec go test -count=1 $(1) $(2); fi; \
	log=$$(mktemp); trap 'rm -f "$$log"' EXIT; \
	if ! go test -count=1 $(1) -run "$$TEST_PATTERN" $(2) > "$$log"; then cat "$$log"; exit 1; fi; \
	cat "$$log"; \
	if ! awk '/^ok[[:space:]]/ && !/\[no tests to run\]/ {hit=1} END {exit !hit}' "$$log"; then \
		printf 'No tests matched RUN=%s\n' "$$TEST_PATTERN" >&2; exit 1; \
	fi
endef

unit: verify-unit
	$(if $(filter-out $(UNIT_TESTS),$(PKG)),$(error PKG must select a unit package))
	$(call test_scope,-tags=$(UNIT_TAG),$(if $(strip $(PKG)),$(PKG),$(UNIT_TESTS)))

# Only packages importing testprop register the -hive.seed flag.
pbt: verify-unit
	$(if $(filter-out $(UNIT_PACKAGES),$(PKG)),$(error PKG must select a unit package))
	@set -eu; inventory=$$(go list -tags=$(UNIT_TAG) -f '{{.ImportPath}} {{join .TestImports " "}} {{join .XTestImports " "}}' $(if $(strip $(PKG)),$(PKG),$(UNIT_PACKAGES))); \
	packages=$$(printf '%s\n' "$$inventory" | awk '/\/internal\/testprop( |$$)/ {print $$1}'); \
	test -n "$$packages" || { echo 'No property tests in selection' >&2; exit 1; }; \
	go test -count=1 -tags=$(UNIT_TAG) -run 'Property$$' $$packages -args -hive.seed="$${SEED:-}"

# Same application scenarios with real, isolated journals and file locks.
contract: verify-go
	$(if $(filter-out $(STORE_PACKAGES),$(PKG)),$(error PKG must select a store contract package))
	$(call test_scope,-tags=journaltest,$(if $(strip $(PKG)),$(PKG),$(STORE_PACKAGES)))

integration: contract
	go test -count=1 ./cmd/... ./internal/infra/...

test: verify-go contract
	go test ./...

coverage-unit: verify-unit
	go test -count=1 -tags=$(UNIT_TAG) -covermode=atomic -coverprofile=coverage-unit.out $(UNIT_PACKAGES)
	$(call check_coverage,UT,coverage-unit.out)

coverage: coverage-unit
	go test -count=1 -covermode=atomic -coverprofile=coverage.out ./...
	$(call check_coverage,All packages,coverage.out)

vet: verify-go
	go vet ./...
	go vet -tags=journaltest $(STORE_PACKAGES)

check: vet coverage contract spec mutate

# The race detector needs cgo on these hosts. Release binaries never do.
# The tests of cmd/hive mostly wait for child processes, so run them in shards
# next to the other packages. Every listed test belongs to exactly one shard.
RACE_SHARDS := 0 1 2 3
race: verify-go
	@set -eu; export CGO_ENABLED=1; temp=$$(mktemp -d); trap 'rm -rf "$$temp"' EXIT; \
	go test -race -c -o "$$temp/cmd.test" ./cmd/hive; \
	(cd cmd/hive && "$$temp/cmd.test" -test.list .) > "$$temp/names"; \
	test -s "$$temp/names"; \
	others=$$(go list ./... | grep -v '/cmd/hive$$'); \
	{ go test -race -shuffle=on $$others && go test -race -shuffle=on -tags=journaltest $(STORE_PACKAGES); } > "$$temp/log.others" 2>&1 & \
	jobs="others=$$!"; \
	for i in $(RACE_SHARDS); do \
		names=$$(awk -v i="$$i" -v n=$(words $(RACE_SHARDS)) 'NR % n == i {printf "%s%s", sep, $$0; sep = "|"}' "$$temp/names"); \
		(cd cmd/hive && exec "$$temp/cmd.test" -test.timeout=10m -test.shuffle=on -test.run "^($$names)$$") > "$$temp/log.$$i" 2>&1 & \
		jobs="$$jobs $$i=$$!"; \
	done; \
	failed=0; for job in $$jobs; do \
		status=ok; wait "$${job#*=}" || { status=FAIL; failed=1; }; \
		cat "$$temp/log.$${job%%=*}"; echo "$$status race job $${job%%=*}"; \
	done; exit $$failed

# Tables of ExportRules.lean, by the package whose tests read them.
SPEC_RULES := provider/start provider/launch provider/service usecase/reconnect usecase/grants usecase/fallback usecase/quota \
	domain/goal domain/notes managed/ceiling managed/run infra/gitwork/prune remote/link acpclient/approval prwatch/repair terminal/replace \
	workflow/limit guardian/judge guardian/stands guardian/settle

spec:
	@set -eu; cd spec; lake build --wfail; \
	temp=$$(mktemp -d); trap 'rm -f "$$temp/window" "$$temp/completion" "$$temp/steering" "$$temp/decisions" "$$temp/leases" "$$temp/queue" "$$temp/permissions" "$$temp/ownership" "$$temp/rules"; rmdir "$$temp"' EXIT; \
	lake env lean --run ExportWindow.lean > "$$temp/window"; \
	cmp ../internal/history/testdata/window.txt "$$temp/window"; \
	lake env lean --run ExportCompletion.lean > "$$temp/completion"; \
	cmp ../internal/domain/testdata/completion.txt "$$temp/completion"; \
	lake env lean --run ExportSteering.lean > "$$temp/steering"; \
	cmp ../internal/domain/testdata/steering.txt "$$temp/steering"; \
	lake env lean --run Export.lean > "$$temp/decisions"; \
	lake env lean --run ExportLocks.lean > "$$temp/leases"; \
	cmp ../internal/policy/testdata/decisions.txt "$$temp/decisions"; \
	cmp ../internal/infra/journal/testdata/leases.txt "$$temp/leases"; \
	lake env lean --run ExportQueue.lean > "$$temp/queue"; \
	cmp ../internal/queue/testdata/queue.txt "$$temp/queue"; \
	lake env lean --run ExportPermissions.lean > "$$temp/permissions"; \
	cmp ../internal/policy/testdata/permissions.txt "$$temp/permissions"; \
	lake env lean --run ExportOwnership.lean > "$$temp/ownership"; \
	cmp ../internal/agent/testdata/ownership.txt "$$temp/ownership"; \
	for table in $(SPEC_RULES); do \
		lake env lean --run ExportRules.lean "$${table##*/}" > "$$temp/rules"; \
		cmp "../internal/$${table%/*}/testdata/$${table##*/}.txt" "$$temp/rules"; \
	done
	go run github.com/Koki-Taniguchi/leanstep/cmd/leanstep@$(LEANSTEP_VERSION)

fuzz: verify-go
	go test -run='^$$' -fuzz=FuzzBuild -fuzztime=20s -parallel=2 ./internal/history
	go test -run='^$$' -fuzz=FuzzForTurn -fuzztime=20s -parallel=2 ./internal/history

probe: build
	HIVE_TEST_INSTALLED=1 go test -count=1 -v -run='^TestInstalledCLIs$$' ./cmd/hive

stress: verify-go
	HIVE_TEST_STRESS=1 go test -count=1 -v -run='^TestConcurrentProcesses$$' ./cmd/hive

tools: verify-go
	GOBIN="$(CURDIR)/.tools" go install github.com/Koki-Taniguchi/gomutator/cmd/gomutator@$(GOMUTATOR_VERSION)

verify-tool: verify-go
	@test -x "$(GOMUTATOR)" || { echo "Run make tools first" >&2; exit 1; }
	@go version -m "$(GOMUTATOR)" | grep -Fq '$(GO_VERSION)'
	@go version -m "$(GOMUTATOR)" | grep -F 'github.com/Koki-Taniguchi/gomutator' | grep -Fq '$(GOMUTATOR_VERSION)'

# Run a single test package for each source package. Replays and diff
# reports cannot replace the last complete report in the same cache. A failed
# package does not hide the results of the others.
STRICT_MUTATIONS := $(addprefix ./internal/,activity policy upgrade queue catalog memory meter mcpconfig models domain gitview mcp host)
REVIEW_MUTATIONS := $(addprefix ./internal/,history provider transcript)
define run_mutations
	@set -eu; failed=; for name in $(patsubst ./internal/%,%,$(1)); do \
		cache="$(MUTATE_CACHE)/unit/$$name"; \
		echo "Mutation tests for ./internal/$$name"; \
		"$(GOMUTATOR)" $(MUTATE_FLAGS) --cache-dir "$$cache" $(2) "./internal/$$name" || failed="$$failed $$name"; \
	done; \
	test -z "$$failed" || { echo "Mutation tests failed for:$$failed" >&2; exit 1; }
endef

mutate: verify-unit verify-tool
	$(call run_mutations,$(STRICT_MUTATIONS),--fail-on-survived --short)
	@HIVE_MUTATION_REPORTS="$(abspath $(MUTATE_CACHE))/unit" HIVE_MUTATION_PACKAGES="$(STRICT_MUTATIONS)" \
		go test -count=1 -v -run '^TestStrictMutations$$' ./internal/architecture

# Include packages with known survivors. Report each package's results
# separately, distinguishing timeouts from ordinary kills.
mutate-all: verify-unit verify-tool
	$(call run_mutations,$(MUTABLE))
	@HIVE_MUTATION_REPORTS="$(abspath $(MUTATE_CACHE))/unit" HIVE_MUTATION_PACKAGES="$(MUTABLE)" \
		go test -count=1 -v -run '^TestMutationSummary$$' ./internal/architecture

mutate-review: verify-unit verify-tool
	$(call run_mutations,$(REVIEW_MUTATIONS))

# Select a package or replay a specific mutant without running other layers.
UNIT_MUTATION_FLAGS = $(if $(strip $(SINCE)),--since "$$SINCE" --report-dir "$$cache/diff") \
	$(if $(strip $(MIN_SCORE)),--min-score "$$MIN_SCORE")

mutate-unit: verify-unit verify-tool
	$(if $(filter-out $(MUTABLE),$(MUTATION_SCOPE)),$(error PKG must select a unit package with executable statements))
ifneq ($(strip $(FUNC) $(ONLY)),)
	$(if $(or $(strip $(SINCE)),$(and $(strip $(FUNC)),$(strip $(ONLY)))),$(error select one of FUNC, ONLY or SINCE))
	$(if $(word 2,$(MUTATION_SCOPE)),$(error FUNC or ONLY requires a single PKG))
	@set -eu; cache="$(abspath $(MUTATE_CACHE))/unit/$(patsubst ./internal/%,%,$(MUTATION_SCOPE))"; \
	temp=$$(mktemp -d); trap 'rm -f "$$temp/ids"; rmdir "$$temp"' EXIT; \
	export HIVE_MUTATION_PACKAGE="$(MUTATION_SCOPE)"; \
	if test -n "$${ONLY:-}"; then \
		printf '%s\n' "$$ONLY" | awk '{for(i=1;i<=NF;i++) print $$i}' > "$$temp/ids"; \
	else \
		HIVE_MUTATION_CACHE="$$cache" HIVE_MUTATION_SELECTION="$$temp" \
			go test -count=1 -v -run '^TestSelectMutationFunction$$' ./internal/architecture; \
	fi; \
	set --; while IFS= read -r id; do set -- "$$@" --only "$$id"; done < "$$temp/ids"; \
	test "$$#" -gt 0; \
	"$(GOMUTATOR)" $(MUTATE_FLAGS) $(UNIT_MUTATION_FLAGS) --cache-dir "$$cache" \
		--report-dir "$$cache/replay" --no-cache "$$@" "$(MUTATION_SCOPE)"; \
	HIVE_MUTATION_REPLAY="$$cache/replay/mutation.json" HIVE_MUTATION_IDS="$$(cat "$$temp/ids")" \
		go test -count=1 -v -run '^TestMutationReplay$$' ./internal/architecture
else
	$(call run_mutations,$(MUTATION_SCOPE),$(UNIT_MUTATION_FLAGS))
endif
