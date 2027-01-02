.PHONY: run build supervisor test check db

db:
	docker compose up -d --wait db
run:
	go run ./cmd/server
build:
	go build -trimpath -ldflags="-s -w" -o bin/release-control ./cmd/server
	go build -trimpath -ldflags="-s -w" -o bin/rcp-supervisor ./cmd/supervisor
	go build -trimpath -ldflags="-s -w" -o bin/rcp-worker ./cmd/worker
	go build -trimpath -ldflags="-s -w" -o bin/rcp-publisher ./cmd/publisher
	go build -trimpath -ldflags="-s -w" -o bin/rcp-registry-observer ./cmd/registry-observer

supervisor:
	go build -o bin/rcp-supervisor ./cmd/supervisor
test:
	go test -race ./...
check:
	test -z "$$(gofmt -l cmd internal web)"
	go vet ./...
	node --check web/static/app.js
	node --check web/static/external.js
	node --check web/static/owner-work.js
	node --check web/static/branches.js
	node --check web/static/retention.js
	node --check web/static/flow.js
	node --check web/static/library.js
	node --check web/static/workspace.js
	node --check web/static/live.js
	node --check web/static/graph.js
	node --check web/static/runtime.js
	node --check web/static/worker-history.js
	node --check web/static/pipelines.js
	node --check web/static/settings.js
	node --check web/static/plugins/jenkins.js
	node --check web/static/plugins/jira.js
	node --check scripts/export-configuration.mjs
	node --check scripts/backup.mjs
	node web/check.mjs
	node web/auth-check.mjs
	node web/names-check.mjs
	node web/overview-check.mjs
	node web/workspace-check.mjs
	node web/live-check.mjs
	node web/routes-check.mjs
	node web/graph-check.mjs
	node web/branch-state-check.mjs
	node web/runtime-check.mjs
	node web/worker-history-check.mjs
	node web/pipelines-check.mjs
	node web/settings-check.mjs
	node web/plugins-off-check.mjs
	node web/intelligence-check.mjs
	python3 -m unittest discover -s examples/github-actions -p 'test_*.py'
	python3 -m unittest discover -s scripts -p 'test_*.py'
	go test -race ./...
	go build -trimpath -ldflags="-s -w" -o bin/release-control ./cmd/server
	go build -trimpath -ldflags="-s -w" -o bin/rcp-supervisor ./cmd/supervisor
	go build -trimpath -ldflags="-s -w" -o bin/rcp-worker ./cmd/worker
	go build -trimpath -ldflags="-s -w" -o bin/rcp-publisher ./cmd/publisher
	go build -trimpath -ldflags="-s -w" -o bin/rcp-registry-observer ./cmd/registry-observer
