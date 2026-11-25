.SUFFIXES:

SRCS := $(shell find ./cmd ./internal ./pkg -name '*.go') version.go VERSION

# The library lives in its own module under ./pkg, so per-module checks run in
# each. deadcode walks from the binary's main, so it runs in the root module
# only and ignores pkg/, where exported API the binary does not use is fine.
MODULES := . ./pkg

# Lint tools run via `go run`, pinned so a new release cannot fail the build
# unannounced.
STATICCHECK := honnef.co/go/tools/cmd/staticcheck@v0.8.2
DEADCODE    := golang.org/x/tools/cmd/deadcode@v0.48.0

help:  ## Show this help
	@awk 'BEGIN {FS = ":.*?## "} /^##@/ {printf "\n\033[1m%s\033[0m\n", substr($$0, 5)} /^[a-zA-Z0-9_.\/-]+:.*?## / {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

##@ build

.PHONY: build
build: ./bin/chisel-diff  ## Build the binary into ./bin

./bin/chisel-diff: $(SRCS) makefile go.mod go.sum pkg/go.mod pkg/go.sum
	mkdir -p ./bin
	go build -o ./bin/chisel-diff ./cmd/chisel-diff

.PHONY: install
install: ./bin/chisel-diff  ## Symlink the binary into ~/.local/bin
	mkdir -p $(HOME)/.local/bin
	ln -sf "$(PWD)/bin/chisel-diff" "$(HOME)/.local/bin/chisel-diff"

##@ checks

.PHONY: test
test:  ## Run the unit tests with the race detector (the real chisel ones skip without `chisel`)
	@for m in $(MODULES); do \
		if command -v gotest >/dev/null 2>&1; then \
			(cd $$m && gotest -race ./...) || exit 1; \
		else \
			(cd $$m && go test -race ./...) || exit 1; \
		fi; \
	done

.PHONY: e2e
e2e:  ## Run the end-to-end test (needs `chisel` + network; override CHISEL=..)
	CHISEL_DIFF_E2E=1 go test -tags e2e -count=1 -v ./e2e/...

.PHONY: lint
lint:  ## go vet + staticcheck + deadcode + gofmt check (no writes)
	@for m in $(MODULES); do \
		(cd $$m && go vet ./... && go run $(STATICCHECK) ./...) || exit 1; \
	done
	@out=$$(go run $(DEADCODE) -test ./... | grep -v -E '^pkg/|/chisel-diff/pkg@'); \
	if [ -n "$$out" ]; then echo "Unreachable code:"; echo "$$out"; exit 1; fi
	@out=$$(gofmt -s -l ./cmd ./internal ./pkg ./e2e version.go); \
	if [ -n "$$out" ]; then echo "Unformatted files:"; echo "$$out"; exit 1; fi
	@# go refuses to run or install <module>@<version> when its go.mod has one.
	@if grep -q '^replace' go.mod; then echo "go.mod has a replace directive"; exit 1; fi

.PHONY: format
format:  ## gofmt the tree in place
	gofmt -s -w ./cmd ./internal ./pkg ./e2e version.go

.PHONY: cover
cover:  ## Coverage profile + HTML report (cover.out, cover.html) per module
	@for m in $(MODULES); do \
		(cd $$m && go test -coverpkg=./... -coverprofile=cover.out -race ./... \
			&& go tool cover -func=cover.out \
			&& go tool cover -html=cover.out -o cover.html) || exit 1; \
	done

.PHONY: verify
verify: lint test  ## Pre-commit gate: lint + test
	@echo "All checks passed."

.PHONY: clean
clean:  ## Remove build artefacts
	rm -f ./bin/chisel-diff
	rm -f ./cover.out ./cover.html ./pkg/cover.out ./pkg/cover.html
