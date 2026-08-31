SHELL := /bin/sh

KUBE_CONTEXT ?= rancher-desktop
KUBECTL ?= kubectl
HELM ?= /Applications/Rancher Desktop.app/Contents/Resources/resources/darwin/bin/helm
NAMESPACE ?= ampule-system
IMAGE_TAG ?= dev
LIMA_INSTANCE ?= firecracker-lab
SECOND_LIMA_INSTANCE ?= firecracker-lab-b

.PHONY: fmt fmt-check test vet guest-test mock-test shell-check context-check helm-check terraform-check aws-package-check check build images require-local-context crd-upgrade deploy smoke undeploy gateway-up gateway-down guest-build pi-lab-setup pi-lab-status claude-lab-setup claude-lab-status model-relay-build model-relay-lab-setup model-relay-lab-status node-build node-deploy node-status two-node-lab-setup mvp-up raw-smoke pi-smoke claude-code-smoke model-relay-smoke checkpoint-smoke two-node-smoke capacity-smoke node-security-smoke mvp-smoke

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
	python3 -m unittest discover -s guest/v0.7.3 -p 'test_*.py'

mock-test:
	python3 -m unittest -v deploy/lima/test_anthropic_mock.py

shell-check:
	sh -n scripts/require-local-context.sh scripts/start-local-gateway.sh scripts/stop-local-gateway.sh
	sh -n scripts/setup-lima-pi.sh scripts/setup-lima-claude.sh scripts/setup-lima-model-relay.sh
	sh -n scripts/setup-second-lima-node.sh
	sh -n scripts/verify-local-mvp.sh scripts/verify-pi-harness.sh scripts/verify-claude-code-harness.sh scripts/verify-model-relay.sh scripts/verify-portable-checkpoints.sh scripts/verify-two-node-restore.sh
	sh -n scripts/verify-capacity-observability.sh scripts/verify-node-security.sh
	sh -n scripts/verify-helm.sh
	sh -n scripts/verify-terraform.sh scripts/verify-aws-production.sh
	sh scripts/verify-aws-proof-contract.sh
	bash -n deploy/aws/ami/install-execution-host.sh deploy/aws/ami/verify-package.sh
	sh -n deploy/lima/setup-host-only-network.sh deploy/lima/install-mock-llm.sh
	bash -n scripts/build-guest-image.sh

context-check:
	./scripts/verify-project-context.sh

helm-check:
	HELM="$(HELM)" KUBE_CONTEXT="$(KUBE_CONTEXT)" ./scripts/verify-helm.sh

terraform-check:
	./scripts/verify-terraform.sh

aws-package-check: check helm-check terraform-check
	bash deploy/aws/ami/verify-package.sh
	go test -race ./cmd/execution-pool-operator ./cmd/jailer-helper ./internal/executionpool ./internal/awsasg ./internal/nodeauth ./internal/controlplane ./internal/store/postgres ./internal/nodeagent ./internal/modelrelay ./internal/modelaccess -count=1

check: fmt-check test vet guest-test mock-test shell-check context-check

build:
	mkdir -p bin
	go build -o bin/session-api ./cmd/session-api
	go build -o bin/execution-pool-operator ./cmd/execution-pool-operator
	go build -o bin/node-agent ./cmd/node-agent
	go build -o bin/model-relay ./cmd/model-relay

node-build:
	mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o bin/node-agent-linux-arm64 ./cmd/node-agent

model-relay-build:
	mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o bin/model-relay-linux-arm64 ./cmd/model-relay

