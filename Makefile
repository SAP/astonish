# Auto-load .env files if present (credentials, DSN, provider config).
# .env for shared defaults, .env.local for per-developer secrets.
# Both are gitignored. Existing shell env vars take precedence.
-include .env
-include .env.local
export

# Inside a Code Cloud session the root filesystem is fuse-overlayfs, which
# cannot hold overlay whiteout files (.wh.*) that Astonish's layers need.
# Keep the inner Astonish's layers/uppers on the session data folder unless
# ASTONISH_SANDBOX_DIR is already set (shell or .env).
ifeq ($(origin ASTONISH_SANDBOX_DIR),undefined)
ifneq ($(wildcard /astonish/session-data),)
export ASTONISH_SANDBOX_DIR := /astonish/session-data/astonish
endif
endif

# Use bash for recipe execution — we rely on `set -o pipefail`, `[[`, etc.
SHELL := /bin/bash

# Variables
BINARY_NAME = astonish
WEB_DIR = web
VERSION ?= dev
DOCKER_REGISTRY ?= ghcr.io/sap
DEV_TAG ?= dev
# Host arch mapped to Docker/Go arch (x86_64→amd64, aarch64/arm64→arm64).
DEV_ARCH ?= $(shell uname -m | sed 's/x86_64/amd64/' | sed 's/aarch64/arm64/')

# Default target
all: build-all

# Help
help:
	@echo "Usage:"
	@echo "  make build           - Build the Go binary only"
	@echo "  make build-treesitter-lib - Build native tree-sitter shared library"
	@echo "  make build-ui        - Build the React UI (web/dist)"
	@echo "  make build-extension - Build the Chrome MV3 extension (extension/dist)"
	@echo "  make build-all       - Build UI first, then Go binary"
	@echo "  make dev-reinstall   - Rebuild, refresh Docker sandbox, reinstall and start daemon"
	@echo "  make run             - Run the Go application"
	@echo "  make daemon          - Run Astonish (serves Studio UI)"
	@echo "  make daemon-dev      - Run with live UI reload"
	@echo "  make test            - Run full untagged Go suite + frontend tests"
	@echo "  make test-pr         - Run fast review Go selection + frontend tests (Linux container on macOS)"
	@echo "  make test-pr-linux   - Run test-pr inside the Linux test-runner container"
	@echo "  make test-controlled - Run manifest-listed controlled integration journeys"
	@echo "  make test-unified-files - Strict shared-files acceptance (Docker + Kubernetes)"
	@echo "  make test-compute-lifecycle - Strict warm compute acceptance (Docker + Kubernetes)"
	@echo "  make model-eval     - Compare models on real tasks against the local daemon (:9393, paid calls)"
	@echo "  make model-eval-health - Health check: 3 models x complex scenarios x REPS=3 vs the accepted baseline (hours, paid calls)"
	@echo "  make test-unit       - Same as 'make test'"
	@echo "  make test-integration - Run integration tests (needs ASTONISH_TEST_DSN)"
	@echo "  make test-e2e        - Run E2E tests (needs live LLM + DB + e2e k8s infra)"
	@echo "  make test-e2e-sqlite - Run E2E tests with SQLite backend (no DB needed, needs k8s)"
	@echo "  make test-e2e-inspect - Run E2E tests in shared mode (browse sessions in UI after run)"
	@echo "  make test-e2e-inspect-stop - Stop the inspector started by 'test-e2e-inspect'"
	@echo "  make e2e-k8s-up      - Provision isolated k8s sandbox infra for e2e tests"
	@echo "  make e2e-k8s-down    - Tear down e2e k8s sandbox infra"
	@echo "  make install         - Install the binary to ~/bin"
	@echo "  make clean           - Clean up build artifacts"
	@echo "  make update-mcp-stars - Update MCP store GitHub star counts"
	@echo ""
	@echo "Docker Test Environment:"
	@echo "  make e2e-env-up      - Start isolated test environment"
	@echo "  make e2e-env-down    - Stop test environment"
	@echo "  make e2e-env-rebuild - Rebuild and restart test environment"
	@echo ""
	@echo "Desktop app (Tauri):"
	@echo "  make desktop-sidecar     - Build the astonish sidecar for the Tauri app"
	@echo "  make desktop-dev         - Run the desktop app in dev mode (Vite on :1420)"
	@echo "  make desktop-build-debug - Build an unsigned debug Astonish.app"
	@echo "  make desktop-dmg         - Build an ad-hoc signed Astonish.dmg (DESKTOP_UNIVERSAL=1 for arm64+x86_64)"
	@echo "  make desktop-smoke       - Run the desktop engine + app smoke tests"
	@echo ""
	@echo "Kubernetes Platform Init:"
	@echo "  make platform-init PLATFORM_HOST=<host> PLATFORM_USER=<user> PLATFORM_PASSWORD=<pass>"
	@echo "                       - Run 'astonish platform init' inside the cluster"
	@echo "  make create-secrets K8S_NAMESPACE=<ns> PLATFORM_DSN=<dsn>"
	@echo "                       - Create astonish-secrets (master-key, jwt-secret, platform-dsn)"
	@echo ""
	@echo "Local Kubernetes + PostgreSQL (colima k3s, images via ttl.sh):"
	@echo "  make k8s-local-up      - Build+push images, install PostgreSQL+pgvector, secrets, helm deploy, expose localhost:9494"
	@echo "  make k8s-local-images  - Build+push astonish + sandbox-base to ttl.sh (K8S_LOCAL_SKIP_UI=1 reuses web/dist)"
	@echo "  make k8s-local-deploy  - helm upgrade with the last pushed images (+ localhost exposure)"
	@echo "  Studio/API: http://localhost:9494  (login dev@astonish.local / AstonishDev123!)"
	@echo "  make k8s-local-expose  - (Re)publish the API on localhost:9494 via k3s servicelb"
	@echo "  make k8s-local-seed    - Ensure the dev admin user exists (part of k8s-local-up)"
	@echo "  make k8s-local-token   - Print a bearer token for the dev admin"
	@echo "  make k8s-local-status / k8s-local-logs / k8s-local-psql"
	@echo "  make k8s-local-down    - Remove Astonish (keep PostgreSQL data + secrets)"
	@echo "  make k8s-local-destroy - Remove everything including PostgreSQL data"
	@echo ""
	@echo "Docker Production (Persistent Data):"
	@echo "  make docker-up       - Start persistent container (maps ./.astonish-data)"
	@echo "  make docker-down     - Stop persistent container"
	@echo "  make docker-rebuild  - Rebuild and restart persistent container"
	@echo ""
	@echo "Sandbox (Docker OverlayFS + Kubernetes images):"
	@echo "  make build-linux       - Cross-compile Linux amd64 binary"
	@echo "  make build-linux-arm64 - Cross-compile Linux arm64 binary"
	@echo "  make sandbox-entrypoint - Generate astonish-sandbox-entrypoint script (host)"
	@echo "  make sandbox-base-tools - Regenerate docker/sandbox-base/astonish-base-tools.sh"
	@echo "  make docker-sandbox-base - Build+LOAD local sandbox-base image (native arch)"
	@echo ""
	@echo "OpenShell Sandbox:"
	@echo "  make docker-sandbox-openshell - Build the OpenShell sandbox image"
	@echo "  make proto-gen                - Regenerate gRPC stubs from vendored protos"
	@echo "  make helm-deps                - Update Helm subchart dependencies"
	@echo ""
	@echo "Registry Push (multi-arch, requires docker login + buildx):"
	@echo "  make push-dev                      - Build+push astonish:dev (multi-arch)"
	@echo "  make push-sandbox-base-dev         - Build+push astonish-sandbox-base:dev (multi-arch)"
	@echo "  make push-sandbox-openshell-dev    - Build+push astonish-sandbox-openshell:dev (multi-arch)"
	@echo "  make push-all-dev                  - Push all dev images"
	@echo ""
	@echo "Registry Push (fast single-arch, dev iteration):"
	@echo "  make push-dev-fast                      - Build+push astonish:dev (native arch only)"
	@echo "  make push-sandbox-base-dev-fast         - Build+push sandbox-base:dev (native arch only)"
	@echo "  make push-sandbox-openshell-dev-fast    - Build+push sandbox-openshell:dev (native arch only)"
	@echo "  make push-all-dev-fast                  - Push all dev images (native arch only)"

# Build the Go binary only
build:
	@echo "Building Go binary..."
	go build -o $(BINARY_NAME) .
	@echo "Go binary built successfully: $(BINARY_NAME)"

build-treesitter-lib:
	$(MAKE) -C pkg/codeintel/native

# Regenerate the embedded tree-sitter C sources that local code mode compiles
# on first run. Run after changing grammar versions, then bump embed.Version.
treesitter-embed:
	$(MAKE) -C pkg/codeintel/native embed

# Build the React UI
build-ui:
	@echo "Building React UI..."
	@rm -rf $(WEB_DIR)/dist
	cd $(WEB_DIR) && npm install && npm run build
	@touch $(WEB_DIR)/embed.go
	@echo "React UI built successfully: $(WEB_DIR)/dist"

# Astonish desktop app (Tauri v2) — see docs/architecture/desktop-app.md
.PHONY: desktop-sidecar desktop-dev desktop-build-debug desktop-dmg desktop-smoke
desktop-sidecar:
	bash desktop/scripts/prepare-sidecar.sh

desktop-dev: desktop-sidecar
	cd $(WEB_DIR) && npm install
	cd desktop && npm install && npm run dev

desktop-build-debug: desktop-sidecar
	cd $(WEB_DIR) && npm install
	cd desktop && npm install && npm run build:debug
	@echo "Debug app: desktop/src-tauri/target/debug/bundle/macos/Astonish.app"

desktop-dmg:
	bash desktop/scripts/build-dmg.sh

desktop-smoke:
	bash tests/desktopsmoke/engine.sh
	bash tests/desktopsmoke/app.sh

# Build the Chrome MV3 side-panel extension
build-extension:
	@echo "Building Chrome extension..."
	cd extension && npm ci && npm run build
	@echo "Chrome extension built successfully: extension/dist"

# Build everything: UI first, then Go binary
build-all: setup-hooks ent-generate build-ui build-extension build
	@echo "Full build complete!"

# Explicitly serial even with make -j; stop at the first failed stage.
.PHONY: dev-reinstall
dev-reinstall:
	$(MAKE) -j1 build-all
	$(MAKE) -j1 docker-sandbox-base
	./$(BINARY_NAME) sandbox refresh
	./$(BINARY_NAME) daemon stop
	./$(BINARY_NAME) daemon uninstall
	./$(BINARY_NAME) daemon install
	./$(BINARY_NAME) daemon start

