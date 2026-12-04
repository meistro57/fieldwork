BINARY=bin/fieldwork

.PHONY: env build service service-gpu service-infra logs dig parse embed query status verify site site-check test test-qdrant clean

# Create .env from .env.example, or update it in place keeping your values
env:
	@bash scripts/sync-env.sh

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

embed:
	go run ./cmd/fieldwork dig --phase embed $(ARGS)

# Retrieval + multimodal sanity check against the live collection (costs cents)
verify:
	go run ./cmd/fieldwork verify $(ARGS)

query:
	go run ./cmd/fieldwork query "$(QUERY)" $(ARGS)

status:
	go run ./cmd/fieldwork status $(ARGS)

# Regenerate the static research library from verified ingests (needs Qdrant + Redis)
site:
	python3 scripts/gen_catalog.py
	python3 scripts/gen_catalog.py --check
	node scripts/test_render.mjs

# Validate the committed catalog offline (no services needed)
site-check:
	python3 scripts/gen_catalog.py --check
	node scripts/test_render.mjs

test:
	go test ./...
	python3 -m compileall -q python/marker_service
	python3 scripts/gen_catalog.py --check
	node scripts/test_render.mjs

# Integration test against a live Qdrant (uses a throwaway collection)
test-qdrant:
	QDRANT_IT_URL=$${QDRANT_URL:-http://localhost:6333} go test ./internal/ingest -run Integration -v

clean:
	rm -rf bin