guest-build:
	limactl start "$(LIMA_INSTANCE)"
	limactl shell "$(LIMA_INSTANCE)" -- mkdir -p /tmp/ampule-guest-v0.7.3
	limactl copy guest/v0.7.3/execution-plane-supervisor "$(LIMA_INSTANCE):/tmp/ampule-guest-v0.7.3/execution-plane-supervisor"
	limactl copy guest/v0.7.3/execution-plane-supervisor.service "$(LIMA_INSTANCE):/tmp/ampule-guest-v0.7.3/execution-plane-supervisor.service"
	limactl copy guest/v0.7.3/ampule-network-setup "$(LIMA_INSTANCE):/tmp/ampule-guest-v0.7.3/ampule-network-setup"
	limactl copy guest/v0.7.3/ampule-network.service "$(LIMA_INSTANCE):/tmp/ampule-guest-v0.7.3/ampule-network.service"
	limactl copy guest/v0.7.3/workspace.mount "$(LIMA_INSTANCE):/tmp/ampule-guest-v0.7.3/workspace.mount"
	limactl copy guest/v0.7.3/image-manifest.json "$(LIMA_INSTANCE):/tmp/ampule-guest-v0.7.3/image-manifest.json"
	limactl copy scripts/build-guest-image.sh "$(LIMA_INSTANCE):/tmp/ampule-build-guest-image.sh"
	limactl shell "$(LIMA_INSTANCE)" -- env AMPULE_GUEST_SOURCE=/tmp/ampule-guest-v0.7.3 bash /tmp/ampule-build-guest-image.sh

pi-lab-setup: model-relay-build
	limactl start "$(LIMA_INSTANCE)"
	./scripts/setup-lima-pi.sh

pi-lab-status: model-relay-lab-status

claude-lab-setup: model-relay-build
	limactl start "$(LIMA_INSTANCE)"
	./scripts/setup-lima-claude.sh

claude-lab-status: model-relay-lab-status

model-relay-lab-setup: model-relay-build
	limactl start "$(LIMA_INSTANCE)"
	./scripts/setup-lima-model-relay.sh

model-relay-lab-status:
	limactl shell "$(LIMA_INSTANCE)" -- systemctl --no-pager --full status ampule-host-only-network.service ampule-pi-mock.service ampule-claude-mock.service ampule-model-relay.service

images:
	docker build --build-arg COMMAND=session-api -t ampule/session-api:$(IMAGE_TAG) .
	docker build --build-arg COMMAND=execution-pool-operator -t ampule/execution-pool-operator:$(IMAGE_TAG) .

require-local-context:
	./scripts/require-local-context.sh "$(KUBE_CONTEXT)" "$(KUBECTL)"

crd-upgrade: require-local-context
	$(KUBECTL) --context "$(KUBE_CONTEXT)" apply --server-side --force-conflicts --field-manager=ampule-crd-upgrader -f deploy/helm/ampule/crds/executionpools.yaml
	$(KUBECTL) --context "$(KUBE_CONTEXT)" wait --for=condition=Established crd/executionpools.execution.ampule.io --timeout=60s

deploy: require-local-context images crd-upgrade
	"$(HELM)" --kube-context "$(KUBE_CONTEXT)" upgrade --install ampule ./deploy/helm/ampule \
		--namespace "$(NAMESPACE)" --create-namespace --set image.tag="$(IMAGE_TAG)" --wait --timeout 3m
	$(KUBECTL) --context "$(KUBE_CONTEXT)" -n "$(NAMESPACE)" rollout restart deployment/session-api deployment/execution-pool-operator
	$(KUBECTL) --context "$(KUBE_CONTEXT)" -n "$(NAMESPACE)" rollout status deployment/session-api --timeout=90s
	$(KUBECTL) --context "$(KUBE_CONTEXT)" -n "$(NAMESPACE)" rollout status deployment/execution-pool-operator --timeout=90s
	$(KUBECTL) --context "$(KUBE_CONTEXT)" apply -f config/samples/executionpool-local.yaml

smoke: require-local-context
	$(KUBECTL) --context "$(KUBE_CONTEXT)" -n "$(NAMESPACE)" rollout status statefulset/postgres --timeout=90s
	$(KUBECTL) --context "$(KUBE_CONTEXT)" -n "$(NAMESPACE)" rollout status statefulset/checkpoint-store --timeout=90s
	$(KUBECTL) --context "$(KUBE_CONTEXT)" -n "$(NAMESPACE)" rollout status deployment/session-api --timeout=90s
	$(KUBECTL) --context "$(KUBE_CONTEXT)" -n "$(NAMESPACE)" rollout status deployment/execution-pool-operator --timeout=90s
	$(KUBECTL) --context "$(KUBE_CONTEXT)" get executionpools.execution.ampule.io local -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' | grep -q True

gateway-up: require-local-context
	./scripts/start-local-gateway.sh "$(KUBE_CONTEXT)" "$(NAMESPACE)" "$(KUBECTL)"

