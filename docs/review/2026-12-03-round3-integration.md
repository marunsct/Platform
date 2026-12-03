# Round 3 integration run, 2026-12-03

Working tree of branch `launch-readiness` with the uncommitted work of W5, P2, P3, W13, P4, W9, P5, W7, W8, W10, W12, W11
(migrations 0102 to 0105). All tools ran in throwaway Docker containers (prefix `i6-`, `--rm`), fed a tarball of tracked
and untracked-not-ignored files. No commits, no pushes, the owner's stacks and `.env` files untouched.

| Step | Result |
|---|---|
| 1. `gofmt -l`, `go vet ./...` (root module and `sdk/go`) | Clean. The files flagged earlier (keycloak/appclients.go, api/appclient_test.go, conformance/checker.go, deletion_test.go) need no change now. The CHANGELOG markdown warning near line 784 could not be reproduced (no markdown linter in the repo or CI); nothing changed. |
| 2. ADR 0013 row in `docs/adr/README.md` | Added (status proposed). |
| 3. Go suite, as `make test` (Postgres 18, OpenFGA v1.22.0, `go test -count=1 ./...`) | All packages pass, including `internal/api` (107 s), `placement`, `store`, `conformance`, `datamap`, `assistant` (docs checks) and the OpenAPI/routes tests. Run without `-race` (CI uses `-race`). `sdk/go` passes. Skipped: Keycloak tests (`scripts/ci/test-keycloak.sh` needs a built image and host networking), Valkey tests, old-Postgres (14) placement test. |
| 3. Python SDK (`uv sync --locked`, pytest, Python 3.12) | 286 passed (CI uses 3.11 and 3.14, not run). |
| 3. TypeScript SDK (`npm ci`, typecheck, tests) | 221 passed, 0 failed. |
| 3. Contract vectors | The SDK suites that read `docs/contract/test-vectors.json` pass. Regenerating the file with `scripts/gen_contract_vectors.py` gives different output each run (random keys), so a byte comparison is not possible. `sdk/check-packages.sh` not run. |
| 3. Keycloak extension `mvn verify` (Java 21) | Passes (the error lines in the log are expected output of the tests). |
| 4. Portal, Node 24.20.0: `npm ci`, typecheck, tests, `npm run build`, `portal-size.mjs` | Typecheck passes; 79 files, 781 tests pass; build passes; size budgets all met (entry script 141.6 kB of 142.0, route chunk 29.1/30, assistant 23.2/25, css 10.4/12, cold load 182.1/215). Entry script has only 0.4 kB of headroom. |
| 4. Is `internal/portal/dist` a clean build? | **No.** The committed dist differs from a clean build in nearly every hashed file name. I did not replace it: replacing needs deleting the old `internal/portal/dist/*`, which the safety check refused. The clean build is in the scratchpad at `/tmp/claude-1000/-home-arun-Desktop-Platform/f5634e5a-32b8-46a0-904a-21249f01b8e9/scratchpad/dist-new`. The owner runs `make portal` (needed anyway for CI's `portal-dist-check`). |
| 5. Migrations 0001 to 0105 on an empty database | Applied by the store tests (all store and API tests run on a fresh migrated database); `TestEveryMigrationSaysWhetherItBreaksOlderBinaries` and the other schemacompat tests pass (0104 is split in two files, `0104_export_login.sql` and `0104_export_login_validate.sql`, both recorded). |
| 5. Upgrade from the released state | The released migrations 0100 and 0101 are unchanged since a58e38e. A temporary test (removed afterwards) migrated to before 0102, seeded an app, a retiring binding and a check login, then ran `Migrate` twice: all five new files recorded, `binding.data_delete_by` filled from the manifest ("operator"), a second run does nothing, an `export` login can be written. Passed. |
| 6. e2e (`scripts/e2e.sh`) | **Not run.** The script lets Docker Compose read `deploy/compose/.env` (the owner's file, which the rules forbid touching), its project is not `i6-` named, and the host had about 9 GB of memory free with the owner's stacks running. Run it on a quiet machine or in CI. |
| 7. OpenAPI/routes, assistant docs checks | Pass (inside the Go suite). |
| 7. Secret scan | `scripts/ci/secrets.sh` mounts the whole repo (with `.env`) and scans commits, so it was not run. Instead `gitleaks dir` (the pinned v8.30.1 image, no network) scanned the working tree without `.env`: 39 hits, all made-up test values in tests or docs: 26 JWTs in `docs/contract/test-vectors.json` (modified; regenerated vectors will have new fingerprints, so the ignore list may need entries after commit), plus one each in tests such as `cmd/matura/dataremote_test.go`, `internal/api/assistant_test.go`, `e2e/tests/invite.spec.ts`, `scripts/e2e_invite_signup.mjs` (3) and the spec's description of `launch_key` (a table description, not a value). `dir` mode ignores commit fingerprints, so the real CI scan of the new commit is the one that counts. |

Code changes made by the integrator: the ADR README row only. No test failures needed fixing.
