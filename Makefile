# Image URL to use all building/pushing image targets
IMG ?= lewisfelix24/talpa-cybernemo:dev

# ENV variables for sample-config
CONTROLLERIP ?= $(shell grep CONTROLLER_IP .env | cut -d '=' -f2)
NODENAME ?= $(shell grep NODE_NAME .env | cut -d '=' -f2)
NEDNAME ?= brtun

# CONTAINER_TOOL defines the container tool to be used for building images.
CONTAINER_TOOL ?= docker

# Setting SHELL to bash allows bash commands to be executed by recipes.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

.PHONY: all
all: build

##@ General

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Build

.PHONY: docker-build
docker-build: ## Build docker image with the manager.
	$(CONTAINER_TOOL) build -t ${IMG} -f ./Dockerfile .

.PHONY: docker-push
docker-push: ## Push docker image with the manager.
	$(CONTAINER_TOOL) push ${IMG}

# PLATFORMS defines the target platforms for the manager image be built to provide support to multiple
# architectures. (i.e. make docker-buildx IMG=myregistry/mypoperator:0.0.1). To use this option you need to:
# - be able to use docker buildx. Morinternal: refactored inits to three distinct packagese info: https://docs.docker.com/build/buildx/
# - have enabled BuildKit. More info: https://docs.docker.com/develop/develop-images/build_enhancements/
# - be able to push the image to your registry (i.e. if you do not set a valid value via IMG=<myregistry/image:<tag>> then the export will fail)
# To adequately provide solutions that are compatible with multiple platforms, you should consider using this option.
PLATFORMS ?= linux/arm64,linux/amd64,linux/s390x,linux/ppc64le
.PHONY: docker-buildx
docker-buildx: ## Build and push docker image for the manager for cross-platform support
	# copy existing Dockerfile and insert --platform=${BUILDPLATFORM} into Dockerfile.cross, and preserve the original Dockerfile
	sed '1 s/^FROM[[:space:]]\+/FROM --platform=$${BUILDPLATFORM} /' Dockerfile > Dockerfile.cross
	- $(CONTAINER_TOOL) buildx create --name project-v3-builder
	$(CONTAINER_TOOL) buildx use project-v3-builder
	- $(CONTAINER_TOOL) buildx build --push --platform=$(PLATFORMS) --tag ${IMG} -f Dockerfile.cross .
	- $(CONTAINER_TOOL) buildx rm project-v3-builder
	rm Dockerfile.cross

##@ Development

.PHONY: generate-proto
generate-proto: ## Generate gRPC code from .proto file.
	mkdir -p pkg/attachmentpb
	protoc -I=api/v1 --go_out=paths=source_relative:./pkg/attachmentpb --go-grpc_out=paths=source_relative:./pkg/attachmentpb api/v1/attachment.proto
	protoc -I=api/v1 --go_out=paths=source_relative:./pkg/nedpb --go-grpc_out=paths=source_relative:./pkg/nedpb api/v1/ned.proto

.PHONY: sample-config
sample-config: ## Create sample config.json if it doesn't exist.
	@mkdir -p config # Ensure the config directory exists
	echo "{\"controllerPort\":\"6633\",\"controllerIp\":[\"$(CONTROLLERIP)\"],\"nodeName\":\"$(NODENAME)\",\"switchName\":\"$(NEDNAME)\"}" > config/config.json; \
	echo "{\"name\":\"$(NODENAME)\",\"nodeIP\":\"$(CONTROLLERIP)\",\"neighborNodes\":[\"\"]}" > config/neighbors.json; \
	echo "{\"Nodes\":[{\"name\":\"node1\",\"nodeIP\":\"10.0.0.1\",\"neighborNodes\":[\"node2\"]},{\"name\":\"node2\",\"nodeIP\":\"10.0.0.2\",\"neighborNodes\":[\"node1\",\"node3\"]},{\"name\":\"node3\",\"nodeIP\":\"10.0.0.3\",\"neighborNodes\":[\"node2\"]}],\"Links\":[{\"endpointA\":\"node1\",\"endpointB\":\"node2\"},{\"endpointA\":\"node2\",\"endpointB\":\"node3\"}]}" > config/topology.json;

##@ Run

.PHONY: run
run: ## Run the application.
	sudo /usr/local/go/bin/go run ./cmd/ned-server --config_dir ./config/config.json --neighbors_dir ./config/neighbors.json

##@ OVS

.PHONY: deploy-ovs
deploy-ovs: ## Deploy OVS server and switch.
	ovsdb-server --remote=punix:/var/run/openvswitch/db.sock --remote=db:Open_vSwitch,Open_vSwitch,manager_options --pidfile=/var/run/openvswitch/ovsdb-server.pid --detach
	ovs-vsctl --db=unix:/var/run/openvswitch/db.sock --no-wait init
	ovs-vswitchd --pidfile=/var/run/openvswitch/ovs-vswitchd.pid --detach

.PHONY: clean
clean: ## Clean up OVS bridge.
	sudo ovs-vsctl del-br brtun

.PHONY: integration-test
integration-test: ## Run OVS integration tests in Docker
	$(CONTAINER_TOOL) build -t ovs-integration-test -f test/integration/Dockerfile .
	$(CONTAINER_TOOL) run --privileged --rm ovs-integration-test
