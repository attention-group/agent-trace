.PHONY: run demo build web test sample

run: build
	./bin/agent-trace

demo: build
	./bin/agent-trace -demo

web: web/node_modules/.package-lock.json
	npm run build --prefix web

web/node_modules/.package-lock.json: web/package.json web/package-lock.json
	npm ci --prefix web --no-audit --no-fund

build: web
	go build -o bin/agent-trace .

test: web
	go test ./...
	node --test scripts/trace.test.mjs

sample:
	node scripts/sample.mjs
