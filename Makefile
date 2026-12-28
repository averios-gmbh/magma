DOCKER_IMAGE_NAME=magma
DOCKER_CONTAINER_NAME=magma
WORKSPACE_VOLUME=magma-workspace
LOCAL_WEB_PORT=8091
CONTAINER_WEB_PORT=8080
LOCAL_DOCKERFILE=Dockerfile_local

.PHONY: help build build-cli run test vet fmt tidy clean seed smoke \
	docker-build docker-run docker-run-daemon docker-logs docker-seed docker-clean

help: ## Show this help
	@grep -hE '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-18s\033[0m %s\n", $$1, $$2}'

# --- Local development -------------------------------------------------------

build: ## Build the service
	go build ./...

build-cli: ## Build the runnable binary into bin/
	go build -o bin/magma ./cmd/magma

run: ## Run the agent locally (reads ./config.yaml)
	go run ./cmd/magma serve

test: ## Run the tests
	go test ./...

vet: ## Run go vet
	go vet ./...

fmt: ## Format the code
	gofmt -w $(shell find . -name '*.go' -not -path './vendor/*')

tidy: ## Tidy the go module
	go mod tidy

clean: ## Remove build artifacts
	go clean ./...
	rm -rf bin

seed: ## Reset the local workspace with the embedded sample data
	go run ./cmd/magma seed --force

smoke: build-cli ## Run the smoke checks that need no docker (jail + runner)
	test/smoke/jail_check.sh bin/magma
	test/smoke/runner_smoke.sh

# --- Docker ------------------------------------------------------------------
# There is no Helm chart, proto or swagger in baseline scope, so there are no
# helm / proto / swagger targets here. The session store is an external
# MongoDB (sessions.mongo_uri); the run targets pass SESSIONS_MONGO_URI
# through when the shell environment defines it, so credentials never live in
# the committed config.
SESSIONS_ENV=$(if $(SESSIONS_MONGO_URI),-e SESSIONS_MONGO_URI="$(SESSIONS_MONGO_URI)")

docker-build: ## Build the docker image
	docker build \
		-f $(LOCAL_DOCKERFILE) \
		-t $(DOCKER_IMAGE_NAME):latest .

docker-run: ## Run the image in the foreground with a workspace volume
	docker run --rm -it \
		-p $(LOCAL_WEB_PORT):$(CONTAINER_WEB_PORT) \
		-v $(WORKSPACE_VOLUME):/workspace \
		$(SESSIONS_ENV) \
		$(DOCKER_IMAGE_NAME):latest

docker-run-daemon: ## Run the image as a named, restarting container
	docker rm -f $(DOCKER_CONTAINER_NAME) 2>/dev/null || true
	docker run -d --name $(DOCKER_CONTAINER_NAME) --restart always \
		-p $(LOCAL_WEB_PORT):$(CONTAINER_WEB_PORT) \
		-v $(WORKSPACE_VOLUME):/workspace \
		$(SESSIONS_ENV) \
		$(DOCKER_IMAGE_NAME):latest

docker-logs: ## Follow the daemon container's logs
	docker logs -f $(DOCKER_CONTAINER_NAME)

docker-seed: ## Populate the workspace volume with the sample data
	docker run --rm \
		-v $(WORKSPACE_VOLUME):/workspace \
		$(DOCKER_IMAGE_NAME):latest ./magma seed --force

docker-clean: ## Remove the daemon container and the workspace volume
	docker rm -f $(DOCKER_CONTAINER_NAME) 2>/dev/null || true
	docker volume rm $(WORKSPACE_VOLUME) 2>/dev/null || true