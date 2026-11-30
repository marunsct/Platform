# Portal baseline, before the redesign

*2026-11-29 · work package R0 of [2026-11-29-portal-redesign.md](2026-11-29-portal-redesign.md). The portal measured
is the one committed at `10e20f0` (branch `launch-readiness`), before any change of the redesign.*

## How it was measured

`e2e/tests/perf.spec.ts` against a throwaway copy of the end-to-end stack (its own Compose project, `maturad` with
`MATURA_AUTH=oidc`, Keycloak, the seed organisation of `seed.setup.ts`), built from `git archive` of the commit.
Chromium (Playwright 1.64), Desktop Chrome profile, everything on one workstation (Intel Core Ultra 7 265K, Docker
29.9.3). No network or processor throttling: network time is close to nothing, so these are **lower bounds**, useful to
compare runs on the same machine and not as what a person far from the server sees. The CI runner's numbers will differ;
the `e2e` job uploads them as the artifact `portal-perf`.

- *Cold load*: a new browser context with only the identity provider's session cookie, so nothing is cached and the
  portal signs in silently (script, redirect, callback, token). Five runs; times are medians, layout shift the worst.
- *Ready*: from opening the address to the heading with nothing loading.
- *Second navigation*: from the click on a navigation link to the first frame with the heading and nothing loading,
  between two pages already visited. Five round trips.
- *First visit*: the same to a page not yet visited, after the pointer rested 150 ms on its link. One sample each.

Largest Contentful Paint was not recorded.

## Sizes

`node scripts/portal-size.mjs` on the committed bundle (gzip level 9; kB is 1000 bytes).

| File | Raw | gzip |
|---|---|---|
| `assets/index-*.js` | 495.2 kB | 147.4 kB |
| `assets/pages-*.js` (operator area) | 75.0 kB | 19.0 kB |
| `assets/index-*.css` | 25.9 kB | 6.1 kB |
| Fonts | none | none |

| Budget (§8.1) | Value | Budget | |
|---|---|---|---|
| Entry script, gzip | 147.4 kB | 135 kB | **over** |
| Largest route chunk, gzip | 19.0 kB | 30 kB | within |
| Stylesheet, gzip | 6.1 kB | 12 kB | within |
| Fonts | 0 | 110 kB | within |
| Cold load, if compressed | 153.5 kB | 215 kB | within |
| Cold load, as served today (uncompressed) | 521.1 kB | 215 kB | **over** |

## Cold load

| Page | Ready | First page query sent | Layout shift | On the wire: all `maturad` | script | style | font |
|---|---|---|---|---|---|---|---|
| Overview | 207 ms | 151 ms | 0.0049 | 530.9 kB | 495.9 kB | 26.5 kB | 0 |
| Members | 208 ms | 153 ms | 0.0069 | 529.1 kB | 495.9 kB | 26.5 kB | 0 |
| Audit log | 199 ms | 150 ms | 0.0045 | 538.4 kB | 495.9 kB | 26.5 kB | 0 |
| Operator Tenants | 211 ms | 155 ms | **0.1068** | 603.0 kB | 571.5 kB | 26.5 kB | 0 |

A first run on a colder machine measured 252 to 274 ms to ready, with the same bytes, chain and layout shift (to
0.0001): treat differences under about 70 ms as noise.

## Requests before the first page's data

15 requests precede the first query of a page (Members shown; the other pages differ in the last line only, and the
operator area also fetches `assets/pages.js` before `/v1/me`):

1. `GET /portal/t/{id}/members`
2. `GET assets/index.js`
3. `GET assets/index.css`
4. `GET /portal/config.json`
5. identity provider: `GET .well-known/openid-configuration`
6. identity provider: `GET …/openid-connect/auth`
7. `GET /portal/callback`
8. `GET assets/index.js` (from the browser's cache)
9. `GET assets/index.css` (from the browser's cache)
10. `GET /portal/config.json` (again)
11. identity provider: `GET .well-known/openid-configuration` (again)
12. identity provider: `POST …/openid-connect/token`
13. `GET /v1/me`
14. `GET /v1/me/tenants` (after `/v1/me` answered)
15. `GET /v1/tenants/{id}/support-access` (the shell's banner, owners and admins)
16. `GET /v1/tenants/{id}/members` (the first query of the page)

The target of §8.1 after returning from sign-in is: script, token, then `/v1/me`, `/v1/me/tenants` and the page's data
together.

## Navigation

| Page (second navigation to it) | Median | Worst | Loading state seen | Longest task | First visit to the other page after 150 ms hover |
|---|---|---|---|---|---|
| Overview | 14 ms | 15 ms | no | none over 50 ms | Members: 15 ms, no loading state |
| Members | 15 ms | 16 ms | no | none over 50 ms | Overview: 34 ms, **loading state** |
| Audit log | 13 ms | 15 ms | no | none over 50 ms | Overview: 32 ms, **loading state** |
| Operator Tenants | 13 ms | 15 ms | no | none over 50 ms | Dashboard: 33 ms, **loading state** |

## Against the targets of §8.1

| Target | Today, on this machine |
|---|---|
| Second navigation ≤ 100 ms, no skeleton | met |
| First visit after 150 ms hover: no skeleton | **not met** (three of four; the fourth had its data from the page before) |
| Filter or search change keeps the previous rows | not measured here; the code does not keep them (finding P6) |
| Optimistic mutations in the same frame | not measured; two exist (finding P7) |
| Layout shift ≤ 0.05 | met on three pages, **not met** on operator Tenants (0.107) |
| No long task over 50 ms during navigation | met |

The time targets are met here largely because the server is on the same machine. Before R3 starts, either keep them as
they are for the CI runner, or add network throttling to `perf.spec.ts` and set them against that.