# Setup git hooks (runs automatically on first build). Uses core.hooksPath so
# updates to .githooks/pre-commit apply without re-copying into .git/hooks.
setup-hooks:
	@chmod +x .githooks/pre-commit
	@git config core.hooksPath .githooks
	@echo "✓ Git hooks path set to .githooks (golangci-lint required on commit)"

# Match CI: verify config schema, then lint (version from .golangci-version).
lint:
	@required=$$(tr -d '[:space:]' < .golangci-version | sed 's/^v//'); \
	if ! command -v golangci-lint >/dev/null 2>&1; then \
		echo "golangci-lint not found — install v$$required (see CONTRIBUTING.md)"; exit 1; \
	fi; \
	installed=$$(golangci-lint version 2>/dev/null | sed -n 's/.*version \([0-9][0-9.]*\).*/\1/p' | head -1); \
	req_mm=$$(echo "$$required" | cut -d. -f1,2); \
	inst_mm=$$(echo "$$installed" | cut -d. -f1,2); \
	if [ "$$inst_mm" != "$$req_mm" ]; then \
		echo "golangci-lint v$$installed != required v$$required (CI)"; exit 1; \
	fi; \
	golangci-lint config verify; \
	golangci-lint run --timeout=5m

# Run the application
run:
	@echo "Running Go application..."
	go run .

# Run Astonish (production mode - serves built Studio UI)
daemon: build-ui
	@echo "Starting Astonish..."
	go run . daemon run

# Run in dev mode (Go backend + Vite dev server)
daemon-dev:
	@echo "Starting Astonish (dev mode)..."
	@echo "  Backend: http://localhost:9393"
	@echo "  Frontend: http://localhost:5173"
	@echo ""
	@echo "Run 'cd web && npm run dev' in another terminal for live UI reload"
	go run . daemon run

# Run the full untagged Go suite (unit + controlled integration) and frontend.
# test-unit is retained as a compatibility alias, not a unit-only selection.
test: test-unit

test-unit:
	@echo "Running full untagged Go tests..."
	go test ./...
	@echo "Running frontend tests..."
	cd $(WEB_DIR) && npm test -- --run
	@echo "All untagged Go and frontend tests passed!"

# Review selection intentionally omits controlled integration; see docs/TESTING.md.
# Several fast-tier roots need Linux (shared file service, openat2, Linux
# fixture stages). On macOS test-pr delegates to the identical test-pr-native
# commands inside a privileged Linux container (scripts/test-pr-linux.sh).
.PHONY: test-pr test-pr-native test-pr-linux test-controlled
ifeq ($(shell uname -s),Darwin)
test-pr: test-pr-linux
else
test-pr: test-pr-native
endif

test-pr-native:
	python3 -m unittest discover -s tests/testtiers -p '*_test.py'
	python3 tests/testtiers/runner.py fast --count 1
	cd $(WEB_DIR) && npm test -- --run

test-pr-linux:
	./scripts/test-pr-linux.sh

test-controlled:
	python3 tests/testtiers/runner.py controlled --count 1

# Strict shared-files release gate: both real backends are mandatory by default.
# These commands neither provision a cluster nor treat missing prerequisites as pass.
UNIFIED_FILES_BACKEND ?= all
.PHONY: test-unified-files test-compute-lifecycle
test-unified-files:
	python3 -B tests/e2eboot/bots_acceptance_driver.py --stage unified-files --backend $(UNIFIED_FILES_BACKEND) --report /tmp/astonish-unified-files-$(UNIFIED_FILES_BACKEND).json

test-compute-lifecycle:
	python3 -B tests/e2eboot/bots_acceptance_driver.py --stage compute-lifecycle --backend $(UNIFIED_FILES_BACKEND) --report /tmp/astonish-compute-$(UNIFIED_FILES_BACKEND).json

