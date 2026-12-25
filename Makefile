# SPDX-License-Identifier: Apache-2.0
.PHONY: build bin test test-db vet fmt-check up down keycloak-ext portal portal-test portal-size portal-dist-check sdk-check \
	deploy-check vulncheck audit actionlint release-check e2e

# what `maturad version` and `matura version` report for binaries built by `make bin`
VERSION ?= $(shell git describe --tags --match 'v[0-9]*' --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null)
LDFLAGS = -s -w -X github.com/marunsct/Platform/internal/version.Version=$(VERSION) \
	-X github.com/marunsct/Platform/internal/version.Commit=$(COMMIT)

GOVULNCHECK = golang.org/x/vuln/cmd/govulncheck@v1.10.0
ACTIONLINT = rhysd/actionlint:1.7.12@sha256:b1934ee5f1c509618f2508e6eb47ee0d3520686341fec936f3b79331f9315667

build:
	go build ./...

# release-like binaries in bin/
bin:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/ ./cmd/maturad ./cmd/matura

vet:
	go vet ./...

fmt-check:
	@files="$$(gofmt -l .)"; test -z "$$files" || { echo "run gofmt -w on:"; echo "$$files"; exit 1; }

# integration tests need a Postgres superuser URL; test-db starts a local throwaway one
test-db:
	@scripts/test-postgres.sh

test:
	url="$$(scripts/test-postgres.sh)" && eval "$$url" && test -n "$$MATURA_TEST_DATABASE_URL" && go test -count=1 ./...

up:
	docker compose -f deploy/compose/compose.yaml up --build

down:
	docker compose -f deploy/compose/compose.yaml down

# real sign-in, sample people and a sample app (deploy/compose/quickstart.yaml), beside a development stack and never
# with its data; --env-file: a development stack's deploy/compose/.env changes nothing here
QUICKSTART = docker compose --env-file /dev/null -p matura-quickstart -f deploy/compose/compose.yaml \
	-f deploy/compose/quickstart.yaml

.PHONY: quickstart quickstart-down
quickstart:
	@$(QUICKSTART) up --build -d --wait || { echo; \
		echo "The quick start did not start. Its log: docker compose -p matura-quickstart logs maturad keycloak"; \
		echo "A port in use? Give the quick start other ports: docs/user-guide/getting-started.md"; \
		echo "To start afresh: make quickstart-down, then make quickstart"; exit 1; }
	@portal="http://localhost:$${MATURA_COMPOSE_PORT:-6001}/portal/"; mail="http://localhost:$${MATURA_COMPOSE_MAILPIT_PORT:-6003}"; \
	app="http://localhost:$${MATURA_QUICKSTART_APP_PORT:-6010}"; row='  %-34s %-34s %-21s %s\n'; echo; \
	printf "$$row" Open "" "Sign in as" Password; \
	printf "$$row" "$$portal" "the portal, as operator" olga@quickstart.test quickstart-olga-1; \
	printf "$$row" "$$portal" "the portal, as owner of Acme" ana@quickstart.test quickstart-ana-1; \
	printf "$$row" "$$app" "the sample app Notes, as a member" ben@quickstart.test quickstart-ben-1; \
	printf "$$row" "$$mail" "every email Matura sends" "" ""; echo; \
	echo "Use a private window for each person. These passwords are public: never put the quick start on a network."; \
	echo "make quickstart-down stops it and deletes its data."

quickstart-down:
	$(QUICKSTART) down -v --remove-orphans

# Keycloak extension (token mapper): Java 21 and Maven
keycloak-ext:
	cd keycloak/extensions && mvn -q -B package

# customer portal (web/portal): rebuilds internal/portal/dist, which is committed so go build needs no Node.
# Use the Node version in .node-version.
portal:
	cd web/portal && npm ci && npm run build

portal-test:
	cd web/portal && npm ci && npm run typecheck && npm test

# page sizes of the built bundle against the budget (docs/review/2026-11-29-portal-redesign.md §8.1, and the entry
# script's figure in scripts/portal-size.mjs): an overrun fails; PORTAL_SIZE_FLAGS=--report-only only prints it
PORTAL_SIZE_FLAGS =

portal-size:
	@node scripts/portal-size.mjs $(PORTAL_SIZE_FLAGS)

# fails when the committed bundle is not what a clean build of web/portal produces
portal-dist-check: portal
	@node scripts/portal-size.mjs $(PORTAL_SIZE_FLAGS)
	@changed="$$(git status --porcelain --untracked-files=all -- internal/portal/dist)"; test -z "$$changed" || \
		{ echo "$$changed"; echo "internal/portal/dist is not the build of web/portal: run make portal and commit it"; exit 1; }

# the documentation against itself and the code: links and headings, page lists, settings, screens, the assistant's
# search and catalogue, the loops' connections (Go only, a few seconds; `make test` runs them too)
.PHONY: docs-check
docs-check:
	go test -count=1 -run '^(TestDocs|TestCatalogue|TestLeaderConns)' ./internal/assistant/knowledge \
		./internal/assistant/catalogue ./internal/config ./internal/store

# packs each SDK and installs it into an empty project (node, uv and go)
sdk-check:
	sdk/check-packages.sh

# chart, realm, Compose file, a realm import into the built Keycloak image, and backup and restore (helm and docker)
deploy-check:
	deploy/test.sh --live
	deploy/test-backup.sh

vulncheck:
	go run $(GOVULNCHECK) ./...
	cd sdk/go && go run $(GOVULNCHECK) ./...

audit:
	cd web/portal && npm audit
	cd sdk/typescript && npm audit
	cd sdk/react && npm audit
	cd examples/express && npm audit
	cd examples/nextjs && npm audit

actionlint:
	docker run --rm -v "$(CURDIR)":/repo:ro -w /repo $(ACTIONLINT) -color

# whether a tag could be released, and the release scripts' own tests: make release-check TAG=v1.0.0
release-check:
	scripts/release/test.sh
	scripts/release/check.sh "$(TAG)"

# the whole product against its own copy of the Compose stack (docs/guide/end-to-end-tests.md)
e2e:
	scripts/e2e.sh
