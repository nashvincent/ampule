SHELL := /bin/sh

KUBE_CONTEXT ?= rancher-desktop
KUBECTL ?= kubectl
HELM ?= /Applications/Rancher Desktop.app/Contents/Resources/resources/darwin/bin/helm
NAMESPACE ?= ampule-system
IMAGE_TAG ?= dev
LIMA_INSTANCE ?= firecracker-lab

.PHONY: fmt fmt-check test vet guest-test mock-test shell-check check build images require-local-context deploy smoke undeploy gateway-up gateway-down guest-build pi-lab-setup pi-lab-status claude-lab-setup claude-lab-status node-build node-deploy node-status mvp-up raw-smoke pi-smoke claude-code-smoke mvp-smoke

fmt:
	gofmt -w $$(find cmd internal pkg -name '*.go' -type f)

fmt-check:
	@test -z "$$(gofmt -l $$(find cmd internal pkg -name '*.go' -type f))" || \
		(echo "Go files need formatting; run make fmt" >&2; exit 1)

test:
	go test ./...

vet:
	go vet ./...

guest-test:
	python3 -m unittest discover -s guest/v0.7.0 -p 'test_*.py'

mock-test:
	python3 -m unittest -v deploy/lima/test_anthropic_mock.py

shell-check:
	sh -n scripts/require-local-context.sh scripts/start-local-gateway.sh scripts/stop-local-gateway.sh
	sh -n scripts/setup-lima-pi.sh scripts/setup-lima-claude.sh
	sh -n scripts/verify-local-mvp.sh scripts/verify-pi-harness.sh scripts/verify-claude-code-harness.sh
	sh -n deploy/lima/setup-host-only-network.sh deploy/lima/install-mock-llm.sh
	bash -n scripts/build-guest-image.sh

check: fmt-check test vet guest-test mock-test shell-check

build:
	mkdir -p bin
	go build -o bin/session-api ./cmd/session-api
	go build -o bin/execution-pool-operator ./cmd/execution-pool-operator
	go build -o bin/node-agent ./cmd/node-agent

node-build:
	mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o bin/node-agent-linux-arm64 ./cmd/node-agent

guest-build:
	limactl start "$(LIMA_INSTANCE)"
	limactl shell "$(LIMA_INSTANCE)" -- mkdir -p /tmp/ampule-guest-v0.7.0
	limactl copy guest/v0.7.0/execution-plane-supervisor "$(LIMA_INSTANCE):/tmp/ampule-guest-v0.7.0/execution-plane-supervisor"
	limactl copy guest/v0.7.0/execution-plane-supervisor.service "$(LIMA_INSTANCE):/tmp/ampule-guest-v0.7.0/execution-plane-supervisor.service"
	limactl copy guest/v0.7.0/ampule-network-setup "$(LIMA_INSTANCE):/tmp/ampule-guest-v0.7.0/ampule-network-setup"
	limactl copy guest/v0.7.0/ampule-network.service "$(LIMA_INSTANCE):/tmp/ampule-guest-v0.7.0/ampule-network.service"
	limactl copy guest/v0.7.0/workspace.mount "$(LIMA_INSTANCE):/tmp/ampule-guest-v0.7.0/workspace.mount"
	limactl copy guest/v0.7.0/image-manifest.json "$(LIMA_INSTANCE):/tmp/ampule-guest-v0.7.0/image-manifest.json"
	limactl copy scripts/build-guest-image.sh "$(LIMA_INSTANCE):/tmp/ampule-build-guest-image.sh"
	limactl shell "$(LIMA_INSTANCE)" -- env AMPULE_GUEST_SOURCE=/tmp/ampule-guest-v0.7.0 bash /tmp/ampule-build-guest-image.sh

pi-lab-setup:
	limactl start "$(LIMA_INSTANCE)"
	./scripts/setup-lima-pi.sh

pi-lab-status:
	limactl shell "$(LIMA_INSTANCE)" -- systemctl --no-pager --full status ampule-host-only-network.service ampule-pi-mock.service