# Model comparison harness (docs/architecture/testing.md). Runs the same tasks
# on several models against the already-running local daemon; real, paid model
# calls, so MODELS and SCENARIOS are required (csv, or all).
# Example: make model-eval MODELS=qwen-3.8-27b SCENARIOS=chat-apple-news REPS=1
.PHONY: model-eval
model-eval:
	go run ./tests/modeleval -base $(or $(BASE),http://localhost:9393) -models "$(MODELS)" -scenarios "$(SCENARIOS)" -reps $(or $(REPS),3) -variant $(or $(VARIANT),baseline) $(if $(BASELINE),-baseline $(BASELINE)) $(if $(KEEP),-keep)

# Health check (tests/modeleval/HEALTH-CHECK.md): the agreed models and the
# complex scenarios, 3 repetitions, compared with the accepted baseline when
# there is one (NOBASELINE=1 skips the comparison). Several hours of paid calls. Accept a valid run afterwards with
#   go run ./tests/modeleval -accept .model-eval/latest
HEALTH_MODELS ?= opus-5.5,deepseek-v4.1-flash,qwen-3.8-27b
HEALTH_SCENARIOS ?= factory-task-tracker,chat-research-app,chat-data-pipeline,bot-competitor-watch,bot-apple-news
.PHONY: model-eval-health
model-eval-health:
	go run ./tests/modeleval -base $(or $(BASE),http://localhost:9393) -models "$(HEALTH_MODELS)" -scenarios "$(HEALTH_SCENARIOS)" -reps $(or $(REPS),3) -variant $(or $(VARIANT),health) $(if $(NOBASELINE),,$(if $(BASELINE),-baseline $(BASELINE),$(if $(wildcard .model-eval/accepted.txt),-baseline accepted)))

# PTY/Bot acceptance tests — slow, launch real child processes in pseudo-terminals.
# Excluded from CI (gated behind the `pty` build tag); run locally.
.PHONY: test-pty
test-pty:
	@echo "Running PTY/Bot acceptance tests (local only)..."
	go test -tags=pty -timeout=15m ./cmd/astonish/...
	@echo "PTY tests passed!"

# Integration tests — need Postgres (ASTONISH_TEST_DSN)
test-integration:
	@if [ -z "$$ASTONISH_TEST_DSN" ]; then \
		echo "ERROR: ASTONISH_TEST_DSN required. Example: export ASTONISH_TEST_DSN=postgres://user:pass@localhost:5432/testdb"; exit 1; fi
	@echo "Running integration tests..."
	go test -tags=integration -count=1 -timeout=10m ./...
	@echo "Integration tests passed!"

# Strict security acceptance: registered tracks only, both storage backends.
SECURITY_TRACK ?= urgent
SECURITY_STORAGE ?= both
SECURITY_RUNTIME ?= k8s
.PHONY: test-security test-security-preflight
# Validates selection and environment before cleanup. kubectl calls are read-only.
test-security-preflight:
	@ASTONISH_SECURITY_TRACK="$$SECURITY_TRACK" ASTONISH_E2E_BACKEND="$$SECURITY_STORAGE" ASTONISH_E2E_SANDBOX_BACKEND="$$SECURITY_RUNTIME" node tests/scenarios/parse-run.mjs --security-selection
	@for backend in postgres sqlite; do \
		ASTONISH_SECURITY_PREFLIGHT=1 ASTONISH_E2E_BACKEND=$$backend ASTONISH_E2E_SANDBOX_BACKEND="$$SECURITY_RUNTIME" go test -tags=e2e -count=1 -run '^TestSecurityPreflightEnvironment$$' ./tests/e2eboot || exit 1; \
	done
	@command -v kubectl >/dev/null || { echo "BLOCKED: kubectl required"; exit 1; }
	@for ns in "$$ASTONISH_E2E_CONTROL_PLANE_NAMESPACE" "$$ASTONISH_E2E_SANDBOX_NAMESPACE"; do \
		kubectl --request-timeout=10s get namespace "$$ns" >/dev/null || exit 1; \
	done
	@for pvc in astonish-layers astonish-uppers; do \
		phase=$$(kubectl --request-timeout=10s -n "$$ASTONISH_E2E_SANDBOX_NAMESPACE" get pvc "$$pvc" -o 'jsonpath={.status.phase}') || exit 1; \
		test "$$phase" = Bound || { echo "BLOCKED: dedicated sandbox PVC is not Bound"; exit 1; }; \
	done

test-security: test-security-preflight
	@set -o pipefail; \
	export ASTONISH_SECURITY_TRACK="$$SECURITY_TRACK" ASTONISH_E2E_SANDBOX_BACKEND="$$SECURITY_RUNTIME"; \
	ASTONISH_SECURITY_REVISION=$$(git rev-parse HEAD) || exit 1; \
	if ! git diff --quiet HEAD --; then ASTONISH_SECURITY_REVISION="$$ASTONISH_SECURITY_REVISION-dirty"; fi; \
	export ASTONISH_SECURITY_REVISION; \
	for backend in postgres sqlite; do \
		export ASTONISH_E2E_BACKEND=$$backend; \
		pattern='^TestE2E_SecurityUrgent'; \
		if [ "$$backend" = postgres ]; then pattern='^(TestE2E_SecurityUrgent|TestE2E_SecurityPostgresFirstRunSetup$$)'; fi; \
		command=(go test -tags=e2e -count=1 -p 1 -timeout=15m -json -run "$$pattern" ./tests/e2e/chat_auth); \
		printf -v ASTONISH_SECURITY_TEST_COMMAND '%q ' "$${command[@]}"; export ASTONISH_SECURITY_TEST_COMMAND; \
		results=$$(mktemp /tmp/astonish-security-$$backend.XXXXXX) || exit 1; \
		echo "Security $$SECURITY_TRACK backend=$$backend runtime=$$SECURITY_RUNTIME revision=$$ASTONISH_SECURITY_REVISION results=$$results"; \
		ASTONISH_SECURITY_ACCEPTANCE=1 "$${command[@]}" > "$$results"; test_status=$$?; \
		ASTONISH_SCENARIO_OUTPUT="$$results.report.json" node tests/scenarios/parse-run.mjs "$$results" --strict-security; parse_status=$$?; \
		if [ $$test_status -ne 0 ] || [ $$parse_status -ne 0 ]; then exit 1; fi; \
	done

# E2E tests — need Postgres + live LLM provider + kubectl (for sandbox tests)
# Each test bootstraps a full platform (fresh DB, real server, real auth).
# -p 1 serializes packages to avoid Postgres role creation races.
test-e2e:
	@if [ -z "$$ASTONISH_TEST_DSN" ]; then echo "ERROR: ASTONISH_TEST_DSN required"; exit 1; fi
	@which kubectl >/dev/null 2>&1 || { echo "ERROR: kubectl not found in PATH (required for e2e sandbox preflight)"; exit 1; }
	@CP_NS="$${ASTONISH_E2E_CONTROL_PLANE_NAMESPACE:-astonish}"; \
	SB_NS="$${ASTONISH_E2E_SANDBOX_NAMESPACE:-astonish-sandbox}"; \
	echo "Preflight: verifying e2e k8s infra ($$CP_NS + $$SB_NS)..."; \
	for NS in "$$CP_NS" "$$SB_NS"; do \
		if ! kubectl get ns "$$NS" >/dev/null 2>&1; then \
			echo ""; \
			echo "ERROR: e2e k8s infra not found — namespace \"$$NS\" missing."; \
			echo ""; \
			echo "  Provision it with:    make e2e-k8s-up"; \
			echo "  Tear it down with:    make e2e-k8s-down"; \
			echo ""; \
			echo "  Override namespaces by setting ASTONISH_E2E_CONTROL_PLANE_NAMESPACE"; \
			echo "  and ASTONISH_E2E_SANDBOX_NAMESPACE in .env (defaults: astonish, astonish-sandbox)."; \
			echo ""; \
			exit 1; \
		fi; \
	done; \
	for PVC in astonish-layers astonish-uppers; do \
		if ! kubectl get pvc -n "$$SB_NS" "$$PVC" >/dev/null 2>&1; then \
			echo ""; \
			echo "ERROR: e2e k8s infra incomplete — PVC \"$$PVC\" missing in namespace \"$$SB_NS\"."; \
			echo "  Re-provision with:    make e2e-k8s-up"; \
			echo ""; \
			exit 1; \
		fi; \
	done; \
	echo "Preflight OK."
	@echo ""
	@echo "Running E2E tests (~26 tests, typically 5-15 min)..."
	@set -o pipefail; go test -tags=e2e -count=1 -p 1 -timeout=15m \
		$(if $(RUN),-run $(RUN)) $(if $(VERBOSE),-v) -json ./tests/e2e/... \
		| node tests/scenarios/stream.mjs /tmp/e2e-results.json; \
	RESULT=$$?; \
	node tests/scenarios/parse-run.mjs /tmp/e2e-results.json; \
	exit $$RESULT

# E2E with SQLite backend — same tests, no PostgreSQL required.
# Still requires K8s for sandbox-dependent tests.
test-e2e-sqlite:
	@which kubectl >/dev/null 2>&1 || { echo "ERROR: kubectl not found in PATH (required for e2e sandbox preflight)"; exit 1; }
	@CP_NS="$${ASTONISH_E2E_CONTROL_PLANE_NAMESPACE:-astonish}"; \
	SB_NS="$${ASTONISH_E2E_SANDBOX_NAMESPACE:-astonish-sandbox}"; \
	echo "Preflight: verifying e2e k8s infra ($$CP_NS + $$SB_NS)..."; \
	for NS in "$$CP_NS" "$$SB_NS"; do \
		if ! kubectl get ns "$$NS" >/dev/null 2>&1; then \
			echo ""; \
			echo "ERROR: e2e k8s infra not found — namespace \"$$NS\" missing."; \
			echo "  Provision it with:    make e2e-k8s-up"; \
			echo ""; \
			exit 1; \
		fi; \
	done; \
	for PVC in astonish-layers astonish-uppers; do \
		if ! kubectl get pvc -n "$$SB_NS" "$$PVC" >/dev/null 2>&1; then \
			echo ""; \
			echo "ERROR: e2e k8s infra incomplete — PVC \"$$PVC\" missing in namespace \"$$SB_NS\"."; \
			echo "  Re-provision with:    make e2e-k8s-up"; \
			echo ""; \
			exit 1; \
		fi; \
	done; \
	echo "Preflight OK."
	@echo ""
	@echo "Running E2E tests with SQLite backend (~26 tests, typically 5-15 min)..."
	@set -o pipefail; ASTONISH_E2E_BACKEND=sqlite go test -tags=e2e -count=1 -p 1 -timeout=15m \
		$(if $(RUN),-run $(RUN)) $(if $(VERBOSE),-v) -json ./tests/e2e/... \
		| node tests/scenarios/stream.mjs /tmp/e2e-results-sqlite.json; \
	RESULT=$$?; \
	node tests/scenarios/parse-run.mjs /tmp/e2e-results-sqlite.json; \
	exit $$RESULT

# E2E k8s sandbox infrastructure — provision/destroy the isolated namespaces,
# PVCs, RBAC, and seeded @base layer used by sandbox-aware E2E tests.
#
# Namespace layout (DEDICATED to e2e — never reuse a live install):
#   control plane: astonishe2e
#   sandbox:       astonishe2e-sandbox
#
# Tests run on the host using your kubeconfig; the chart's api/worker pods
# are scaled to 0 (we only need the sandbox slice). See
# deploy/helm/astonish/values-e2e.yaml for details.
E2E_K8S_RELEASE := astonishe2e
E2E_K8S_NS := astonishe2e
E2E_K8S_SANDBOX_NS := astonishe2e-sandbox

e2e-k8s-up:
	@which helm >/dev/null 2>&1 || { echo "ERROR: helm not found in PATH"; exit 1; }
	@which kubectl >/dev/null 2>&1 || { echo "ERROR: kubectl not found in PATH"; exit 1; }
	@echo "Provisioning isolated e2e k8s infra ($(E2E_K8S_NS) + $(E2E_K8S_SANDBOX_NS))..."
	helm upgrade --install $(E2E_K8S_RELEASE) deploy/helm/astonish \
		-n $(E2E_K8S_NS) --create-namespace \
		-f deploy/helm/astonish/values-e2e.yaml \
		--history-max=3 \
		--wait --timeout=10m
	@echo "Patching NFS server (if present) to tolerate disk-pressure (prevents cleanup deadlock)..."
	-kubectl -n nfs-system patch deployment nfs-server --type=json -p='[{"op":"add","path":"/spec/template/spec/tolerations/-","value":{"key":"node.kubernetes.io/disk-pressure","effect":"NoSchedule","operator":"Exists"}}]' 2>/dev/null || true
	@echo "Verifying seeded @base layer..."
	@E2E_K8S_SANDBOX_NS=$(E2E_K8S_SANDBOX_NS) scripts/verify-e2e-seed.sh
	@echo "E2E k8s infra ready."

e2e-k8s-down:
	@which helm >/dev/null 2>&1 || { echo "ERROR: helm not found in PATH"; exit 1; }
	@which kubectl >/dev/null 2>&1 || { echo "ERROR: kubectl not found in PATH"; exit 1; }
	@echo "Tearing down e2e k8s infra..."
	-helm uninstall $(E2E_K8S_RELEASE) -n $(E2E_K8S_NS) 2>/dev/null
	-kubectl delete pods --all -n $(E2E_K8S_SANDBOX_NS) --force --grace-period=0 --ignore-not-found 2>/dev/null
	-kubectl delete ns $(E2E_K8S_NS) --ignore-not-found
	-kubectl delete ns $(E2E_K8S_SANDBOX_NS) --ignore-not-found
	@echo "Pruning unused containerd images on nodes (best effort)..."
	-for node in $$(kubectl get nodes -o name 2>/dev/null); do \
		kubectl debug $$node -it --image=alpine -- chroot /host sh -c 'crictl rmi --prune 2>/dev/null || true' 2>/dev/null || true; \
	done
	@echo "E2E k8s infra removed."

# ===========================================================================
# E2E OpenShell sandbox infrastructure — provision/destroy the OpenShell
# gateway and sandbox namespace for E2E tests against the OpenShell backend.
#
# Namespace layout (DEDICATED to e2e — never reuse a live install):
#   control plane: astonishe2eos        (OpenShell gateway pod lives here)
#   sandbox:       astonishe2eos-sandbox (sandbox pods spawned by gateway)
#
# The chart's api/worker pods are scaled to 0 — tests run in-process on the
# host (same pattern as K8s e2e). Only the OpenShell gateway is deployed.
# ===========================================================================
E2E_OS_RELEASE := astonishe2eos
E2E_OS_NS := astonishe2eos
E2E_OS_SANDBOX_NS := astonishe2eos-sandbox

e2e-openshell-up:
	@which helm >/dev/null 2>&1 || { echo "ERROR: helm not found in PATH"; exit 1; }
	@which kubectl >/dev/null 2>&1 || { echo "ERROR: kubectl not found in PATH"; exit 1; }
	@echo "Pulling OpenShell subchart dependency..."
	helm dependency update deploy/helm/astonish
	@echo "Deploying OpenShell e2e infra ($(E2E_OS_NS) + $(E2E_OS_SANDBOX_NS))..."
	helm upgrade --install $(E2E_OS_RELEASE) deploy/helm/astonish \
		-n $(E2E_OS_NS) --create-namespace \
		-f deploy/helm/astonish/values-e2e-openshell.yaml \
		--history-max=3 \
		--wait --timeout=10m
	@echo "Verifying OpenShell gateway is Running..."
	@for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do \
		PHASE=$$(kubectl get pod -n $(E2E_OS_NS) -l app.kubernetes.io/name=openshell \
			-o jsonpath='{.items[0].status.phase}' 2>/dev/null); \
		if [ "$$PHASE" = "Running" ]; then break; fi; \
		if [ $$i -eq 15 ]; then \
			echo "ERROR: OpenShell gateway not Running after 45s."; \
			kubectl get pods -n $(E2E_OS_NS); \
			exit 1; \
		fi; \
		sleep 3; \
	done
	@echo "OpenShell e2e infra ready."
	@echo "  Gateway: $(E2E_OS_RELEASE)-openshell.$(E2E_OS_NS).svc.cluster.local:8080"

e2e-openshell-down:
	@which helm >/dev/null 2>&1 || { echo "ERROR: helm not found in PATH"; exit 1; }
	@which kubectl >/dev/null 2>&1 || { echo "ERROR: kubectl not found in PATH"; exit 1; }
	@echo "Tearing down OpenShell e2e infra..."
	-helm uninstall $(E2E_OS_RELEASE) -n $(E2E_OS_NS) 2>/dev/null
	-kubectl delete pods --all -n $(E2E_OS_SANDBOX_NS) --force --grace-period=0 --ignore-not-found 2>/dev/null
	-kubectl delete ns $(E2E_OS_NS) --ignore-not-found
	-kubectl delete ns $(E2E_OS_SANDBOX_NS) --ignore-not-found
	@echo "OpenShell e2e infra removed."

# Run E2E tests against the OpenShell backend.
# Requires: ASTONISH_TEST_DSN, provider API key, OpenShell gateway Running.
#
# The tests run on the host, so we port-forward the in-cluster gateway to
# localhost:18080 for the duration of the run. This avoids requiring the host
# to resolve cluster-internal DNS names.
E2E_OS_LOCAL_PORT := 18080

test-e2e-openshell:
	@if [ -z "$$ASTONISH_TEST_DSN" ]; then echo "ERROR: ASTONISH_TEST_DSN required"; exit 1; fi
	@which kubectl >/dev/null 2>&1 || { echo "ERROR: kubectl not found in PATH"; exit 1; }
	@echo "Preflight: verifying OpenShell gateway is Running..."
	@PHASE=$$(kubectl get pod -n $(E2E_OS_NS) -l app.kubernetes.io/name=openshell \
		-o jsonpath='{.items[0].status.phase}' 2>/dev/null); \
	if [ "$$PHASE" != "Running" ]; then \
		echo ""; \
		echo "ERROR: OpenShell gateway not Running (phase=$$PHASE)."; \
		echo "  Provision it with:    make e2e-openshell-up"; \
		echo "  Tear it down with:    make e2e-openshell-down"; \
		echo ""; \
		exit 1; \
	fi
	@echo "Preflight OK — OpenShell gateway Running."
	@echo ""
	@echo "Starting port-forward to OpenShell gateway (localhost:$(E2E_OS_LOCAL_PORT) → gateway:8080)..."
	@kubectl port-forward -n $(E2E_OS_NS) \
		svc/$(E2E_OS_RELEASE)-openshell $(E2E_OS_LOCAL_PORT):8080 \
		>/dev/null 2>&1 & PF_PID=$$!; \
	sleep 2; \
	if ! kill -0 $$PF_PID 2>/dev/null; then \
		echo "ERROR: port-forward failed to start."; \
		exit 1; \
	fi; \
	echo "Port-forward running (PID $$PF_PID)."; \
	echo ""; \
	echo "Running E2E tests against OpenShell backend (~44 tests, typically 10-20 min)..."; \
	set -o pipefail; \
	ASTONISH_E2E_SANDBOX_BACKEND=openshell \
	ASTONISH_E2E_SANDBOX_NAMESPACE=$(E2E_OS_SANDBOX_NS) \
	ASTONISH_E2E_CONTROL_PLANE_NAMESPACE=$(E2E_OS_NS) \
	ASTONISH_E2E_OPENSHELL_GATEWAY=localhost:$(E2E_OS_LOCAL_PORT) \
	go test -tags=e2e -count=1 -p 1 -timeout=20m \
		$(if $(RUN),-run $(RUN)) $(if $(VERBOSE),-v) -json ./tests/e2e/... \
		| node tests/scenarios/stream.mjs /tmp/e2e-openshell-results.json; \
	RESULT=$$?; \
	kill $$PF_PID 2>/dev/null || true; \
	node tests/scenarios/parse-run.mjs /tmp/e2e-openshell-results.json; \
	exit $$RESULT

# E2E inspector mode — long-lived single-instance for post-run UI inspection.
#
# Boots a long-lived in-process StudioServer (port 9394) and runs the entire
# e2e suite against it. After the run, the server keeps running so you can
# log into the UI and browse every chat session created during the run.
#
# Usage:
#   make test-e2e-inspect       # boot inspector + run suite + leave running
#   make test-e2e-inspect-stop  # gracefully stop the inspector
#
# The platform DB (suffix=e2einspect) is dropped & re-created on every
# `test-e2e-inspect` invocation — each run starts fresh.
E2E_INSPECT_BIN := bin/e2e-inspector
E2E_INSPECT_LOG := /tmp/astonish-e2e-inspect.log
E2E_INSPECT_PORT := 9394

# Inspector links the full StudioServer (pkg/...), so any change to backend
# code (chat runner, handlers, agent) MUST trigger a rebuild — otherwise
# tests run against a stale binary and silently mask backend regressions.
# See: 2026-05-23 CHAT-067 stale-inspector incident.
E2E_INSPECT_DEPS := $(shell find tools/e2e-inspector tests/e2eboot pkg cmd -name '*.go' -not -name '*_test.go' 2>/dev/null)

$(E2E_INSPECT_BIN): $(E2E_INSPECT_DEPS)
	@mkdir -p $(@D)
	go build -o $@ ./tools/e2e-inspector

test-e2e-inspect: $(E2E_INSPECT_BIN)
	@if [ -z "$$ASTONISH_TEST_DSN" ]; then echo "ERROR: ASTONISH_TEST_DSN required"; exit 1; fi
	@which kubectl >/dev/null 2>&1 || { echo "ERROR: kubectl not found in PATH (required for e2e sandbox preflight)"; exit 1; }
	@CP_NS="$${ASTONISH_E2E_CONTROL_PLANE_NAMESPACE:-astonish}"; \
	SB_NS="$${ASTONISH_E2E_SANDBOX_NAMESPACE:-astonish-sandbox}"; \
	echo "Preflight: verifying e2e k8s infra ($$CP_NS + $$SB_NS)..."; \
	for NS in "$$CP_NS" "$$SB_NS"; do \
		kubectl get ns "$$NS" >/dev/null 2>&1 || { echo "ERROR: namespace $$NS missing — run 'make e2e-k8s-up' first"; exit 1; }; \
	done; \
	for PVC in astonish-layers astonish-uppers; do \
		kubectl get pvc -n "$$SB_NS" "$$PVC" >/dev/null 2>&1 || { echo "ERROR: PVC $$PVC missing in $$SB_NS"; exit 1; }; \
	done; \
	echo "Preflight OK."
	@if [ -f /tmp/astonish-e2e-inspect.json ] && kill -0 $$(node -e "console.log(JSON.parse(require('fs').readFileSync('/tmp/astonish-e2e-inspect.json')).pid)" 2>/dev/null) 2>/dev/null; then \
		echo "Inspector already running. Stop it first with: make test-e2e-inspect-stop"; \
		exit 1; \
	fi
	@rm -f /tmp/astonish-e2e-inspect.json /tmp/astonish-e2e-inspect.secret
	@echo ""
	@echo "Draining any sandbox pods left over from previous runs..."
	@$(E2E_INSPECT_BIN) --stop-pods 2>&1 | sed 's/^/  /'
	@echo ""
	@echo "Starting e2e inspector on port $(E2E_INSPECT_PORT) (log: $(E2E_INSPECT_LOG))..."
	@nohup $(E2E_INSPECT_BIN) > $(E2E_INSPECT_LOG) 2>&1 & echo $$! > /tmp/astonish-e2e-inspect.pid
	@for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do \
		if [ -f /tmp/astonish-e2e-inspect.json ]; then break; fi; \
		sleep 1; \
	done
	@if [ ! -f /tmp/astonish-e2e-inspect.json ]; then \
		echo "ERROR: inspector failed to start within 15s. Log:"; \
		cat $(E2E_INSPECT_LOG); \
		exit 1; \
	fi
	@echo "Inspector started. Tail of startup log:"
	@tail -10 $(E2E_INSPECT_LOG) | sed 's/^/  /'
	@echo ""
	@echo "Running E2E tests against shared inspector instance..."
	@set -o pipefail; ASTONISH_E2E_KEEP_ALIVE=1 \
		go test -tags=e2e -count=1 -p 1 -timeout=15m -json ./tests/e2e/... \
		| node tests/scenarios/stream.mjs /tmp/e2e-results.json; \
	RESULT=$$?; \
	node tests/scenarios/parse-run.mjs /tmp/e2e-results.json; \
	echo ""; \
	if [ $$RESULT -ne 0 ]; then \
		echo "Some tests failed — inspector is still running so you can investigate."; \
	fi; \
	echo ""; \
	echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"; \
	echo "Inspector still running with all tests' chat sessions captured."; \
	echo ""; \
	echo "Open in browser:"; \
	HOST=$$(hostname -f 2>/dev/null || hostname); \
	echo "  http://localhost:$(E2E_INSPECT_PORT)        (from this host)"; \
	if [ "$$HOST" != "localhost" ] && [ -n "$$HOST" ]; then \
		echo "  http://$$HOST:$(E2E_INSPECT_PORT)  (from any host that can reach this one)"; \
	fi; \
	echo ""; \
	echo "Or tunnel from your laptop:"; \
	echo "  ssh -L $(E2E_INSPECT_PORT):localhost:$(E2E_INSPECT_PORT) $${USER}@$$HOST"; \
	echo "  Then open: http://localhost:$(E2E_INSPECT_PORT)"; \
	echo ""; \
	$(E2E_INSPECT_BIN) --info; \
	echo ""; \
	echo "Stop inspector:           make test-e2e-inspect-stop"; \
	echo "Drain sandbox pods only:  $(E2E_INSPECT_BIN) --stop-pods"; \
	echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"

# Stop inspector + drop its databases + clean tmp files. Always idempotent:
# safe to run when nothing is running, when only DBs are orphaned, or when
# only state files are stale. Order: kill first (using PID file or pgrep
# fallback), then call `e2e-inspector --cleanup` which drops the DBs and
# removes /tmp/astonish-e2e-inspect-* dirs and state files.
test-e2e-inspect-stop: $(E2E_INSPECT_BIN)
	@if [ -z "$$ASTONISH_TEST_DSN" ]; then echo "ERROR: ASTONISH_TEST_DSN required (used to drop databases)"; exit 1; fi
	@PIDS=""; \
	if [ -f /tmp/astonish-e2e-inspect.pid ]; then \
		FILE_PID=$$(cat /tmp/astonish-e2e-inspect.pid 2>/dev/null); \
		if [ -n "$$FILE_PID" ] && kill -0 $$FILE_PID 2>/dev/null; then \
			PIDS="$$FILE_PID"; \
		fi; \
	fi; \
	PGREP_PIDS=$$(pgrep -x e2e-inspector 2>/dev/null || true); \
	for P in $$PGREP_PIDS; do \
		case " $$PIDS " in *" $$P "*) ;; *) PIDS="$$PIDS $$P" ;; esac; \
	done; \
	if [ -n "$$PIDS" ]; then \
		for PID in $$PIDS; do \
			echo "Stopping inspector (PID $$PID)..."; \
			kill -TERM $$PID 2>/dev/null || true; \
		done; \
		for i in 1 2 3 4 5 6 7 8 9 10; do \
			ALIVE=""; \
			for PID in $$PIDS; do \
				if kill -0 $$PID 2>/dev/null; then ALIVE="$$ALIVE $$PID"; fi; \
			done; \
			[ -z "$$ALIVE" ] && break; \
			sleep 1; \
		done; \
		for PID in $$PIDS; do \
			if kill -0 $$PID 2>/dev/null; then \
				echo "PID $$PID did not exit gracefully, sending SIGKILL"; \
				kill -KILL $$PID 2>/dev/null || true; \
			fi; \
		done; \
	else \
		echo "No inspector process running."; \
	fi
	@rm -f /tmp/astonish-e2e-inspect.pid
	@$(E2E_INSPECT_BIN) --cleanup

