BINARY=bin/fieldwork

.PHONY: build service service-gpu service-infra logs dig parse query status test clean

build:
	mkdir -p bin
	go build -o $(BINARY) ./cmd/fieldwork

# Marker only (use when Qdrant/Redis already run on this machine)
service:
	docker compose up -d --build marker_service

service-gpu:
	docker compose -f docker-compose.yml -f docker-compose.gpu.yml up -d --build marker_service

# Marker + Qdrant + Redis
service-infra:
	docker compose --profile infra up -d --build

logs:
	docker compose logs -f marker_service

dig:
	go run ./cmd/fieldwork dig $(ARGS)

parse:
	go run ./cmd/fieldwork dig --phase parse $(ARGS)

query:
	go run ./cmd/fieldwork query "$(QUERY)" $(ARGS)

status:
	go run ./cmd/fieldwork status $(ARGS)

test:
	go test ./...
	python3 -m compileall -q python/marker_service

clean:
	rm -rf bin
