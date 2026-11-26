.PHONY: build test test-db vet fmt-check up down keycloak-ext portal portal-test portal-dist-check sdk-check \
	deploy-check vulncheck audit actionlint

GOVULNCHECK = golang.org/x/vuln/cmd/govulncheck@v1.10.0
ACTIONLINT = rhysd/actionlint:1.7.12@sha256:b1934ee5f1c509618f2508e6eb47ee0d3520686341fec936f3b79331f9315667

build:
	go build ./...

vet:
	go vet ./...

fmt-check:
	@files="$$(gofmt -l .)"; test -z "$$files" || { echo "run gofmt -w on:"; echo "$$files"; exit 1; }

# integration tests need a Postgres superuser URL; test-db starts a local throwaway one
test-db:
	@scripts/test-postgres.sh

test:
	eval "$$(scripts/test-postgres.sh)" && go test -count=1 ./...

up:
	docker compose -f deploy/compose/compose.yaml up --build

down:
	docker compose -f deploy/compose/compose.yaml down

# Keycloak extension (token mapper): Java 21 and Maven
keycloak-ext:
	cd keycloak/extensions && mvn -q -B package

# customer portal (web/portal): rebuilds internal/portal/dist, which is committed so go build needs no Node.
# Use the Node version in .node-version.
portal:
	cd web/portal && npm ci && npm run build

portal-test:
	cd web/portal && npm ci && npm run typecheck && npm test

# fails when the committed bundle is not what a clean build of web/portal produces
portal-dist-check: portal
	@changed="$$(git status --porcelain --untracked-files=all -- internal/portal/dist)"; test -z "$$changed" || \
		{ echo "$$changed"; echo "internal/portal/dist is not the build of web/portal: run make portal and commit it"; exit 1; }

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

actionlint:
	docker run --rm -v "$(CURDIR)":/repo:ro -w /repo $(ACTIONLINT) -color