# Scenario coverage report — reads YAML catalogs under tests/scenarios/
scenario-coverage:
	@node tests/scenarios/report.mjs

# Install to ~/bin
install: build-all
	@echo "Installing $(BINARY_NAME) to ~/bin..."
	@mkdir -p ~/bin
	cp $(BINARY_NAME) ~/bin/
	@echo "Installed successfully!"

# Clean up build artifacts
clean:
	@echo "Cleaning up build artifacts..."
	rm -rf $(BINARY_NAME)
	rm -f astonish-linux-amd64 astonish-linux-arm64 astonish-sandbox-entrypoint
	rm -rf $(WEB_DIR)/dist
	rm -rf $(WEB_DIR)/node_modules
	@echo "Cleanup complete!"

# Update MCP store star counts from GitHub
update-mcp-stars:
	@echo "Updating MCP server star counts..."
	GITHUB_TOKEN=$$(gh auth token) python3 scripts/update-mcp-stars.py
	@echo "Star counts updated!"

.PHONY: all help build build-ui build-extension build-all run daemon daemon-dev test test-unit test-integration test-e2e test-e2e-sqlite test-e2e-inspect test-e2e-inspect-stop e2e-k8s-up e2e-k8s-down install clean update-mcp-stars setup-hooks platform-init create-secrets e2e-env-up e2e-env-down e2e-env-rebuild docker-up docker-down docker-rebuild build-linux build-linux-arm64 sandbox-entrypoint sandbox-base-tools docker-sandbox-base docker-sandbox-openshell ensure-builder push-dev push-sandbox-base-dev push-sandbox-openshell-dev push-all-dev push-dev-fast push-sandbox-base-dev-fast push-sandbox-openshell-dev-fast push-all-dev-fast ent-generate proto-gen

