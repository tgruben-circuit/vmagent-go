.PHONY: build build-dashboard embed-dashboard clean

build: build-dashboard embed-dashboard build-go

build-dashboard:
	cd dashboard && npm run build

embed-dashboard:
	rm -rf observability/dashboard_dist
	cp -r dashboard/dist observability/dashboard_dist
	touch observability/dashboard_dist/.gitkeep

build-go:
	go build -o bin/vmagent-scheduler ./cmd/vmagent-scheduler/
	go build -o bin/vmagent-worker ./cmd/vmagent-worker/

clean:
	rm -rf bin/ observability/dashboard_dist dashboard/dist

.PHONY: infra-up infra-down infra-logs

infra-up:
	docker compose up -d
	@echo "NATS:     nats://localhost:4222"
	@echo "MinIO:    http://localhost:9000  (minioadmin/minioadmin)"
	@echo "MinIO UI: http://localhost:9001"
	@echo "Postgres: postgres://juicefs:juicefs@localhost:5432/juicefs"

infra-down:
	docker compose down

infra-logs:
	docker compose logs -f
