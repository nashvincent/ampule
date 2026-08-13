SHELL := /bin/sh

KUBE_CONTEXT ?= rancher-desktop
KUBECTL ?= kubectl
HELM ?= /Applications/Rancher Desktop.app/Contents/Resources/resources/darwin/bin/helm
NAMESPACE ?= ampule-system
IMAGE_TAG ?= dev

.PHONY: fmt fmt-check test vet check build images require-local-context deploy smoke undeploy

fmt:
	gofmt -w $$(find cmd internal pkg -name '*.go' -type f)

fmt-check:
	@test -z "$$(gofmt -l $$(find cmd internal pkg -name '*.go' -type f))" || \
		(echo "Go files need formatting; run make fmt" >&2; exit 1)

test:
	go test ./...

vet:
	go vet ./...

check: fmt-check test vet

build:
	mkdir -p bin
	go build -o bin/session-api ./cmd/session-api
	go build -o bin/execution-pool-operator ./cmd/execution-pool-operator
	go build -o bin/node-agent ./cmd/node-agent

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
	$(KUBECTL) --context "$(KUBE_CONTEXT)" -n "$(NAMESPACE)" rollout status deployment/session-api --timeout=90s
	$(KUBECTL) --context "$(KUBE_CONTEXT)" -n "$(NAMESPACE)" rollout status deployment/execution-pool-operator --timeout=90s
	$(KUBECTL) --context "$(KUBE_CONTEXT)" get executionpools.execution.ampule.io local -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' | grep -q True

undeploy: require-local-context
	"$(HELM)" --kube-context "$(KUBE_CONTEXT)" uninstall ampule --namespace "$(NAMESPACE)" --ignore-not-found