# Docker Test Environment - isolated environment for running integration/E2E tests
e2e-env-up:
	@echo "Starting isolated test environment..."
	docker compose -f docker-compose.e2e.yml up -d --build
	@echo "Astonish running at http://localhost:9393"

e2e-env-down:
	@echo "Stopping test environment..."
	docker compose -f docker-compose.e2e.yml down
	@echo "Test environment stopped."

e2e-env-rebuild:
	@echo "Rebuilding test environment..."
	docker compose -f docker-compose.e2e.yml down
	docker compose -f docker-compose.e2e.yml up -d --build
	@echo "Astonish running at http://localhost:9393"

# Docker Production - Persistent environment
docker-up: build-linux build-linux-arm64
	@echo "Starting persistent container..."
	docker compose up -d --build
	@echo "Astonish running at http://localhost:9393"
	@echo "Data stored in ./.astonish-data"

docker-down:
	@echo "Stopping persistent container..."
	docker compose down
	@echo "Container stopped."

docker-rebuild: build-linux build-linux-arm64
	@echo "Rebuilding persistent container..."
	docker compose down
	docker compose up -d --build
	@echo "Astonish running at http://localhost:9393"

# Platform init via Kubernetes (run inside cluster)
platform-init:
ifndef PLATFORM_HOST
	$(error PLATFORM_HOST is required. Usage: make platform-init PLATFORM_HOST=... PLATFORM_USER=... PLATFORM_PASSWORD=...)
endif
ifndef PLATFORM_USER
	$(error PLATFORM_USER is required. Usage: make platform-init PLATFORM_HOST=... PLATFORM_USER=... PLATFORM_PASSWORD=...)
endif
ifndef PLATFORM_PASSWORD
	$(error PLATFORM_PASSWORD is required. Usage: make platform-init PLATFORM_HOST=... PLATFORM_USER=... PLATFORM_PASSWORD=...)
endif
	kubectl run astonish-platform-init --rm -it --restart=Never \
	  -n astonish --image=$(DOCKER_REGISTRY)/astonish:$(DEV_TAG) --image-pull-policy=Always \
	  --command -- astonish platform init \
	  --host $(PLATFORM_HOST) --user $(PLATFORM_USER) --password $(PLATFORM_PASSWORD)

# Create Kubernetes secrets for Astonish
create-secrets:
ifndef K8S_NAMESPACE
	$(error K8S_NAMESPACE is required. Usage: make create-secrets K8S_NAMESPACE=... PLATFORM_DSN=...)
endif
ifndef PLATFORM_DSN
	$(error PLATFORM_DSN is required. Usage: make create-secrets K8S_NAMESPACE=... PLATFORM_DSN=...)
endif
	kubectl -n $(K8S_NAMESPACE) create secret generic astonish-secrets \
	  --from-literal=master-key="$$(openssl rand -hex 32)" \
	  --from-literal=jwt-secret="$$(openssl rand -hex 32)" \
	  --from-literal=platform-dsn="$(PLATFORM_DSN)"

# Cross-compile Linux binary (for macOS/Windows dev pushing into sandbox containers)
build-linux:
	@echo "Cross-compiling Linux amd64 binary..."
	@# go:embed requires web/dist; create a placeholder tree if the UI has not been built.
	@mkdir -p $(WEB_DIR)/dist
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags="-s -w -X github.com/SAP/astonish/cmd/astonish.Version=$(VERSION)" -o astonish-linux-amd64 .
	@echo "Linux binary built: astonish-linux-amd64"

build-linux-arm64:
	@echo "Cross-compiling Linux arm64 binary..."
	@mkdir -p $(WEB_DIR)/dist
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags="-s -w -X github.com/SAP/astonish/cmd/astonish.Version=$(VERSION)" -o astonish-linux-arm64 .
	@echo "Linux binary built: astonish-linux-arm64"

# Emit the K8s sandbox PID-1 entrypoint script to the repo root for COPY into
# docker/sandbox-base. Host-side so the image build does not run a Go toolchain.
sandbox-base-tools:
	@echo "Generating docker/sandbox-base/astonish-base-tools.sh..."
	go run ./cmd/astonish-sandbox-base-tools-script > docker/sandbox-base/astonish-base-tools.sh
	@chmod +x docker/sandbox-base/astonish-base-tools.sh

sandbox-entrypoint:
	@echo "Generating astonish-sandbox-entrypoint..."
	go run ./cmd/astonish-sandbox-entrypoint-script > astonish-sandbox-entrypoint
	@chmod +x astonish-sandbox-entrypoint
	@head -1 astonish-sandbox-entrypoint | grep -q '^#!/bin/sh'
	@echo "Wrote astonish-sandbox-entrypoint"

# Generate Go gRPC stubs from vendored NVIDIA OpenShell proto files
proto-gen:
	@echo "Generating Go gRPC stubs from proto/openshell/v1/..."
	buf generate
	@echo "Generated: pkg/sandbox/openshell/gen/openshellv1/"

# Update Helm chart dependencies (pull OpenShell subchart archive)
helm-deps:
	helm dependency update deploy/helm/astonish
	@echo "Helm dependencies updated (Chart.lock + charts/ archive)"

# Build the K8s sandbox-base image locally (native arch). Host-builds the
# binary + entrypoint so Docker only layers apt/treesitter + COPY.
docker-sandbox-base: sandbox-entrypoint
	@if [ "$(DEV_ARCH)" = "arm64" ]; then \
		$(MAKE) build-linux-arm64; \
	else \
		$(MAKE) build-linux; \
	fi
	@echo "Building sandbox-base image (linux/$(DEV_ARCH))..."
	docker buildx build \
		--platform linux/$(DEV_ARCH) \
		-f docker/sandbox-base/Dockerfile \
		-t $(DOCKER_REGISTRY)/astonish-sandbox-base:$(VERSION) \
		-t $(DOCKER_REGISTRY)/astonish-sandbox-base:latest \
		--load .
	@echo "Image built: $(DOCKER_REGISTRY)/astonish-sandbox-base:$(VERSION) and :latest"

# Build the OpenShell sandbox image (NVIDIA sandbox base + Astonish agent tools)
docker-sandbox-openshell: build-linux
	@echo "Building OpenShell sandbox image..."
	docker build -f docker/sandbox-openshell/Dockerfile -t $(DOCKER_REGISTRY)/astonish-sandbox-openshell:$(VERSION) .
	@echo "Image built: $(DOCKER_REGISTRY)/astonish-sandbox-openshell:$(VERSION)"

# --- Registry Push (multi-arch via buildx) ---

# Ensure a buildx builder with multi-platform support exists
ensure-builder:
	@docker buildx inspect astonish-builder >/dev/null 2>&1 || \
		docker buildx create --name astonish-builder --use --driver docker-container --bootstrap
	@docker buildx use astonish-builder

# Build and push the main Astonish image (multi-arch)
# Cross-compiles Go on the host to avoid QEMU segfaults with Go 1.26.
push-dev: ensure-builder build-linux build-linux-arm64
	@echo "Building and pushing $(DOCKER_REGISTRY)/astonish:$(DEV_TAG) (linux/amd64,linux/arm64)..."
	@mkdir -p .buildx-cache/astonish
	docker buildx build --platform linux/amd64,linux/arm64 \
		-f docker/astonish/Dockerfile \
		-t $(DOCKER_REGISTRY)/astonish:$(DEV_TAG) \
		--cache-from type=local,src=.buildx-cache/astonish \
		--cache-to type=local,dest=.buildx-cache/astonish,mode=max \
		--push .
	@echo "Pushed: $(DOCKER_REGISTRY)/astonish:$(DEV_TAG)"