claude-lab-setup:
	limactl start "$(LIMA_INSTANCE)"
	./scripts/setup-lima-claude.sh

claude-lab-status:
	limactl shell "$(LIMA_INSTANCE)" -- systemctl --no-pager --full status ampule-host-only-network.service ampule-claude-mock.service

images:
	docker build --build-arg COMMAND=session-api -t ampule/session-api:$(IMAGE_TAG) .
	docker build --build-arg COMMAND=execution-pool-operator -t ampule/execution-pool-operator:$(IMAGE_TAG) .

require-local-context:
	./scripts/require-local-context.sh "$(KUBE_CONTEXT)" "$(KUBECTL)"

deploy: require-local-context images
	"$(HELM)" --kube-context "$(KUBE_CONTEXT)" upgrade --install ampule ./deploy/helm/ampule \
		--namespace "$(NAMESPACE)" --create-namespace --set image.tag="$(IMAGE_TAG)" --wait --timeout 3m
	$(KUBECTL) --context "$(KUBE_CONTEXT)" apply -f config/samples/executionpool-local.yaml

smoke: require-local-context
	$(KUBECTL) --context "$(KUBE_CONTEXT)" -n "$(NAMESPACE)" rollout status statefulset/postgres --timeout=90s
	$(KUBECTL) --context "$(KUBE_CONTEXT)" -n "$(NAMESPACE)" rollout status deployment/session-api --timeout=90s
	$(KUBECTL) --context "$(KUBE_CONTEXT)" -n "$(NAMESPACE)" rollout status deployment/execution-pool-operator --timeout=90s
	$(KUBECTL) --context "$(KUBE_CONTEXT)" get executionpools.execution.ampule.io local -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' | grep -q True

gateway-up: require-local-context
	./scripts/start-local-gateway.sh "$(KUBE_CONTEXT)" "$(NAMESPACE)" "$(KUBECTL)"

gateway-down:
	./scripts/stop-local-gateway.sh

node-deploy: node-build
	$(MAKE) gateway-up
	$(MAKE) pi-lab-setup
	$(MAKE) claude-lab-setup
	limactl start "$(LIMA_INSTANCE)"
	limactl copy bin/node-agent-linux-arm64 "$(LIMA_INSTANCE):/tmp/ampule-node-agent"
	limactl copy deploy/lima/ampule-node-agent.service "$(LIMA_INSTANCE):/tmp/ampule-node-agent.service"
	limactl shell "$(LIMA_INSTANCE)" -- sudo install -m 0755 /tmp/ampule-node-agent /usr/local/bin/ampule-node-agent
	limactl shell "$(LIMA_INSTANCE)" -- sudo install -m 0644 /tmp/ampule-node-agent.service /etc/systemd/system/ampule-node-agent.service
	limactl shell "$(LIMA_INSTANCE)" -- sudo systemctl daemon-reload
	limactl shell "$(LIMA_INSTANCE)" -- sudo systemctl enable ampule-node-agent.service
	limactl shell "$(LIMA_INSTANCE)" -- sudo systemctl restart ampule-node-agent.service

node-status:
	limactl shell "$(LIMA_INSTANCE)" -- systemctl --no-pager --full status ampule-node-agent.service

mvp-up:
	$(MAKE) guest-build
	$(MAKE) deploy
	$(MAKE) node-deploy
	$(MAKE) smoke

raw-smoke: require-local-context
	./scripts/verify-local-mvp.sh

pi-smoke: require-local-context
	./scripts/verify-pi-harness.sh

claude-code-smoke: require-local-context
	./scripts/verify-claude-code-harness.sh

mvp-smoke: require-local-context
	./scripts/verify-local-mvp.sh
	./scripts/verify-pi-harness.sh
	./scripts/verify-claude-code-harness.sh

undeploy: require-local-context
	"$(HELM)" --kube-context "$(KUBE_CONTEXT)" uninstall ampule --namespace "$(NAMESPACE)" --ignore-not-found