gateway-down:
	./scripts/stop-local-gateway.sh

node-deploy: node-build model-relay-build
	$(MAKE) gateway-up
	$(MAKE) model-relay-lab-setup
	limactl start "$(LIMA_INSTANCE)"
	$(KUBECTL) --context "$(KUBE_CONTEXT)" -n "$(NAMESPACE)" get secret ampule-node-auth -o jsonpath='{.data.bootstrap-secret}' | openssl base64 -d -A | limactl shell "$(LIMA_INSTANCE)" -- sudo sh -c 'install -d -m 0700 /etc/ampule/credentials; umask 077; cat > /etc/ampule/credentials/node-bootstrap; chown root:root /etc/ampule/credentials/node-bootstrap; chmod 0600 /etc/ampule/credentials/node-bootstrap'
	limactl shell "$(LIMA_INSTANCE)" -- sudo test -s /etc/ampule/credentials/node-bootstrap
	limactl copy bin/node-agent-linux-arm64 "$(LIMA_INSTANCE):/tmp/ampule-node-agent"
	limactl copy deploy/lima/ampule-node-agent.service "$(LIMA_INSTANCE):/tmp/ampule-node-agent.service"
	limactl copy guest/v0.7.3/image-manifest.json "$(LIMA_INSTANCE):/tmp/ampule-guest-image-manifest.json"
	limactl shell "$(LIMA_INSTANCE)" -- sudo install -m 0755 /tmp/ampule-node-agent /usr/local/bin/ampule-node-agent
	limactl shell "$(LIMA_INSTANCE)" -- sudo install -m 0644 /tmp/ampule-node-agent.service /etc/systemd/system/ampule-node-agent.service
	limactl shell "$(LIMA_INSTANCE)" -- sudo install -d -m 0755 /home/nashvincent.guest/microvm-lab/images
	limactl shell "$(LIMA_INSTANCE)" -- sudo install -m 0644 /tmp/ampule-guest-image-manifest.json /home/nashvincent.guest/microvm-lab/images/execution-plane-ubuntu-v0.7.3.ext4.manifest.json
	limactl shell "$(LIMA_INSTANCE)" -- sudo systemctl daemon-reload
	limactl shell "$(LIMA_INSTANCE)" -- sudo systemctl enable ampule-node-agent.service
	limactl shell "$(LIMA_INSTANCE)" -- sudo systemctl restart ampule-node-agent.service

node-status:
	limactl shell "$(LIMA_INSTANCE)" -- systemctl --no-pager --full status ampule-node-agent.service

two-node-lab-setup: node-build
	LIMA_INSTANCE="$(LIMA_INSTANCE)" SECOND_LIMA_INSTANCE="$(SECOND_LIMA_INSTANCE)" ./scripts/setup-second-lima-node.sh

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

model-relay-smoke: require-local-context
	./scripts/verify-model-relay.sh

checkpoint-smoke: require-local-context
	./scripts/verify-portable-checkpoints.sh "$(KUBE_CONTEXT)" "$(NAMESPACE)" "$(KUBECTL)"

two-node-smoke: require-local-context
	LIMA_INSTANCE="$(LIMA_INSTANCE)" SECOND_LIMA_INSTANCE="$(SECOND_LIMA_INSTANCE)" ./scripts/verify-two-node-restore.sh "$(KUBE_CONTEXT)" "$(NAMESPACE)" "$(KUBECTL)"

capacity-smoke: raw-smoke
	./scripts/verify-capacity-observability.sh "$(KUBE_CONTEXT)" "$(NAMESPACE)" "$(KUBECTL)"

node-security-smoke: require-local-context
	./scripts/verify-node-security.sh "$(KUBE_CONTEXT)" "$(NAMESPACE)" "$(KUBECTL)"

mvp-smoke: require-local-context
	./scripts/verify-model-relay.sh
	./scripts/verify-portable-checkpoints.sh "$(KUBE_CONTEXT)" "$(NAMESPACE)" "$(KUBECTL)"

undeploy: require-local-context
	"$(HELM)" --kube-context "$(KUBE_CONTEXT)" uninstall ampule --namespace "$(NAMESPACE)" --ignore-not-found