# Build and push the sandbox base image (multi-arch).
# Host-cross-compiles both arches + generates the entrypoint, then Docker only
# runs apt + treesitter + COPY (stable layers cache across code edits).
# Requires web/dist/ for go:embed (mkdir placeholder is enough for sandbox; full UI optional).
push-sandbox-base-dev: ensure-builder build-linux build-linux-arm64 sandbox-entrypoint
	@echo "Building and pushing $(DOCKER_REGISTRY)/astonish-sandbox-base:$(DEV_TAG) (linux/amd64,linux/arm64)..."
	@mkdir -p .buildx-cache/sandbox-base
	docker buildx build --platform linux/amd64,linux/arm64 \
		-f docker/sandbox-base/Dockerfile \
		-t $(DOCKER_REGISTRY)/astonish-sandbox-base:$(DEV_TAG) \
		--cache-from type=local,src=.buildx-cache/sandbox-base \
		--cache-to type=local,dest=.buildx-cache/sandbox-base,mode=max \
		--push .
	@echo "Pushed: $(DOCKER_REGISTRY)/astonish-sandbox-base:$(DEV_TAG)"

# Build and push the OpenShell sandbox image (amd64 only — packaged KasmVNC is amd64)
push-sandbox-openshell-dev: ensure-builder build-linux
	@echo "Building and pushing $(DOCKER_REGISTRY)/astonish-sandbox-openshell:$(DEV_TAG) (linux/amd64)..."
	docker buildx build --platform linux/amd64 \
		-f docker/sandbox-openshell/Dockerfile \
		-t $(DOCKER_REGISTRY)/astonish-sandbox-openshell:$(DEV_TAG) \
		--push .
	@echo "Pushed: $(DOCKER_REGISTRY)/astonish-sandbox-openshell:$(DEV_TAG)"

# Push all dev images
push-all-dev: push-dev push-sandbox-base-dev push-sandbox-openshell-dev
	@echo "All dev images pushed successfully!"

# --- Fast single-arch dev builds (native architecture only) ---
# These skip multi-arch cross-compilation for faster iteration during development.
# DEV_ARCH is defined near the top of this Makefile.

# Fast: build and push main Astonish API image (single arch)
push-dev-fast: ensure-builder
	@if [ "$(DEV_ARCH)" = "arm64" ]; then \
		$(MAKE) build-linux-arm64; \
	else \
		$(MAKE) build-linux; \
	fi
	@echo "Building and pushing $(DOCKER_REGISTRY)/astonish:$(DEV_TAG) (linux/$(DEV_ARCH) only)..."
	@mkdir -p .buildx-cache/astonish
	docker buildx build --platform linux/$(DEV_ARCH) \
		-f docker/astonish/Dockerfile \
		-t $(DOCKER_REGISTRY)/astonish:$(DEV_TAG) \
		--cache-from type=local,src=.buildx-cache/astonish \
		--cache-to type=local,dest=.buildx-cache/astonish,mode=max \
		--push .
	@echo "Pushed: $(DOCKER_REGISTRY)/astonish:$(DEV_TAG)"

# Fast: build and push sandbox base image (single arch)
push-sandbox-base-dev-fast: ensure-builder sandbox-entrypoint
	@if [ "$(DEV_ARCH)" = "arm64" ]; then \
		$(MAKE) build-linux-arm64; \
	else \
		$(MAKE) build-linux; \
	fi
	@echo "Building and pushing $(DOCKER_REGISTRY)/astonish-sandbox-base:$(DEV_TAG) (linux/$(DEV_ARCH) only)..."
	@mkdir -p .buildx-cache/sandbox-base
	docker buildx build --platform linux/$(DEV_ARCH) \
		-f docker/sandbox-base/Dockerfile \
		-t $(DOCKER_REGISTRY)/astonish-sandbox-base:$(DEV_TAG) \
		--cache-from type=local,src=.buildx-cache/sandbox-base \
		--cache-to type=local,dest=.buildx-cache/sandbox-base,mode=max \
		--push .
	@echo "Pushed: $(DOCKER_REGISTRY)/astonish-sandbox-base:$(DEV_TAG)"

# Fast: build and push OpenShell sandbox image (amd64 only — packaged KasmVNC is amd64)
push-sandbox-openshell-dev-fast: ensure-builder build-linux
	@echo "Building and pushing $(DOCKER_REGISTRY)/astonish-sandbox-openshell:$(DEV_TAG) (linux/amd64)..."
	docker buildx build --platform linux/amd64 \
		-f docker/sandbox-openshell/Dockerfile \
		-t $(DOCKER_REGISTRY)/astonish-sandbox-openshell:$(DEV_TAG) \
		--push .
	@echo "Pushed: $(DOCKER_REGISTRY)/astonish-sandbox-openshell:$(DEV_TAG)"

# Fast: push all dev images (single arch)
push-all-dev-fast: push-dev-fast push-sandbox-base-dev-fast push-sandbox-openshell-dev-fast
	@echo "All dev images pushed ($(DEV_ARCH) only)!"

# ===========================================================================
# Local Kubernetes + PostgreSQL (colima k3s) — simulates the cloud deployment.
#
# Pairing (see AGENTS.md "Local development environments"):
#   Docker sandbox + SQLite      → `make daemon` / `make dev-reinstall` (end-user local mode)
#   Kubernetes sandbox + Postgres → `make k8s-local-up` (multi-tenant cloud mode)
#
# Image source (K8S_LOCAL_IMAGES):
#   local (default) — build straight into colima's Docker engine, which is the
#     k3s node's container runtime, so pods use the images without any push or
#     pull: astonish-local/{astonish,astonish-sandbox-base}:dev-<git-sha>-<epoch>
#     with pullPolicy IfNotPresent. Single-node colima with the docker runtime
#     only. Each image is pinned by a stopped container (astonish-local-pin-*):
#     sandbox session pods come and go, so without a container using it the
#     kubelet image GC deletes the sandbox image under disk pressure and new
#     sessions fail with ErrImagePull (nothing can pull it back). After a
#     successful deploy, older astonish-local tags and build cache older
#     than 24h are removed.
#   ttl — push to ttl.sh (anonymous, ephemeral registry; the tag is the TTL,
#     max 24h) under a unique path, for multi-node or remote clusters:
#     ttl.sh/astonish-<dev-id>-<git-sha>-<epoch>/{astonish,astonish-sandbox-base}:24h
#     ttl.sh is PUBLIC — never bake secrets into these images.
#
# Every kubectl/helm call is pinned to K8S_LOCAL_CONTEXT so a stray kubeconfig
# context can never receive a local-dev install.
# ===========================================================================
K8S_LOCAL_CONTEXT ?= colima
K8S_LOCAL_RELEASE := astonish
K8S_LOCAL_NS := astonish
K8S_LOCAL_SANDBOX_NS := astonish-sandbox
# Fixed: must match deploy/local/api-localhost.yaml and the OAuth issuer in values-local.yaml.
K8S_LOCAL_PORT := 9494
K8S_LOCAL_URL := http://localhost:$(K8S_LOCAL_PORT)
K8S_LOCAL_TTL ?= 24h
K8S_LOCAL_IMAGES ?= local
# Docker context / buildx builder of the colima VM (local image mode).
K8S_LOCAL_DOCKER_CONTEXT ?= colima
K8S_LOCAL_STATE := .k8s-local
K8S_LOCAL_VALUES := deploy/helm/astonish/values-local.yaml
K8S_LOCAL_PG_MANIFEST := deploy/local/postgres.yaml
K8S_LOCAL_LB_MANIFEST := deploy/local/api-localhost.yaml
K8S_LOCAL_KUBECTL = kubectl --context $(K8S_LOCAL_CONTEXT)
K8S_LOCAL_HELM = helm --kube-context $(K8S_LOCAL_CONTEXT)
# Default dev admin (first registered user = org owner). Local-only, documented
# in AGENTS.md; never reuse outside the colima stack.
K8S_LOCAL_DEV_EMAIL ?= dev@astonish.local
K8S_LOCAL_DEV_PASSWORD ?= AstonishDev123!

.PHONY: k8s-local-up k8s-local-check k8s-local-images k8s-local-images-local k8s-local-images-ttl k8s-local-prune-images k8s-local-postgres k8s-local-secrets k8s-local-files-secrets k8s-local-deploy k8s-local-expose k8s-local-seed k8s-local-token k8s-local-status k8s-local-logs k8s-local-psql k8s-local-down k8s-local-destroy

k8s-local-check:
	@command -v kubectl >/dev/null || { echo "ERROR: kubectl not found"; exit 1; }
	@command -v helm >/dev/null || { echo "ERROR: helm not found"; exit 1; }
	@command -v docker >/dev/null || { echo "ERROR: docker not found"; exit 1; }
	@$(K8S_LOCAL_KUBECTL) --request-timeout=10s get nodes >/dev/null 2>&1 || { \
		echo "ERROR: kube context '$(K8S_LOCAL_CONTEXT)' unreachable."; \
		echo "  Start it with: colima start --kubernetes"; \
		echo "  Or override:   make <target> K8S_LOCAL_CONTEXT=<context>"; exit 1; }
	@case "$(K8S_LOCAL_IMAGES)" in local|ttl) ;; *) echo "ERROR: K8S_LOCAL_IMAGES must be 'local' or 'ttl'"; exit 1;; esac
	@if [ "$(K8S_LOCAL_IMAGES)" = ttl ]; then case "$(K8S_LOCAL_TTL)" in *[0-9]m|*[0-9]h) ;; *) echo "ERROR: K8S_LOCAL_TTL must look like 30m or 24h (ttl.sh max 24h)"; exit 1;; esac; fi
	@if [ "$(K8S_LOCAL_IMAGES)" = local ]; then \
		runtime=$$($(K8S_LOCAL_KUBECTL) get nodes -o jsonpath='{.items[*].status.nodeInfo.containerRuntimeVersion}'); \
		nodes=$$($(K8S_LOCAL_KUBECTL) get nodes -o name | wc -l | tr -d ' '); \
		case "$$runtime" in docker://*) ;; *) echo "ERROR: K8S_LOCAL_IMAGES=local needs a node with the docker runtime (got '$$runtime')."; \
			echo "  Use 'colima start --kubernetes --runtime docker', or K8S_LOCAL_IMAGES=ttl."; exit 1;; esac; \
		[ "$$nodes" = 1 ] || { echo "ERROR: K8S_LOCAL_IMAGES=local needs a single-node cluster ($$nodes nodes); use K8S_LOCAL_IMAGES=ttl."; exit 1; }; \
		docker --context $(K8S_LOCAL_DOCKER_CONTEXT) info >/dev/null 2>&1 || { echo "ERROR: docker context '$(K8S_LOCAL_DOCKER_CONTEXT)' unreachable (override K8S_LOCAL_DOCKER_CONTEXT)."; exit 1; }; \
	fi

# Full flow: build images (local engine or ttl.sh), then postgres, secrets, helm release (+ localhost
# exposure), dev admin.
k8s-local-up: k8s-local-check k8s-local-images k8s-local-postgres k8s-local-secrets k8s-local-deploy k8s-local-seed
	@echo ""
	@echo "Local Kubernetes stack is up:"
	@echo "  → $(K8S_LOCAL_URL)"
	@echo "  → login: $(K8S_LOCAL_DEV_EMAIL) / $(K8S_LOCAL_DEV_PASSWORD)  (org owner)"

# Build the UI + both images for the colima node arch: into colima's Docker
# (K8S_LOCAL_IMAGES=local, default) or pushed to ttl.sh (K8S_LOCAL_IMAGES=ttl).
# K8S_LOCAL_SKIP_UI=1 reuses the existing web/dist (faster backend-only loops).
k8s-local-images: k8s-local-check
	@if [ "$(K8S_LOCAL_SKIP_UI)" != "1" ] || [ ! -f $(WEB_DIR)/dist/index.html ]; then $(MAKE) build-ui; fi
	@if [ "$(K8S_LOCAL_IMAGES)" = local ]; then $(MAKE) --no-print-directory k8s-local-images-local; else $(MAKE) --no-print-directory k8s-local-images-ttl; fi

k8s-local-images-local: k8s-local-check sandbox-entrypoint
	@set -e; mkdir -p $(K8S_LOCAL_STATE); \
	node_arch=$$($(K8S_LOCAL_KUBECTL) get nodes -o jsonpath='{.items[0].status.nodeInfo.architecture}'); \
	tag="dev-$$(git rev-parse --short HEAD)-$$(date +%s)"; \
	if [ "$$node_arch" = arm64 ]; then $(MAKE) --no-print-directory build-linux-arm64; else $(MAKE) --no-print-directory build-linux; fi; \
	echo "Building astonish-local/{astonish,astonish-sandbox-base}:$$tag (linux/$$node_arch) into docker context $(K8S_LOCAL_DOCKER_CONTEXT)..."; \
	docker --context $(K8S_LOCAL_DOCKER_CONTEXT) buildx build --builder $(K8S_LOCAL_DOCKER_CONTEXT) --platform linux/$$node_arch \
		-f docker/astonish/Dockerfile -t astonish-local/astonish:$$tag --load .; \
	docker --context $(K8S_LOCAL_DOCKER_CONTEXT) buildx build --builder $(K8S_LOCAL_DOCKER_CONTEXT) --platform linux/$$node_arch \
		-f docker/sandbox-base/Dockerfile -t astonish-local/astonish-sandbox-base:$$tag --load .; \
	for img in astonish astonish-sandbox-base; do \
		docker --context $(K8S_LOCAL_DOCKER_CONTEXT) image inspect astonish-local/$$img:$$tag >/dev/null \
			|| { echo "ERROR: astonish-local/$$img:$$tag missing from the colima engine after build."; exit 1; }; \
		docker --context $(K8S_LOCAL_DOCKER_CONTEXT) rm -f astonish-local-pin-$$img >/dev/null 2>&1 || true; \
		docker --context $(K8S_LOCAL_DOCKER_CONTEXT) create --name astonish-local-pin-$$img --label astonish.local/image-pin=1 astonish-local/$$img:$$tag true >/dev/null; \
	done; \
	{ echo "K8S_LOCAL_MODE=local"; echo "K8S_LOCAL_REPO=astonish-local"; echo "K8S_LOCAL_TAG=$$tag"; echo "K8S_LOCAL_PULL=IfNotPresent"; echo "K8S_LOCAL_PUSHED_AT=$$(date +%s)"; } > $(K8S_LOCAL_STATE)/images.env; \
	echo "Local image refs recorded in $(K8S_LOCAL_STATE)/images.env"

k8s-local-images-ttl: k8s-local-check
	@set -e; mkdir -p $(K8S_LOCAL_STATE); \
	[ -s $(K8S_LOCAL_STATE)/id ] || openssl rand -hex 4 > $(K8S_LOCAL_STATE)/id; \
	node_arch=$$($(K8S_LOCAL_KUBECTL) get nodes -o jsonpath='{.items[0].status.nodeInfo.architecture}'); \
	repo="ttl.sh/astonish-$$(cat $(K8S_LOCAL_STATE)/id)-$$(git rev-parse --short HEAD)-$$(date +%s)"; \
	echo "Pushing images to $$repo (linux/$$node_arch, TTL $(K8S_LOCAL_TTL))..."; \
	$(MAKE) push-dev-fast DOCKER_REGISTRY=$$repo DEV_TAG=$(K8S_LOCAL_TTL) DEV_ARCH=$$node_arch; \
	$(MAKE) push-sandbox-base-dev-fast DOCKER_REGISTRY=$$repo DEV_TAG=$(K8S_LOCAL_TTL) DEV_ARCH=$$node_arch; \
	for img in astonish astonish-sandbox-base; do \
		docker buildx imagetools inspect $$repo/$$img:$(K8S_LOCAL_TTL) >/dev/null 2>&1 \
			|| { echo "ERROR: $$repo/$$img:$(K8S_LOCAL_TTL) is not pullable from ttl.sh after push; rerun 'make k8s-local-images'."; exit 1; }; \
	done; \
	{ echo "K8S_LOCAL_MODE=ttl"; echo "K8S_LOCAL_REPO=$$repo"; echo "K8S_LOCAL_TAG=$(K8S_LOCAL_TTL)"; echo "K8S_LOCAL_PULL=IfNotPresent"; echo "K8S_LOCAL_PUSHED_AT=$$(date +%s)"; } > $(K8S_LOCAL_STATE)/images.env; \
	echo "Image refs verified and recorded in $(K8S_LOCAL_STATE)/images.env"

# Single-instance PostgreSQL 18 + pgvector (deploy/local/postgres.yaml).
# The superuser password is generated once and kept in a Secret.
k8s-local-postgres: k8s-local-check
	@$(K8S_LOCAL_KUBECTL) get ns $(K8S_LOCAL_NS) >/dev/null 2>&1 || $(K8S_LOCAL_KUBECTL) create ns $(K8S_LOCAL_NS)
	@$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) get secret astonish-pg-superuser >/dev/null 2>&1 || \
		$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) create secret generic astonish-pg-superuser \
			--from-literal=username=postgres --from-literal=password="$$(openssl rand -hex 24)"
	$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) apply -f $(K8S_LOCAL_PG_MANIFEST)
	$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) rollout status statefulset/astonish-postgres --timeout=5m
	@$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) exec statefulset/astonish-postgres -- \
		psql -U postgres -tAc "SELECT 'pgvector ' || default_version FROM pg_available_extensions WHERE name='vector'" | grep -q pgvector \
		|| { echo "ERROR: pgvector extension not available in postgres image"; exit 1; }
	@echo "PostgreSQL ready (pgvector available)."

# astonish-secrets: master-key, jwt-secret, platform-dsn. Created once and
# reused, so encrypted credentials and sessions survive redeploys.
k8s-local-secrets: k8s-local-check
	@if $(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) get secret astonish-secrets >/dev/null 2>&1; then \
		echo "Secret astonish-secrets already exists (kept)."; \
	else \
		pw=$$($(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) get secret astonish-pg-superuser -o jsonpath='{.data.password}' | base64 -d); \
		test -n "$$pw" || { echo "ERROR: run 'make k8s-local-postgres' first"; exit 1; }; \
		$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) create secret generic astonish-secrets \
			--from-literal=master-key="$$(openssl rand -hex 32)" \
			--from-literal=jwt-secret="$$(openssl rand -hex 32)" \
			--from-literal=platform-dsn="postgres://postgres:$$pw@astonish-postgres.$(K8S_LOCAL_NS).svc.cluster.local:5432/astonish_local_platform?sslmode=disable" \
			>/dev/null; \
		echo "Created secret astonish-secrets."; \
	fi
	@$(MAKE) --no-print-directory k8s-local-files-secrets

# Shared file service (/workspace) secrets: the signing key and local CA in
# both namespaces (API/worker mount them in the control plane; the service
# in the sandbox namespace) and a server certificate for the service name.
# Created once and kept, so existing workspaces stay readable.
K8S_LOCAL_FILES_HOST := $(K8S_LOCAL_RELEASE)-files.$(K8S_LOCAL_SANDBOX_NS).svc
k8s-local-files-secrets: k8s-local-check
	@$(K8S_LOCAL_KUBECTL) get ns $(K8S_LOCAL_SANDBOX_NS) >/dev/null 2>&1 || $(K8S_LOCAL_KUBECTL) create ns $(K8S_LOCAL_SANDBOX_NS)
	@if $(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_SANDBOX_NS) get secret astonish-files-signing astonish-files-tls astonish-files-ca >/dev/null 2>&1 && \
		$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) get secret astonish-files-signing astonish-files-ca >/dev/null 2>&1; then \
		echo "File service secrets already exist (kept)."; \
	else \
		set -e; d=$$(mktemp -d); trap 'rm -rf "$$d"' EXIT; \
		openssl rand -hex 32 | tr -d '\n' > "$$d/signing-key"; \
		openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -subj "/CN=astonish-local-files-ca" \
			-keyout "$$d/ca.key" -out "$$d/ca.crt" >/dev/null 2>&1; \
		openssl req -newkey rsa:2048 -nodes -subj "/CN=$(K8S_LOCAL_FILES_HOST)" \
			-keyout "$$d/tls.key" -out "$$d/tls.csr" >/dev/null 2>&1; \
		printf 'subjectAltName=DNS:$(K8S_LOCAL_FILES_HOST),DNS:$(K8S_LOCAL_FILES_HOST).cluster.local\nextendedKeyUsage=serverAuth\n' > "$$d/ext"; \
		openssl x509 -req -in "$$d/tls.csr" -CA "$$d/ca.crt" -CAkey "$$d/ca.key" -CAcreateserial -days 3650 \
			-extfile "$$d/ext" -out "$$d/tls.crt" >/dev/null 2>&1; \
		for ns in $(K8S_LOCAL_NS) $(K8S_LOCAL_SANDBOX_NS); do \
			$(K8S_LOCAL_KUBECTL) get ns $$ns >/dev/null 2>&1 || $(K8S_LOCAL_KUBECTL) create ns $$ns >/dev/null; \
			for s in astonish-files-signing astonish-files-tls astonish-files-ca; do \
				$(K8S_LOCAL_KUBECTL) -n $$ns delete secret $$s --ignore-not-found >/dev/null; \
			done; \
			$(K8S_LOCAL_KUBECTL) -n $$ns create secret generic astonish-files-signing --from-file=signing-key="$$d/signing-key" >/dev/null; \
			$(K8S_LOCAL_KUBECTL) -n $$ns create secret generic astonish-files-ca --from-file=ca.crt="$$d/ca.crt" >/dev/null; \
		done; \
		$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_SANDBOX_NS) create secret tls astonish-files-tls --cert="$$d/tls.crt" --key="$$d/tls.key" >/dev/null; \
		echo "Created file service secrets (signing key, CA, TLS for $(K8S_LOCAL_FILES_HOST))."; \
	fi

# Helm install/upgrade using the last pushed images (run k8s-local-images first).
k8s-local-deploy: k8s-local-check k8s-local-files-secrets
	@test -f $(K8S_LOCAL_STATE)/images.env || { echo "ERROR: no built images; run 'make k8s-local-images' (or k8s-local-up)"; exit 1; }
	@ls deploy/helm/astonish/charts/*.tgz >/dev/null 2>&1 || helm dependency build deploy/helm/astonish
	@set -e; . ./$(K8S_LOCAL_STATE)/images.env; \
	mode=$${K8S_LOCAL_MODE:-ttl}; tag=$${K8S_LOCAL_TAG:-$(K8S_LOCAL_TTL)}; pull=$${K8S_LOCAL_PULL:-IfNotPresent}; \
	if [ "$$mode" = ttl ]; then \
		age=$$(( $$(date +%s) - K8S_LOCAL_PUSHED_AT )); \
		if [ $$age -gt 82800 ]; then echo "WARNING: images were pushed $$((age/3600))h ago and may have expired on ttl.sh; rerun 'make k8s-local-images'."; fi; \
	else \
		for img in astonish astonish-sandbox-base; do \
			docker --context $(K8S_LOCAL_DOCKER_CONTEXT) image inspect $$K8S_LOCAL_REPO/$$img:$$tag >/dev/null 2>&1 \
				|| { echo "ERROR: $$K8S_LOCAL_REPO/$$img:$$tag is no longer in the colima engine (removed or garbage-collected); rerun 'make k8s-local-images'."; exit 1; }; \
		done; \
	fi; \
	echo "Deploying $$K8S_LOCAL_REPO/*:$$tag ($$mode images) to context $(K8S_LOCAL_CONTEXT)..."; \
	$(K8S_LOCAL_HELM) upgrade --install $(K8S_LOCAL_RELEASE) deploy/helm/astonish \
		-n $(K8S_LOCAL_NS) --create-namespace \
		-f $(K8S_LOCAL_VALUES) \
		--set image.repository=$$K8S_LOCAL_REPO/astonish \
		--set image.tag=$$tag \
		--set image.pullPolicy=$$pull \
		--set sandbox.image.repository=$$K8S_LOCAL_REPO/astonish-sandbox-base \
		--set sandbox.image.tag=$$tag \
		--set sandbox.image.pullPolicy=$$pull \
		--history-max=3 --wait --timeout=10m
	@KUBE_CONTEXT=$(K8S_LOCAL_CONTEXT) E2E_K8S_SANDBOX_NS=$(K8S_LOCAL_SANDBOX_NS) scripts/verify-e2e-seed.sh
	@$(MAKE) --no-print-directory k8s-local-expose
	@$(MAKE) --no-print-directory k8s-local-prune-images

# Local image mode only: remove astonish-local tags other than the deployed one
# so repeated deploys do not fill the colima disk (each pair is ~4.7 GB; under
# disk pressure the kubelet garbage-collects images and the seed job breaks).
# `docker rmi` without -f keeps images a container still uses.
k8s-local-prune-images:
	@. ./$(K8S_LOCAL_STATE)/images.env 2>/dev/null || exit 0; \
	[ "$${K8S_LOCAL_MODE:-ttl}" = local ] || exit 0; \
	for ref in $$(docker --context $(K8S_LOCAL_DOCKER_CONTEXT) images --format '{{.Repository}}:{{.Tag}}' | grep -E '^astonish-local/(astonish|astonish-sandbox-base):' | grep -v ":$$K8S_LOCAL_TAG$$"); do \
		docker --context $(K8S_LOCAL_DOCKER_CONTEXT) rmi $$ref >/dev/null 2>&1 && echo "Removed old image $$ref" || true; \
	done; \
	docker --context $(K8S_LOCAL_DOCKER_CONTEXT) builder prune -f --filter until=24h >/dev/null 2>&1 || true

# Publish the API on macOS localhost via a k3s servicelb LoadBalancer Service
# (deploy/local/api-localhost.yaml); colima forwards the VM port to localhost.
# No port-forward process to keep alive. Waits until /api/readyz answers.
k8s-local-expose: k8s-local-check
	@$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) apply -f $(K8S_LOCAL_LB_MANIFEST) >/dev/null
	@for i in $$(seq 1 60); do \
		curl -fsS -o /dev/null $(K8S_LOCAL_URL)/api/readyz 2>/dev/null && { echo "API exposed on $(K8S_LOCAL_URL)"; exit 0; }; \
		sleep 2; \
	done; \
	echo "ERROR: $(K8S_LOCAL_URL) not reachable after 120s."; \
	echo "  Check: $(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) get svc astonish-api-localhost (EXTERNAL-IP must be set)"; \
	echo "  Port $(K8S_LOCAL_PORT) must be free on the host (lsof -nP -iTCP:$(K8S_LOCAL_PORT) -sTCP:LISTEN)."; \
	exit 1

# Ensure the default dev admin exists and record .k8s-local/credentials.env.
k8s-local-seed: k8s-local-check
	@K8S_LOCAL_URL=$(K8S_LOCAL_URL) K8S_LOCAL_STATE=$(K8S_LOCAL_STATE) \
		K8S_LOCAL_DEV_EMAIL='$(K8S_LOCAL_DEV_EMAIL)' K8S_LOCAL_DEV_PASSWORD='$(K8S_LOCAL_DEV_PASSWORD)' \
		scripts/k8s-local-seed-admin.sh

# Print a bearer access token for the dev admin.
#   curl -H "Authorization: Bearer $$(make -s k8s-local-token)" http://localhost:9494/api/...
k8s-local-token:
	@curl -fsS -H 'Content-Type: application/json' \
		-d '{"email":"$(K8S_LOCAL_DEV_EMAIL)","password":"$(K8S_LOCAL_DEV_PASSWORD)","client_type":"cli"}' \
		$(K8S_LOCAL_URL)/api/auth/login \
		| python3 -c 'import json,sys; print(json.load(sys.stdin)["access_token"])' \
		|| { echo "ERROR: login failed; is the stack up? (make k8s-local-status / k8s-local-expose)" >&2; exit 1; }

k8s-local-status: k8s-local-check
	@-cat $(K8S_LOCAL_STATE)/images.env 2>/dev/null
	$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) get pods,svc,pvc
	$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_SANDBOX_NS) get pods,pvc

k8s-local-logs: k8s-local-check
	$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) logs -f --tail=200 --prefix \
		-l app.kubernetes.io/instance=$(K8S_LOCAL_RELEASE) --max-log-requests=10

# Interactive psql as the superuser inside the postgres pod.
k8s-local-psql: k8s-local-check
	$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_NS) exec -it statefulset/astonish-postgres -- psql -U postgres

# Remove the Astonish release + sandbox pods; keep PostgreSQL data and secrets.
k8s-local-down: k8s-local-check
	-$(K8S_LOCAL_HELM) uninstall $(K8S_LOCAL_RELEASE) -n $(K8S_LOCAL_NS) --wait
	-$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_SANDBOX_NS) delete pods --all --ignore-not-found
	@echo "Astonish removed; PostgreSQL and secrets kept (make k8s-local-destroy wipes them)."

# Wipe everything: release, namespaces, PostgreSQL data, secrets, local state.
k8s-local-destroy: k8s-local-check
	-$(K8S_LOCAL_HELM) uninstall $(K8S_LOCAL_RELEASE) -n $(K8S_LOCAL_NS) --wait
	-$(K8S_LOCAL_KUBECTL) -n $(K8S_LOCAL_SANDBOX_NS) delete pods --all --force --grace-period=0 --ignore-not-found
	-$(K8S_LOCAL_KUBECTL) delete ns $(K8S_LOCAL_SANDBOX_NS) $(K8S_LOCAL_NS) --ignore-not-found
	rm -rf $(K8S_LOCAL_STATE)
	@echo "Local Kubernetes stack destroyed."

# Regenerate Ent client code only when a scope's schema inputs or generated
# outputs change. Content stamps detect additions, edits, and deletions without
# relying on mtimes.
ent-generate:
	@set -e; \
	for scope in platform org team personal; do \
		stamp="ent/$$scope/.ent-generated.sha256"; \
		input_digest=$$({ \
			printf '%s ' "ent/$$scope/generate.go"; git hash-object "ent/$$scope/generate.go"; \
			find "ent/$$scope/schema" -type f -name '*.go' -print | LC_ALL=C sort | while IFS= read -r input; do printf '%s ' "$$input"; git hash-object "$$input"; done; \
		} | git hash-object --stdin); \
		output_digest=$$({ \
			find "ent/$$scope" -type f -name '*.go' ! -path "ent/$$scope/schema/*" ! -name generate.go -print | LC_ALL=C sort | while IFS= read -r output; do printf '%s ' "$$output"; git hash-object "$$output"; done; \
		} | git hash-object --stdin); \
		current="$$input_digest $$output_digest"; \
		if [ ! -f "$$stamp" ] || [ "$$(cat "$$stamp")" != "$$current" ]; then \
			echo "Generating Ent client for $$scope..."; \
			(cd "ent/$$scope" && go run generate.go); \
			output_digest=$$({ \
				find "ent/$$scope" -type f -name '*.go' ! -path "ent/$$scope/schema/*" ! -name generate.go -print | LC_ALL=C sort | while IFS= read -r output; do printf '%s ' "$$output"; git hash-object "$$output"; done; \
			} | git hash-object --stdin); \
			printf '%s %s\n' "$$input_digest" "$$output_digest" > "$$stamp"; \
		else \
			echo "Ent client for $$scope is up to date."; \
		fi; \
	done
