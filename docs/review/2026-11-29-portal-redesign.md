# Portal redesign: review and plan

*2026-11-29 · review of `web/portal` at commit `1d85206` (branch `launch-readiness`), with the plan to redesign it.
Planning only: no product code was changed. The assistant is planned separately in
[2026-11-29-assistant.md](2026-11-29-assistant.md); this document reserves its place in the layout. Four access features the owner added on the same day (turning the
second factor off, sign-in with Google or GitHub, an app launcher, per-organisation self sign-up) get their
behaviour, API and Keycloak design in [2026-11-29-access-features.md](2026-11-29-access-features.md), which was not
yet written when this was; this document only places their screens (section 7.5) and never defines their backend.
Where the two disagree on a name, an address or a field, that document wins and section 7.5 is adjusted.*

The owner's brief: "I am not that impressed with the UI; redesign it to improve and give better UX. I want a much
snappier UI which is rich looking and feels fast and fluid."

## 1. Summary

The portal is correct, careful and accessible in its details (the organisation switcher, the dialogs and the error
texts are well made), but it looks and behaves like an unstyled admin template:

- **It looks flat.** Grey text on near-white, one border weight, one radius, no elevation, no typeface of its own
  (the named fonts are not shipped), 13 px body text, and monochrome avatars and badges.
- **It is slower than it needs to be.** The whole customer portal is one 495 kB script that maturad serves
  uncompressed; every page shows a skeleton first because nothing is fetched ahead; only two of about forty
  mutations update the screen before the server answers; filters blank the list on each change.
- **Navigation is a flat list of eleven links** with no grouping, no search, no keyboard shortcuts and no
  breadcrumbs, and the long pages (Settings, operator tenant, operator app) are single columns of stacked sections.
- **Mobile works but is cramped**: 28–32 px controls, header buttons that cannot wrap, tables that lose columns
  instead of reflowing, and a menu drawer that is not a dialog.

The plan keeps the architecture (React 19, TanStack Router and Query, Tailwind 4, own UI kit, static files embedded
in maturad, strict Content-Security-Policy) and changes five things:

1. A new visual language, **"Ink and Paper"**: a dark navigation rail that carries the organisation's identity, a
   bright layered content canvas, a real type scale in a shipped typeface, colour used as information.
2. A grouped navigation with a command palette, breadcrumbs and page titles.
3. A larger shared component kit, so pages stop hand-rolling the same patterns.
4. A performance programme with a budget enforced in CI: compression, route splitting, data prefetch on intent,
   optimistic mutations, view transitions.
5. Mobile, dark mode, reduced motion and accessibility checked on every page by the end-to-end suite.
6. Places for the four new access features: the organisation's home becomes an **app launcher**, sign-in and
   sign-up get a designed family of pages, and the sign-in settings get one place for organisations and one for
   operators (section 7.5).

Existing accessible names, headings, routes and wording stay as they are unless section 9 lists a change, so the
existing tests remain the safety net.

## 2. How the portal is built and served (constraints)

| Fact | Evidence | Consequence |
|---|---|---|
| Static single-page app, built by Vite into `internal/portal/dist`, embedded in maturad and served at `/portal/` | `web/portal/vite.config.ts:12-19`, `internal/portal/portal.go:18-19` | No server rendering; nothing else to deploy |
| The build output is committed; CI fails when it differs from a clean build | `Makefile:53-55`, `CONTRIBUTING.md:31` | Every portal change rebuilds `dist`. Parallel builders must not each commit `dist` (section 10) |
| CSP: `default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self' <issuer origin>; form-action 'none'; frame-ancestors 'none'` | `internal/portal/portal.go:57-65`; asserted by `internal/api/portal_test.go:37-63`, which also refuses `<script>` or `<style` in `index.html` | No CDN, no inline script, no `<style>` elements, no web fonts from elsewhere. See the rule below |
| Assets under `assets/` are served `immutable` for a year; `index.html` is `no-cache`; `config.json` is `no-store` | `internal/portal/portal.go:84-112` | Hashed file names are safe to cache; fonts must also be emitted under `assets/` |
| maturad does not compress responses | no `gzip` or `Accept-Encoding` handling anywhere in `internal/` or `cmd/` (searched); the Helm chart and Compose add none | The 495 kB script travels as 495 kB unless a proxy in front compresses |
| Tokens are kept in memory only; a reload goes through the identity provider again | `web/portal/src/lib/auth.ts:2-4`; `e2e/tests/signin.spec.ts` forbids tokens in storage | A reload always costs a redirect round trip. This stays |
| Licence policy: permissive licences only (Apache-2.0, MIT, BSD, ISC, MPL-2.0) | `docs/adr/0002-licence-policy.md`; the `deps/licences.yaml` check it names does not exist yet | New dependencies are listed in section 8 with their licences; fonts need the SIL OFL 1.1 added to the policy (owner decision D3) |
| Exact dependency versions, lock file, Node 24.20.0 | `web/portal/package.json`, `.node-version` | New packages are pinned exactly |

**What the CSP allows and forbids in practice.** `style-src 'self'` blocks `<style>` elements and `style="…"`
attributes that arrive as markup (`innerHTML`, `setAttribute("style", …)`). It does not block styles set through the
CSS object model (`element.style.setProperty`), which is how React applies a `style` prop and how positioning
libraries move a popover. So:

- Allowed: React `style` props for computed geometry (virtual list offsets, popover position, meter widths), the Web
  Animations API, View Transitions, CSS in the built stylesheet.
- Forbidden: any dependency that injects a `<style>` element or writes style attributes as markup (most CSS-in-JS,
  several toast, drawer and scroll-area libraries). The portal has no `style=` today (searched `src/`), and every
  end-to-end test already fails on a console error (`e2e/support/portal.ts:24-60`), which is how a CSP violation
  shows up. Work package R0 adds an explicit `securitypolicyviolation` listener so the failure names its cause.

## 3. Findings

Paths are relative to the repository root. "U" marks a finding that affects how the portal feels to use, "V" how it
looks, "P" performance, "A" accessibility, "M" mobile.

### 3.1 Visual design

| # | Finding | Evidence |
|---|---|---|
| V1 | The fonts named in the theme are never shipped: no `@font-face`, no font files. The portal renders in whatever the operating system offers, so it looks different on every machine and never like the design in `docs/plan/18` | `web/portal/src/styles.css:110-111`; `web/portal/public/` holds only `favicon.svg` |
| V2 | Body text is 13 px everywhere, with 11 px for secondary text. Page titles are 18 px semibold, section titles 14 px: three sizes within 5 px of each other, so pages have no visible hierarchy | `styles.css:120`; `web/portal/src/app/states.tsx:14`; `web/portal/src/pages/Settings.tsx:151,184,237` |
| V3 | No elevation. Cards, tables and inputs are all a 1 px border on a surface one step lighter than the page; only menus and toasts have a (barely visible) shadow | `web/portal/src/ui/Table.tsx:7`; `states.tsx:123`; `web/portal/src/ui/Menu.tsx:27` |
| V4 | One radius (8 px, 10 px on dialogs) for every element regardless of size | `styles.css:30`; `web/portal/src/ui/Dialog.tsx:62` |
| V5 | Colour carries almost no information. Avatars are grey initials; the organisation mark is a one-letter blue square; every non-active tenant status shares the warning tone; neutral badges dominate | `states.tsx:116`; `web/portal/src/app/OrganisationSwitcher.tsx:58-60`; `web/portal/src/operator/status.tsx:9` |
| V6 | `--fg-subtle` (`oklch(0.6 …)`) is used for text (placeholders, "No permissions", menu labels, the "—" for empty cells). By calculation it is about 3.9:1 on the page background, below the 4.5:1 that WCAG AA asks of text. To be confirmed by the contrast test that R1 adds | `styles.css:14`; `web/portal/src/pages/Roles.tsx:53`; `web/portal/src/ui/Menu.tsx:53` |
| V7 | The dark theme's 23 values are written out twice (media query and `[data-theme="dark"]`) and can drift apart | `styles.css:33-85` |
| V8 | Destructive buttons look like ordinary ones (ghost or secondary): Remove, Leave, Revoke, Delete, Disable | `web/portal/src/pages/Members.tsx:162`; `web/portal/src/pages/Apps.tsx:194,234`; `web/portal/src/operator/TenantActions.tsx:85`; `web/portal/src/operator/UserDetail.tsx:74` |
| V9 | Empty states are a dashed box with a grey icon; several have no next step | `web/portal/src/ui/EmptyState.tsx:7`; `Members.tsx:88`; `web/portal/src/pages/Roles.tsx:36` |
| V10 | The invitation and consent pages maturad renders have their own palette (`#2f5bea`, `system-ui`) and do not look like the portal; the sign-in page is Keycloak's default theme | `internal/api/accept.html:7-21`; `internal/api/consent.html:7-9`; `keycloak/extensions/src/main/resources/theme-resources/` holds only the organisation chooser |
| V11 | Explanatory text sits as grey paragraphs between the header and the content and pushes the content down on every visit | `web/portal/src/app/JoinPolicy.tsx:9-16` (shown on Members and Invitations) |

### 3.2 Information architecture and flows

| # | Finding | Evidence |
|---|---|---|
| U1 | Eleven navigation links in one ungrouped list; an admin reads all of them to find one | `web/portal/src/app/Shell.tsx:43-55` |
| U2 | "My account" appears twice (sidebar section "You" and the user menu) | `Shell.tsx:165-167,208-211` |
| U3 | The browser tab always says "Matura": no page title, so history and several tabs are indistinguishable. No breadcrumbs | `web/portal/index.html:8`; no `document.title` anywhere in `src/` |
| U4 | No search or command palette: reaching "the SCIM token page of organisation X" is switcher, then link | — |
| U5 | The operator area is announced by a full-width blue strip above every page | `Shell.tsx:260` |
| U6 | Settings stacks six unrelated sections in one column (support access, requests, security policy, single sign-on only, plan and usage, delete) with no in-page navigation | `web/portal/src/pages/Settings.tsx:235-249`; `web/portal/src/pages/Security.tsx:142,184` |
| U7 | The operator's tenant page stacks six sections and its app page five, each waiting for the parent record | `web/portal/src/operator/TenantDetail.tsx:53-63`; `web/portal/src/operator/Apps.tsx:317-339` |
| U8 | Audit log switches between "Events" and "Streaming destinations" with two pressed buttons kept in component state: the view is lost on reload and cannot be linked | `web/portal/src/pages/Audit.tsx:35,67-73` |
| U9 | The Roles page keeps the chosen app in component state for the same reason | `web/portal/src/pages/Roles.tsx:75` |
| U10 | Members invites by navigating to another page with `?invite=true` | `web/portal/src/pages/Members.tsx:77` |
| U11 | App access renders every app as a full card with its grants table and services table open; with several apps the page is very long, and the member picker is a plain `<select>` of every member | `web/portal/src/pages/Apps.tsx:173-247,58-68` |
| U12 | Audit events open as raw JSON in a `<pre>` inside the table row | `web/portal/src/app/AuditLog.tsx:119-123` |
| U13 | Manifests are pasted as raw JSON; the button shows an upload icon but there is no file picker | `web/portal/src/operator/AppManifest.tsx:247`; `web/portal/src/operator/Apps.tsx:34` |
| U14 | Action wording is inconsistent: the button "Disable" produces the toast "Delivery paused"; withdrawing a request toasts "Support access ended"; two places fall back to "Couldn't do that" | `web/portal/src/operator/AppWebhooks.tsx:32,89`; `web/portal/src/app/support.ts:83`; `web/portal/src/pages/ManageMember.tsx:83`; `web/portal/src/operator/UserDetail.tsx:46` |
| U15 | Confirmation is uneven: Reactivate, Resend, Withdraw request, webhook Disable and Drain run at once, while comparable actions ask first | `web/portal/src/operator/UserDetail.tsx:70`; `web/portal/src/operator/OwnerInvitation.tsx`; `web/portal/src/operator/Services.tsx:136` |
| U16 | Overview is four counts and four facts. It does not show what needs attention (pending support request, expiring invitations, plan limits reached, failing audit destination, unverified domain) | `web/portal/src/pages/Overview.tsx:73-93` |
| U17 | The operator dashboard is three counts and a table that repeats the Apps page; nothing links anywhere | `web/portal/src/operator/Dashboard.tsx:18-24,45-60` |
| U18 | Secrets shown once are implemented four times with different controls | `web/portal/src/pages/Invitations.tsx:118-147`; `web/portal/src/pages/Agents.tsx:29`; `web/portal/src/pages/Scim.tsx:162-163`; `web/portal/src/pages/AuditSinks.tsx:170-171`; `web/portal/src/operator/OnceDialog.tsx` |

### 3.3 Performance, measured

Measured on this commit with the committed toolchain (`npm run build`; gzip level 9; attribution from a source-map
build written outside the repository). No Largest Contentful Paint or interaction timings were measured, because that
needs the running stack; R0 records them before anything changes.

| File | Raw | gzip |
|---|---|---|
| `assets/index-*.js` (everything except the operator area) | 495.0 kB | 147.4 kB |
| `assets/pages-*.js` (operator area) | 75.0 kB | 18.9 kB |
| `assets/index-*.css` | 25.9 kB | 6.1 kB |
| **Cold load for a customer** (script + style) | **520.9 kB as served today** | 153.5 kB if compressed |

What is inside the 495 kB entry script (raw): `react-dom` 202 kB, the customer pages 83 kB, `@tanstack/router-core`
and `react-router` 64 kB, `@tanstack/query-core` and `react-query` 38 kB, `src/app` 33 kB, `lucide-react` 14 kB (45
icons), `src/lib` 14 kB, `src/ui` 9 kB, React 8 kB, the rest 13 kB.

| # | Finding | Evidence |
|---|---|---|
| P1 | maturad serves the portal uncompressed: 521 kB instead of about 154 kB | section 2 |
| P2 | All fifteen customer pages are imported eagerly into the entry script; only the operator area is split | `web/portal/src/app/router.tsx:5-19,44-60` |
| P3 | `defaultPreload: "intent"` is set but does nothing useful: no route has a loader and the customer pages are already in the bundle, so hovering a link fetches no data | `router.tsx:69`; no `loader:` anywhere in `src/` |
| P4 | Start-up is a chain of seven sequential steps: script, `config.json`, OpenID discovery, redirect to the identity provider, token exchange, `/v1/me`, `/v1/me/tenants` (which waits for `/v1/me`), and only then the page's own queries | `web/portal/src/main.tsx:57,76-81`; `web/portal/src/lib/auth.ts:123-139`; `web/portal/src/app/queries.ts:43` |
| P5 | Start-up shows a centred spinner, then the shell, then skeletons: three different layouts in a row | `main.tsx:52-56`; `Shell.tsx:275-276` |
| P6 | No query keeps its previous data: each filter or search change replaces the list with a skeleton | no `placeholderData` anywhere in `src/`; `web/portal/src/operator/Tenants.tsx:52`; `web/portal/src/operator/Users.tsx:31`; `web/portal/src/app/AuditLog.tsx:53-58,77-78` |
| P7 | Only two mutations are optimistic (member role, revoke grant). Everything else waits for the server and then refetches | `web/portal/src/pages/Members.tsx:39-56`; `web/portal/src/pages/Apps.tsx:154-168` |
| P8 | Operator mutations invalidate every operator query, including every loaded page of the infinite lists | `operatorKeys.all` in `web/portal/src/operator/NewTenant.tsx:24`, `TenantPlan.tsx:31`, `TenantActions.tsx:56`, `UserDetail.tsx:48`, `Plans.tsx:37` |
| P9 | Detail pages load in two waves although every section needs only the id in the address | `web/portal/src/operator/TenantDetail.tsx:53-63`; `web/portal/src/operator/Apps.tsx:310-339` (the app page loads the whole app list to find one) |
| P10 | Two lists poll every 5 s whatever their state | `web/portal/src/pages/AuditSinks.tsx:44`; `web/portal/src/operator/AppWebhooks.tsx:132` |
| P11 | Page headers are rendered inside the query view on several pages, so the title appears with the data and the page jumps | `web/portal/src/pages/Overview.tsx:46-49`; `web/portal/src/operator/TenantDetail.tsx` |
| P12 | Skeletons are one generic shape (avatar, line, line) for tables, cards and forms alike, so content changes shape when it arrives | `web/portal/src/app/states.tsx:22-34` |
| P13 | The member list is fetched whole and rendered whole; search is on the client. Fine for hundreds, slow for thousands. The API takes no `limit` or `cursor` on this route (to confirm in `api/openapi.yaml`) | `web/portal/src/lib/endpoints.ts:72`; `web/portal/src/pages/Members.tsx:86-87,111` |
| P14 | Default `staleTime` is 15 s, so going back to a page after 16 s refetches and, with P6, flickers | `web/portal/src/main.tsx:36` |
| P15 | No bundle-size check: only Vite's 600 kB warning | `web/portal/vite.config.ts:18` |
| P16 | The only animation is one 160 ms fade used for dialogs, menus, toasts and the drawer; there are no exit animations and no transition between pages | `web/portal/src/styles.css:134-147` |

### 3.4 Accessibility

What is already good and must not regress: the switcher's combobox and listbox model
(`OrganisationSwitcher.tsx:112-206`), native `<dialog>` with a guarded backdrop click (`Dialog.tsx:52-65`), one `h1`
per page, labelled regions, focus rings, `aria-current` on navigation, reduced-motion handling, axe on the chooser
pages.

| # | Finding | Evidence |
|---|---|---|
| A1 | Dialogs have no accessible name: the `<dialog>` carries neither `aria-labelledby` nor `aria-label` | `web/portal/src/ui/Dialog.tsx:52-65` (no `aria-labelledby` anywhere in `src/`) |
| A2 | Field errors and hints are not connected to their control (`aria-describedby`), and most inline errors are not announced | `web/portal/src/ui/Input.tsx:31-41`; `web/portal/src/operator/AppSecrets.tsx:107`; `AppWebhooks.tsx:186`; `TenantActions.tsx:129,161` |
| A3 | `Menu` declares `role="menu"` but has no arrow-key movement and does not move focus into the menu or back to the trigger | `web/portal/src/ui/Menu.tsx:9-19,24-33` |
| A4 | Toasts disappear after 4 s (8 s for errors) with no pause on hover or focus; an error with instructions can vanish while being read | `web/portal/src/ui/Toast.tsx:36` |
| A5 | Repeated row buttons ("Edit", "Delete", "Revoke", "Test", "Manage", "Remove") have no row context in their name | `web/portal/src/pages/Members.tsx:157-164`; `web/portal/src/operator/Apps.tsx:284-289`; `Services.tsx:175-183` |
| A6 | Descriptions shown only as `title` tooltips cannot be reached by keyboard or touch | `web/portal/src/pages/Roles.tsx:55`; `web/portal/src/pages/Audit.tsx:57`; `web/portal/src/operator/Apps.tsx:287` |
| A7 | No skip link; the first Tab stop on every page is the sidebar | `web/portal/src/app/Shell.tsx:241-244` |
| A8 | The tab list on Roles has `role="tab"` buttons without arrow-key movement or `tabpanel` | `web/portal/src/pages/Roles.tsx:97-112` |
| A9 | Status is sometimes colour only (tones of badges that all read "warning") | `web/portal/src/operator/status.tsx:9`; `Services.tsx:172` |
| A10 | axe runs on four states only; no page of the tenant or operator area is checked, nor dark mode | `e2e/tests/organisations.spec.ts`; `e2e/playwright.config.ts` (Desktop Chrome only) |

### 3.5 Mobile

| # | Finding | Evidence |
|---|---|---|
| M1 | The menu drawer is a `div`, not a dialog: no focus trap, no Escape, the page behind stays reachable | `web/portal/src/app/Shell.tsx:245-252` |
| M2 | Controls are 28 px and 32 px high, below the 44 px comfortable touch size, at every width | `web/portal/src/ui/Button.tsx:17-18`; `web/portal/src/ui/Input.tsx:7` |
| M3 | Page-header actions cannot wrap; three buttons overflow a phone | `web/portal/src/app/states.tsx:17`; `web/portal/src/ui/Button.tsx:35` |
| M4 | Tables hide columns below breakpoints, so facts (app roles, joined date, target, expiry) are simply absent on a phone, and action clusters force sideways scrolling | `web/portal/src/pages/Members.tsx:105-107`; `web/portal/src/app/AuditLog.tsx:91`; `web/portal/src/operator/Services.tsx:174` |
| M5 | Dialogs cannot scroll: a long form is clipped on a short screen | `web/portal/src/ui/Dialog.tsx:62` (`overflow-hidden`, no scrolling body); one page works around it at `web/portal/src/operator/AppManifest.tsx:244` |
| M6 | Fixed column grids in forms | `web/portal/src/operator/limits.tsx:59`; `NewTenant.tsx:57`; `web/portal/src/pages/Invitations.tsx:100` |
| M7 | The mobile header says "Matura" whatever the configured product name is | `Shell.tsx:258` (the sidebar uses `config.product` at `:192`) |
| M8 | No end-to-end test uses a phone viewport on the portal | `e2e/playwright.config.ts` |

### 3.6 Empty, error and sign-in states

| # | Finding | Evidence |
|---|---|---|
| E1 | A query that fails while the page is open keeps the old data and says nothing; a background failure is invisible | `QueryView` handles only the first load: `web/portal/src/app/states.tsx:78-85` |
| E2 | Offline or an unreachable server is reported per query as "Couldn't load this"; there is no single notice | `web/portal/src/lib/api.ts:80`; `states.tsx:61` |
| E3 | The sign-in failure screens are bare centred text with one button | `web/portal/src/main.tsx:21-33,70-72,94` |
| E4 | "Signing you in…" and "Loading" are a spinner on an empty page | `main.tsx:52-56,86-91` |
| E5 | An error in a dialog form is shown under one field whichever field it concerns | `web/portal/src/operator/NewTenant.tsx:80`; `web/portal/src/pages/Apps.tsx:71` |
| E6 | Copying fails silently where `navigator.clipboard` is missing (plain HTTP) | `web/portal/src/operator/OnceDialog.tsx:38`; `web/portal/src/pages/AuditSinks.tsx:171` |
| E7 | The accept-invitation page's states (checking, sign in, done, cannot join) are unstyled relative to the portal | `internal/api/accept.html:25-39` |

## 4. Design direction: "Ink and Paper"

Matura is a register of who may enter which organisation and what they may do there. The design takes that
literally: a dark **ink rail** on the left that always says *where you are* (which organisation, or the whole
installation) and a bright **paper canvas** where records are read and changed. The rail is the one bold element;
everything on the canvas is quiet and exact.

Principles, in order:

1. **Place before content.** The rail carries the organisation's seal (a coloured monogram derived from its id) and
   changes colour for the installation scope, so an operator can never mistake one for the other. This replaces the
   blue strip (U5).
2. **Colour is information.** Identity colours for organisations and people; state colours for status; the accent
   only for the primary action and the current place. No decorative gradients.
3. **Three levels of depth.** Canvas, surface (cards and tables, lifted by a soft shadow instead of a border alone),
   overlay (menus, dialogs, the assistant panel).
4. **Radius follows size.** Small things are tighter than big things.
5. **Every action answers at once.** Press states within 100 ms, optimistic results, motion that shows where
   something went.
6. **Words stay plain.** The portal's existing voice (short, direct, British spelling) is kept. An action keeps one
   name from button to toast (fixes U14).

### 4.1 Tokens

The existing token names stay, because every page uses them through Tailwind classes (`bg-bg-elevated`,
`text-fg-muted`, …). R1 changes their values and adds new ones, so the whole portal changes on the day R1 lands and
pages can be refined afterwards.

Dark values are written once (V7). `theme.ts` already sets `data-theme` for an explicit choice; for "system" it
additionally sets `data-theme-system="dark"` or `"light"` on the root element from `matchMedia` (and on change), so
the stylesheet needs one dark block, `:root[data-theme="dark"], :root[data-theme-system="dark"]:not([data-theme])`,
and no media query. `applyTheme` runs before the first render (`main.tsx:17`), so there is no flash.

**Colour, light**

| Token | Value | Use |
|---|---|---|
| `--bg` (canvas) | `oklch(0.975 0.004 200)` | page background |
| `--bg-elevated` (surface) | `oklch(1 0 0)` | cards, tables, inputs, dialogs |
| `--bg-subtle` (sunken) | `oklch(0.96 0.005 200)` | table header, code, wells |
| `--bg-muted` (hover) | `oklch(0.945 0.007 200)` | hover and selected rows |
| `--fg` | `oklch(0.21 0.015 220)` | text |
| `--fg-muted` | `oklch(0.45 0.015 220)` | secondary text |
| `--fg-subtle` | `oklch(0.55 0.012 220)` | placeholders, tertiary text (raised from 0.6 for contrast, V6) |
| `--border` | `oklch(0.90 0.006 210)` | hairlines |
| `--border-strong` | `oklch(0.80 0.010 210)` | inputs, focusable outlines |
| `--accent` | `oklch(0.47 0.10 172)` | primary button, current place (a deep pine green) |
| `--accent-hover` | `oklch(0.42 0.10 172)` | |
| `--accent-fg` | `oklch(0.99 0 0)` | text on accent |
| `--accent-subtle` | `oklch(0.95 0.03 172)` | accent badges, selected chips |
| `--accent-text` (new) | `oklch(0.42 0.10 172)` | links and accent text on surfaces |
| `--danger` / `-hover` / `-subtle` | `oklch(0.53 0.19 27)` / `oklch(0.48 0.19 27)` / `oklch(0.96 0.03 27)` | |
| `--success` / `-subtle` | `oklch(0.50 0.12 150)` / `oklch(0.96 0.04 150)` | |
| `--warning` / `-subtle` | `oklch(0.50 0.11 70)` / `oklch(0.96 0.05 85)` | |
| `--seal` (new) | `oklch(0.78 0.14 80)` | the owner mark and "verified" seal (a brass yellow, used sparingly) |
| `--ring` | `oklch(0.47 0.10 172 / 0.35)` | focus ring |
| `--overlay` | `oklch(0.2 0.02 220 / 0.40)` | dialog backdrop |
| `--rail-bg` (new) | `oklch(0.22 0.025 205)` | navigation rail, in light and dark themes |
| `--rail-fg` / `--rail-fg-muted` (new) | `oklch(0.93 0.01 200)` / `oklch(0.72 0.015 200)` | |
| `--rail-hover` / `--rail-active` (new) | `oklch(0.28 0.03 205)` / `oklch(0.33 0.04 195)` | |
| `--rail-border` (new) | `oklch(0.30 0.02 205)` | |
| `--rail-bg-installation` (new) | `oklch(0.24 0.05 300)` | the rail in the operator area (a dark plum) |

**Colour, dark**

| Token | Value |
|---|---|
| `--bg` | `oklch(0.16 0.008 210)` |
| `--bg-elevated` | `oklch(0.20 0.009 210)` |
| `--bg-subtle` | `oklch(0.14 0.008 210)` |
| `--bg-muted` | `oklch(0.25 0.010 210)` |
| `--fg` / `--fg-muted` / `--fg-subtle` | `oklch(0.95 0.005 200)` / `oklch(0.74 0.010 200)` / `oklch(0.62 0.010 200)` |
| `--border` / `--border-strong` | `oklch(0.28 0.010 210)` / `oklch(0.37 0.012 210)` |
| `--accent` / `-hover` / `-fg` / `-subtle` / `-text` | `oklch(0.76 0.12 172)` / `oklch(0.82 0.11 172)` / `oklch(0.17 0.02 190)` / `oklch(0.30 0.05 172)` / `oklch(0.80 0.11 172)` |
| `--danger` / `-hover` / `-subtle` | `oklch(0.68 0.17 27)` / `oklch(0.74 0.15 27)` / `oklch(0.30 0.07 27)` |
| `--success` / `-subtle` | `oklch(0.74 0.13 150)` / `oklch(0.29 0.05 150)` |
| `--warning` / `-subtle` | `oklch(0.80 0.12 85)` / `oklch(0.31 0.05 85)` |
| `--seal` | `oklch(0.82 0.13 85)` |
| `--ring` | `oklch(0.76 0.12 172 / 0.45)` |
| `--overlay` | `oklch(0 0 0 / 0.60)` |
| `--rail-bg` / `--rail-bg-installation` | `oklch(0.13 0.012 205)` / `oklch(0.16 0.035 300)` |
| other `--rail-*` | as light, each 0.03 darker |

These values are the specification, but two are estimates until measured: R1 adds a unit test that converts every
text/background pair it lists (fg, fg-muted, fg-subtle, accent-text, danger, success, warning on canvas, surface and
sunken; accent-fg on accent; rail-fg and rail-fg-muted on both rails) to sRGB and asserts 4.5:1, and 3:1 for
borders of inputs and focus rings. A value that fails is adjusted in lightness only.

**Identity colours.** Eight hues for seals and avatars, chosen by a stable hash of the id:
`oklch(0.62 0.13 h)` with white text in light and `oklch(0.70 0.12 h)` with `--bg` text in dark, for
`h ∈ {25, 60, 110, 150, 195, 235, 280, 330}`. Implemented as eight classes (`.identity-0` … `.identity-7`) in the
stylesheet, not inline styles. The contrast test covers them.

**Elevation**

| Token | Light | Dark |
|---|---|---|
| `--shadow-1` (cards, tables) | `0 0 0 1px var(--border), 0 1px 2px oklch(0.2 0.02 220 / 0.05)` | `0 0 0 1px var(--border)` |
| `--shadow-2` (menus, popovers, toasts) | `0 0 0 1px var(--border), 0 6px 20px -6px oklch(0.2 0.02 220 / 0.18)` | `0 0 0 1px var(--border-strong), 0 8px 24px -8px oklch(0 0 0 / 0.6)` |
| `--shadow-3` (dialogs, sheets, assistant panel) | `0 0 0 1px var(--border), 0 24px 60px -16px oklch(0.2 0.02 220 / 0.30)` | `0 0 0 1px var(--border-strong), 0 24px 60px -12px oklch(0 0 0 / 0.7)` |

**Radius.** `--radius-sm: 6px` (buttons, inputs, chips, menu items), `--radius-md: 10px` (cards, tables, menus),
`--radius-lg: 14px` (dialogs, sheets), `--radius-full` (badges, avatars; seals use `--radius-sm`, so an organisation
is a rounded square and a person a circle).

**Type.** One sans family and one monospace, both self-hosted variable fonts (section 8):

- Sans: **Instrument Sans Variable** (weights 400–700). Fallback stack: `ui-sans-serif, system-ui, -apple-system,
  "Segoe UI", Roboto, sans-serif`, with an `@font-face` fallback using `size-adjust` so text does not shift when the
  font arrives. `font-display: swap`.
- Mono: **Geist Mono Variable**, for identifiers that people copy or compare: ids, address names, permission names,
  tokens, action names in the audit log, URLs. Not for labels.

| Token | Size / line height | Weight | Use |
|---|---|---|---|
| `--text-display` | 26 / 32 px, tracking −0.015em | 600 | Overview title, empty-state titles on full pages, sign-in states |
| `--text-title` | 20 / 28 px, tracking −0.01em | 600 | page `h1` |
| `--text-heading` | 16 / 24 px | 600 | section `h2`, dialog titles |
| `--text-body` | 14 / 20 px | 400 (500 for emphasis) | body, controls, table cells |
| `--text-small` | 13 / 18 px | 400 | secondary lines, table headers (500), hints |
| `--text-caption` | 12 / 16 px | 500 | badges, rail group labels, timestamps |

The root size goes from 13 px to 14 px. Nothing is smaller than 12 px. Group labels are sentence case, not capitals.
Numbers in tables and meters use `font-variant-numeric: tabular-nums`.

**Spacing and size.** 4 px grid: `4, 8, 12, 16, 24, 32, 48, 64`. Page gutter 16 px on phones, 24 px from 768 px, 32
px from 1280 px. Content width: 1120 px for lists and dashboards, 720 px for forms and settings sections. Rail: 248
px, collapsible to 56 px (icons with tooltips), the choice remembered in `localStorage` under
`matura.portal.rail`. Control height: 32 px (`sm` 28 px) with a fine pointer, 40 px (`sm` 36 px) under
`@media (pointer: coarse)` (M2). Table rows 44 px.

**Motion**

| Token | Value | Use |
|---|---|---|
| `--dur-press` | 90 ms | button press (`scale(0.98)`), hover colour |
| `--dur-enter` | 160 ms | menus, popovers, tooltips, toasts, rows appearing |
| `--dur-move` | 220 ms | dialogs, sheets, drawer, page cross-fade, list reorder |
| `--ease-out` | `cubic-bezier(0.2, 0, 0, 1)` | everything entering |
| `--ease-in` | `cubic-bezier(0.4, 0, 1, 1)` | everything leaving (at 0.7 × the duration) |

Rules: animate only `opacity` and `transform`; enter with `@starting-style`, leave with `transition-behavior:
allow-discrete` on `display`/`overlay` so dialogs and menus have an exit; page changes cross-fade the `<main>`
content with the View Transitions API (TanStack Router's `defaultViewTransition`), while the rail stays still;
under `prefers-reduced-motion: reduce` every duration is 0 except opacity changes of 80 ms. No animation loops
except the skeleton pulse and the spinner. All of it is CSS in the stylesheet, which the CSP allows. The end-to-end
helper already waits for finite animations to end before axe runs.

### 4.2 Layout

Desktop (from 1024 px):

```
┌──────────┬───────────────────────────────────────────────┬─────────────┐
│ ▣ Acme ▾ │ Acme › Members               ⌕ Search  ⌘K  ✦ │  Assistant  │
│          ├───────────────────────────────────────────────┤  (optional  │
│ Overview │ Members                        [Invite people]│   panel,    │
│ People   │ 24 people · 3 invitations waiting             │   360 px,   │
│  Members │ ┌───────────────────────────────────────────┐ │   see the   │
│  Invit…  │ │ ⌕ filter        Role ▾   Status ▾         │ │  assistant  │
│ Access   │ ├───────────────────────────────────────────┤ │  document)  │
│  App acc.│ │ ● Ana Owner    owner ▾   notes: reader  ⋯ │ │             │
│  Roles   │ │ ● Ben Admin    admin ▾   notes: editor  ⋯ │ │             │
│  Worksp. │ └───────────────────────────────────────────┘ │             │
│  Agents  │                                               │             │
│ Security │                                               │             │
│ Settings │                                               │             │
│ ──────── │                                               │             │
│ ● Ana  ▴ │                                               │             │
└──────────┴───────────────────────────────────────────────┴─────────────┘
  ink rail          paper canvas, top bar 48 px
```

- **Rail**: product mark and name, organisation switcher (seal, name, role), grouped navigation, user menu at the
  bottom. The `nav` keeps `aria-label="Main"`.
- **Top bar** (new, inside the content column, not a second `main`): breadcrumbs, the command palette button
  ("Search", `Ctrl K` / `⌘K`), the **app switcher** (a grid button "Apps" that opens the organisation's apps in a
  popover, section 7.5), the assistant toggle when the assistant is enabled, and on phones the menu button. It holds
  no `h1`.
- **Page**: `PageHeader` (title, one line of status or description, actions), optional filter bar, content.
- **Phone** (below 768 px): the rail becomes a drawer built on `<dialog>` (M1); the top bar keeps the menu button,
  the page title and the palette button; tables become stacked rows (section 6, `DataTable`); page actions collapse
  to one primary button and an overflow menu; dialogs become bottom sheets with a scrolling body.

## 5. Information architecture

### 5.1 Organisation navigation

Same eleven destinations, same link names and addresses (tests rely on both), now grouped. Group labels are plain
text inside the `nav`, not links.

| Group | Links | Seen by |
|---|---|---|
| — | Overview (the organisation's home: the app launcher first, section 7.5) | everyone |
| People | Members, Invitations | Invitations: owners, admins, operators |
| Access | App access, Roles, Workspaces, Agents | Agents: owners, admins, operators |
| Security | Single sign-on, Directory sync, Audit log | owners, admins, operators |
| — | Settings | owners, admins, operators |

"My account" leaves the navigation list and stays in the user menu, **but** the end-to-end suite asserts a
navigation link named "My account" (`e2e/tests/pages.spec.ts:60`). Keep one link named "My account" at the foot
of the rail, directly above the user menu, and remove the duplicate inside the menu (the menu keeps Theme and Sign
out). No test change needed.

### 5.2 Installation navigation (operators)

| Group | Links |
|---|---|
| — | Dashboard |
| Customers | Tenants, Users |
| Platform | Apps, Plans, Services, Sign-in (new, section 7.5) |
| — | Audit log |

The rail takes `--rail-bg-installation`, the switcher shows "Installation" with a server glyph, and the blue strip
is removed. The sentence "Installation: operator pages, across every organisation" moves to the rail as a caption
under the switcher (check `e2e` and vitest for the strip's text before removing; none was found by the test survey,
but grep `Installation: operator pages` first).

### 5.3 Wayfinding

- **Document title**: `<page> · <organisation or "Installation"> · <product>`, set by a `useDocumentTitle` hook
  called from `PageHeader`.
- **Breadcrumbs**: organisation (or Installation) › page › record, from route matches; `nav aria-label="Breadcrumb"`.
- **Command palette** (`Ctrl K` / `⌘K`, and `/` when no field has focus): go to any page of the current scope,
  switch organisation (the same list as the switcher), run page actions ("Invite people", "New workspace", "New
  agent", "Register app", "New tenant"), find a member by name (from the cached member list), and for operators
  find a tenant or user (the existing server searches, debounced). Built as a `<dialog>` holding a combobox and
  listbox, the same keyboard model as the switcher. Actions are registered by pages through a small registry
  (`useCommand({ id, label, run, when })`), so each page owns its own entries.
- **Keyboard shortcuts**: `g` then `m` (Members), `g i`, `g a`, `g r`, `g w`, `g s`, `g o` (Overview); `?` opens a
  list of shortcuts. Never active while a field has focus. Single-key shortcuts can be turned off in the user menu
  (WCAG 2.1.4).
- **Views in the address**: the Audit log view (`?view=destinations`), the Roles app (`?app=notes`), list filters
  and searches (`?q=`, `?status=`, `?role=`), and an open member (`?member=<id>`) become validated search
  parameters, as `?invite=true` already is.
- **Skip link** "Skip to content" as the first focusable element, visible on focus.

## 6. Shared components

All in `web/portal/src/ui/` (owned by R2). Existing exports keep their names and props; additions are optional
props or new files, so pages keep compiling while they are migrated. Each new component gets a vitest file.

| Component | What it is | Replaces / fixes |
|---|---|---|
| `Button` | adds `variant="danger-ghost"` (red text, used for row-level destructive actions), press animation, coarse-pointer height, `loading` keeps width | V8, M2 |
| `IconButton` | square button that requires `label` (becomes `aria-label` and tooltip) | A5 |
| `Dialog` | adds `aria-labelledby`/`aria-describedby`, a scrolling body with sticky header and footer, `size="sm|md|lg"` (replaces the copied width class), `variant="sheet"` (right-hand panel on desktop, bottom sheet on phones), exit animation. Still native `<dialog>`, same backdrop and focus behaviour | A1, M5, U7 |
| `FormDialog` | `Dialog` + submit/cancel footer + one `InlineAlert` for a server error that belongs to no field, + mapping of problem fields to `Field` errors | E5; the repeated pattern in `TenantPlan.tsx:38-75`, `Plans.tsx:44-72`, `Services.tsx:66-123` |
| `ConfirmDialog` | adds `confirmText` (type-to-confirm), consequence list, `variant="danger"` | `TenantActions.tsx:149-151`, `UserDetail.tsx:112-114`, `Settings.tsx` delete |
| `Field`, `Input`, `Select`, `Textarea`, `Checkbox`, `Switch`, `RadioCards` | `Field` wires `aria-describedby` and `aria-invalid`, announces errors (`role="alert"`); new `Checkbox`, `Switch` and `RadioCards` (for the support-access policy and plan choices) | A2; unstyled checkboxes at `Services.tsx:115` |
| `Combobox` | searchable single choice with the switcher's keyboard model; options can show a second line and an avatar | the member `<select>` (U11), app and role pickers |
| `Menu` | arrow keys, Home/End, type-ahead, focus into the menu and back to the trigger, positioned with `@floating-ui/dom`, exit animation. Keeps `role="menu"`/`menuitem` | A3 |
| `Popover`, `Tooltip` | positioned with `@floating-ui/dom`; `Tooltip` opens on focus and hover and is linked with `aria-describedby` | A6 |
| `Tabs` | roving focus, arrow keys, `tabpanel`; optionally bound to a search parameter | A8, U8, U9 |
| `Toast` | pause on hover and focus, errors stay until dismissed, optional action button ("Undo", "View"), stacking animation, one live region as today (tests query `status` and `alert` unscoped, so no extra live regions) | A4 |
| `Badge`, `StatusBadge` | `StatusBadge` maps a known status to tone, icon and label in one place, so status is never colour alone | A9, V5; the six ad-hoc maps (`status.tsx:9`, `user.tsx:13`, `Services.tsx:172`, `AppWebhooks.tsx:12`, `Invitations.tsx:15`, `bindings.ts`) |
| `Avatar`, `Seal` | identity-coloured person circle and organisation square | V5 |
| `Card`, `Section` | `Section` = `h2`, optional description, optional action, body; keeps `aria-label` as today | the repeated header rows (`AppSecrets.tsx:45-50`, `AppWebhooks.tsx:147-152`, `TenantUsage.tsx:20-21`) |
| `DescriptionList` | key/value record with optional copy button per value | `TenantDetail.tsx:31-40`, `operator/Apps.tsx:102-111`, `UserDetail.tsx:150-158`, `Overview.tsx:81-93` |
| `CopyField`, `SecretField`, `OnceDialog` (moved from `operator/`) | read-only value with a copy button that falls back to selecting the text and saying so when the clipboard is unavailable; `SecretField` is hidden until revealed; `OnceDialog` is the one "shown once" dialog | U18, E6 |
| `Table` (kept) and `DataTable` (new) | `DataTable` takes column definitions with a `priority`; below 640 px it renders each row as a stacked card of label/value pairs instead of hiding columns; supports sticky header, row actions (first action inline, the rest in a "More" menu named with the row), sorting where the data is local, and a skeleton with the same columns. It still renders a real `<table>` with `tbody tr` on desktop | M4, P12, A5 |
| `FilterBar` | search field with icon, selects, date range, a "Clear" button; values bound to search parameters, debounced | `Tenants.tsx:38-51`, `Users.tsx:27-30`, `AuditLog.tsx:62-76` |
| `InfiniteList` | loading, error, empty, "Load more", "couldn't load more", and keeping previous data while a filter changes | `Tenants.tsx:52-97`, `Users.tsx:31-72`, `operator/Apps.tsx:127-166`, `AuditLog.tsx` |
| `Skeleton` variants | `TableSkeleton(columns, rows)`, `CardSkeleton`, `FormSkeleton`, `HeaderSkeleton`. All keep the `animate-pulse` class and their container keeps `aria-busy="true"`, which the end-to-end `loaded()` helper waits on | P11, P12 |
| `EmptyState` | title, one sentence, one primary action, optional link to the guide; a small line illustration per kind (people, key, list, plug) as inline SVG components using `currentColor` | V9 |
| `InlineAlert`, `Banner` | `InlineAlert` (info, warning, danger) inside pages and dialogs; `Banner` across the top of the content for the support request, support access, pending deletion, offline and "new version available" | E1, E2; `SupportBanner.tsx`, `SupportNote.tsx` |
| `Meter` | labelled usage bar (used / limit, "no limit", "at the limit") as an SVG | `UsageTable.tsx` |
| `PageHeader` (moves to `ui/`) | title, status line, actions with overflow on phones, sets the document title, renders a skeleton title while its record loads | P11, M3, U3 |
| `Breadcrumbs`, `Kbd`, `CommandPalette`, `Drawer` | as in section 5.3; `Drawer` is the phone navigation on `<dialog>` | M1, U3, U4 |
| `Details` | a disclosure row for the audit event: key facts as a `DescriptionList`, the raw JSON behind "Show JSON" in a `pre` (the tests look for `pre`) | U12 |

Shared hooks in `web/portal/src/app/` (owned by R3): `useOptimistic` helper for lists
(`optimisticList(qc, key, { add | update | remove })` returning the rollback), `useDocumentTitle`, `useCommand`,
`useShortcut`, `useCopy`.

## 7. Per-screen changes

Unless a row says otherwise, headings, accessible names, button texts, toast texts and addresses stay exactly as
they are (section 9 lists every constraint).

### 7.1 Start-up, sign-in and account states

| Screen | Change |
|---|---|
| Loading and "Signing you in…" (`main.tsx`) | Render the shell's outline (rail and empty canvas) with the product mark and the text, not a spinner on a blank page (P5, E4) |
| "Sign-in is not configured", "Couldn't start the portal", rejected sign-in | One `StartupProblem` layout: mark, display title, the explanation, the primary action ("Try again" or "Sign out"), and a link to the troubleshooting guide section. Texts unchanged |
| Development sign-in (`DevSignIn.tsx`) | Same card in the new style; the "development mode" marker stays |
| Second factor needed, Not a member, Pending deletion, Not found, need-admin, forbidden | Full-page `EmptyState` with illustration and the same texts and buttons; `h1` unchanged |
| Accept invitation, agent consent (`internal/api/accept.html`, `consent.html`) | Restyle with the same token values (copied into their inline `<style>`, which their own CSP allows: `invitations.go:278`, `consents.go:192`), the product mark, the display type size, and system fonts (their CSP has no `font-src`). Ids, texts and script stay: `accept-page.test.ts` slices the file between `<main>` and `<script` |
| Keycloak sign-in | Today Keycloak's default theme. With Google and GitHub buttons and sign-up arriving it joins the family of served pages (section 7.5) and is built in R10 |
| Organisation chooser in Keycloak (`matura-select-organisation.ftl`) | Token values only, in R7; its selectors (`#matura-organisations li`, `button[name=tenant]`) stay |

### 7.2 Customer portal

| Screen | Change |
|---|---|
| Organisations (`pages/Organisations.tsx`) | Rows with seals and role; "Last used" first; search above seven as today. Same list semantics and focus rule |
| Overview (`pages/Overview.tsx`) | Header: seal, name (display size), address name with copy, status, plan, "you: role". Below, **Needs attention** (only when something does: pending support request, invitations expiring within two days, a limit reached, a failing audit destination, an unverified domain, single sign-on not required though connected), each a link to where it is fixed. Then the four counts as links (kept), **Plan and usage** meters (from `entitlements`, for those who may read it), and for admins **Recent activity** (the last five audit events, linking to the log). The facts list becomes a `DescriptionList`. The header no longer waits for the record (P11). "Rename" stays |
| Members (`pages/Members.tsx`) | `DataTable` with filter bar (search, role, status) in the address; identity avatars; the role select stays a native `select` (tests address it as a `combobox` with `option`s); "Manage" opens the member as a **sheet** (same dialog heading "Manage <name>", same regions and buttons) at `?member=<id>`; "Remove"/"Leave" become `danger-ghost`. "Invite people" opens the invite dialog on this page (the dialog component is shared with Invitations; the Invitations address with `?invite=true` keeps working). The join-policy paragraph becomes an info popover next to "Invite people" **only if** the tests that assert its sentences (`/they join when they accept/`, the link "domain this organisation has verified") are satisfied by visible text; otherwise keep it as a one-line `InlineAlert` that can be collapsed. Default: keep visible, restyled, collapsible, remembered. Virtualise rows above 200 (section 8) |
| Invitations (`pages/Invitations.tsx`) | `DataTable`; state filter chips (pending, accepted, expired, revoked) with counts; expiry shown as relative time with the date in a tooltip; app roles in the dialog as a compact list. Optimistic revoke (already updates the cache) and optimistic resend state |
| App access (`pages/Apps.tsx`) | One row per app (enabled first) that expands to its grants and services; an enabled app with few grants starts open, others closed, state in the address (`?open=notes`). `Combobox` for the member in "Grant a role". Optimistic enable and disable. **Test constraint**: `e2e/tests/operator-apps.spec.ts:105` selects the card with `main div.rounded-md`; R4 changes that locator to a region named by the app (add `aria-label="<App name>"` to the card `section`) in the same change |
| Roles (`pages/Roles.tsx`) | `Tabs` bound to `?app=`; each role a card with permissions grouped by prefix, descriptions in tooltips and visible on focus; a filter field for permissions when there are more than twenty |
| Workspaces (`pages/Workspaces.tsx`) | `DataTable`; optimistic create and rename; empty state explains what a workspace is for, with the action |
| Agents (`pages/Agents.tsx`) | `DataTable` with kind, status, expiry, last used; credentials through the shared `OnceDialog` (labels "Client ID", "Client secret", text "Token endpoint: …" unchanged); optimistic deactivate and reactivate |
| Single sign-on (`pages/Sso.tsx`) | Two sections on a 720 px column: **Verified domains** as rows with the TXT record in a `CopyField` and a "Check now" result inline; **Identity provider** as a status card and a three-step guide (domain verified → provider connected → require single sign-on) showing which step is next. `e2e/tests/sso.spec.ts:37` selects the domain error by `main .text-danger`: keep that class on the error text or change the locator to `role="alert"` in R5 |
| Directory sync (`pages/Scim.tsx`) | Base URL in a `CopyField` (must stay the first `code` in `main`); tokens and mappings as two `Section`s with `DataTable`s; `Combobox` for app and role |
| Audit log (`pages/Audit.tsx`, `app/AuditLog.tsx`, `pages/AuditSinks.tsx`) | `Tabs` "Events" / "Streaming destinations" at `?view=`; `FilterBar` in the address; rows keep the toggle button named with the action (its `title`, `aria-expanded`, `aria-controls` unchanged) and open a `Details` with the facts and the JSON in a `pre`; the previous page stays while a filter loads (P6); the list is virtualised after 200 loaded events. Destinations poll every 5 s only while one is failing or back-filling, otherwise every 30 s (P10) |
| Settings (`pages/Settings.tsx`, `pages/Security.tsx`) | One page, same regions, in a two-column layout from 1024 px: a sticky list "On this page" (Support access, Security policy, Single sign-on only, Plan and usage, Delete organisation) and the 720 px column. Support policy as `RadioCards` **only if** the control keeps the label "Who may open this organisation" and the values the tests set (`off`, `approval`); the safe default is to keep the native `select` and restyle. Plan and usage as `Meter`s above the existing table (the rows `/^Members/` stay). Delete in a danger-bordered section |
| My account (`pages/Account.tsx`) | Identity avatar, name, email with "verified" (exact text kept), the link "Edit profile and security"; organisations as rows with seals and role; adds **Appearance** (theme, shortcuts on/off, rail collapsed) which today lives only in the user menu |
| Support banner and operator note (`app/SupportBanner.tsx`, `SupportNote.tsx`) | `Banner` component; roles (`region` "Support access request", `note`) and texts unchanged; optimistic approve and deny |

### 7.3 Operator area

| Screen | Change |
|---|---|
| Dashboard (`operator/Dashboard.tsx`) | Counts become links to filtered lists (Tenants by status, Users); **Needs attention** (tenants pending deletion with purge dates in the next seven days, suspended tenants, owner invitations not accepted, service instances failing their test) built from existing endpoints where they exist and omitted where they do not; the Apps table stays (its row `/agentcanvas/` is tested) with links. The duplicate "Apps" heading becomes one |
| Tenants (`operator/Tenants.tsx`) | `FilterBar` in the address, `InfiniteList`, `DataTable` (still `main tbody tr`, 50 per page), seals, distinct status badges |
| New tenant (`operator/NewTenant.tsx`) | `FormDialog` size `lg`; slug validated as typed against the stated rule; server errors mapped to their field |
| Tenant (`operator/TenantDetail.tsx` and sections) | Header with seal, name, address name, status and the actions (Suspend/Resume primary, Rename and Delete in a "More" menu **only if** the tests' direct `getByRole("button", { name: "Delete" })` still finds them: keep them as visible buttons from 768 px and collapse only on phones). Two columns from 1280 px: the record (`DescriptionList`) and owner invitation on the left rail, sections on the right in this order: Support access, Usage and limits, Data placements, IP allow-list. Every section fetches by the id in the address at once (P9), under its own skeleton. All regions stay on the page (tests expect them without navigation) |
| Users, User (`operator/Users.tsx`, `UserDetail.tsx`) | As Tenants; adds a "Last changed" column from data already returned; actions as on Tenant |
| Apps, App (`operator/Apps.tsx`, `AppManifest.tsx`, `AppSecrets.tsx`, `AppWebhooks.tsx`) | The app page fetches one app, not the list, if `GET /v1/apps/{slug}` exists in `api/openapi.yaml` (check; otherwise keep using the cached list and do not block the sections on it). Manifest dialog: a file picker and drop target next to the text area (the label "Manifest" stays on the text area), JSON errors with line numbers, the diff as a `DataTable`. Role cards: `e2e/tests/operator-apps.spec.ts:17` uses `main div.p-4`; R6 gives each role card `role="group"` with the role's name and changes the locator. Webhooks stay `group`s named by URL; they poll every 5 s only while a delivery is failing |
| Plans (`operator/Plans.tsx`) | `DataTable`; limits form in a responsive grid (M6) |
| Services (`operator/Services.tsx`) | `DataTable` with row actions (Test inline, Drain/Activate and Remove in "More" on phones only); test result as an inline status under the name (the `status` role and text "Usable: postgresql" stay); the register form in two groups (Connection, Credentials) |
| Audit log (`operator/Audit.tsx`) | Same component as the organisation's |

### 7.4 Wording changes (deliberate, each needs its test updated)

| Where | Now | Becomes | Tests touching it |
|---|---|---|---|
| Webhook toast (`AppWebhooks.tsx:32`) | "Delivery paused" after "Disable" | "Webhook disabled" / "Webhook enabled" | check `operator-apps` tests |
| Withdrawing a support request (`support.ts:83`) | "Support access ended" | "Request withdrawn" | `support.test.tsx`, `e2e/tests/support.spec.ts` |
| Generic failures (`ManageMember.tsx:83`, `UserDetail.tsx:46`, `AppWebhooks.tsx:29`) | "Couldn't do that" | named per action: "Couldn't deactivate <name>", "Couldn't sign <name> out", … | `members.test.tsx`, `operator-users.test.tsx` |

Everything else keeps its wording.

### 7.5 Screens for the access features

Behaviour, endpoints, fields and Keycloak configuration come from
[2026-11-29-access-features.md](2026-11-29-access-features.md). This section says where each screen lives, what it
looks like and which states it must design for. Field and endpoint names below are placeholders for whatever that
document defines.

**Navigation changes, in one place**

| Feature | Where it appears |
|---|---|
| App launcher | the top of **Overview** (the organisation's home, `/t/$tid`); the **Apps** popover in the top bar on every page; "Open <app>" entries in the command palette |
| Self sign-up | organisation **Settings**, a new section "Self sign-up"; a one-line state in the "How people join" card on Members and Invitations; the public **sign-up page**; the operator's **Sign-in** page for the installation's default and whether organisations may turn it on |
| Google and GitHub sign-in | buttons on the **sign-in page**, the **sign-up page** and the **accept-invitation page**; configured on the operator's **Sign-in** page; "Connected accounts" on **My account**; an organisation's allowed methods in Settings › "Sign-in methods" if the access-features plan gives organisations that choice |
| Turning the second factor off | organisation **Settings › Security policy** (today a checkbox "Require a second factor", `web/portal/src/pages/Security.tsx:64-65`); the operator's **Sign-in** page for the installation and for operators themselves; **My account › Security** for a person's own second factor |

**The launcher is the home screen.** After sign-in a person lands on `/t/$tid`, as today (`pages/Home.tsx:25`). That
page keeps its address, its navigation link "Overview" and its `h1` (the organisation's name), all of which tests
rely on, and gains the launcher as its first section:

```
Acme                                              [Rename]
acme · active · Team · you: member

Your apps
┌────────────────┐ ┌────────────────┐ ┌────────────────┐
│ ▣ Notes        │ │ ▣ AgentCanvas  │ │ ▣ Reports      │
│ Shared notes   │ │ Build agents   │ │ Being set up   │
│ editor         │ │ builder        │ │                │
│ [Open]         │ │ [Open]         │ │                │
└────────────────┘ └────────────────┘ └────────────────┘

Needs attention · counts · plan and usage · recent activity   (admins)
```

- Section `aria-label="Your apps"`, heading "Your apps". One card per app the organisation has enabled and the
  person may open. A card is a link (the whole card, named "Open <App name>") to the app's launch address, opened in
  the same tab; it shows the app's mark, name, one-line description and the person's role in it.
- The app's mark: the CSP allows images only from maturad itself and `data:` (`img-src 'self' data:`), so an icon
  hosted by the app cannot be shown. Either the access-features plan serves icons from maturad, or the card shows an
  identity-coloured monogram tile (the `Seal` component). Design for the monogram; use the icon when one is served.
- States to design: loading (card skeletons of the final size); no apps enabled (members: "No apps yet. Ask an
  owner or admin to turn one on."; admins: the same with the action "Turn on an app", linking to App access); an app
  being provisioned ("Being set up", no link); an app the person has no role in (shown only if the access-features
  plan says so, as "No access", with "Ask an admin"); an app with no launch address (admins see "No address set"
  with a link to the operator's app page if they are operators; members do not see the card); the organisation
  suspended or pending deletion (the existing full-page states win).
- For a member who administers nothing, the launcher is most of the page: below it only the member count and their
  own role. For owners and admins the launcher is followed by the sections listed for Overview in 7.2.
- **Apps popover** in the top bar: the same list as rows (mark, name, role), keyboard model of `Menu`, so a person
  can open another app from any page. Hidden when the organisation has no apps.
- Launching is a plain link: nothing optimistic, no new tab unless the person asks for one.

The alternative, a separate page `/t/$tid/launch` with its own navigation link "Home" above Overview, costs test and
documentation changes (the landing address, the first navigation link, the chooser's links) and splits "home" in
two for admins. Owner decision D10.

**Self sign-up**

- *Settings › Self sign-up* (owners; admins read it): a `Switch` "Let people join by signing up", off by default;
  when on, the default organisation role and app roles new people get, optional allowed email domains, the public
  sign-up link in a `CopyField`, and a count of people who joined this way with a link to Members filtered to them.
  A warning `InlineAlert` states plainly that anyone with the link who meets the rules becomes a member, that this
  is meant for demos and trials, and what limits still apply (the plan's member limit, the second-factor rule).
  Turning it on asks for confirmation; turning it off is immediate and says that the link stops working.
- *Members and Invitations*: the join-policy paragraph (finding V11) becomes a compact "How people join" card with
  three lines: invitations (always), verified domains (state and link), self sign-up (on or off, link to Settings).
  Its existing sentences stay in the card because tests assert them.
- *The public sign-up page*: one of the family of served pages below. States: the form (organisation seal and
  name, "Create your account to join <organisation>", email and password or the Google and GitHub buttons, the
  rules that apply such as "Only addresses at acme.example"); sign-up closed or no such organisation (one identical
  message for both, so the page does not reveal which organisations exist); address not allowed; organisation full
  (plan limit); already a member ("Sign in instead"); success ("You're in", with "Open <organisation>", landing on
  the launcher); check-your-email if verification is required.
- *Operator › Sign-in*: whether organisations may enable self sign-up at all, shown next to the existing
  installation setting for who may create organisations (`MATURA_TENANT_SIGNUP`), which is read-only there if it
  stays an environment setting.

**Google and GitHub sign-in**

- *Sign-in page* (and sign-up, accept-invitation): provider buttons above the email form, each a full-width
  secondary button with the provider's mark and "Continue with Google" / "Continue with GitHub", then a divider
  "or", then the form. The provider marks are inline SVG shipped with the page; follow each provider's published
  button guidelines for the mark and wording. A provider that is not configured is not rendered. States: provider
  error or cancelled ("Google sign-in was cancelled. Try again or use your email."), the provider's email does not
  match the invitation, the account exists with another method (offer to link, if the access-features plan allows).
- *Operator › Sign-in*, section "Sign-in methods": one row per method (Email and password, Passkeys if present,
  Google, GitHub) with a status badge and "Set up" / "Edit" / "Turn off". Setting up Google or GitHub is a
  `FormDialog` with the client id, the client secret (a `SecretField`, written once, never shown again), and the
  redirect address to register at the provider in a `CopyField`; a "Test" action if the backend offers one.
- *Organisation Settings › Sign-in methods* (only if organisations get a say): checkboxes for the methods the
  operator enabled, with the note that single sign-on only (the existing section) overrides them.
- *My account › Connected accounts*: rows for Google and GitHub with "Connect" / "Disconnect"; if linking is done at
  the identity provider, this is the existing link "Edit profile and security" with one explanatory line.

**Turning the second factor off**

- *Settings › Security policy*: the checkbox becomes a three-way `RadioCards` only if the access-features plan
  defines three states (required, optional, off); with two states it stays the existing checkbox, whose label tests
  do not depend on beyond the form. Choosing a weaker setting shows a warning `InlineAlert` in the form ("People
  will sign in with a password alone") and saving asks for confirmation that names the consequence. If the
  installation forbids turning it off, the control is disabled with the reason beside it, not hidden.
- *Operator › Sign-in*, section "Second factor": the installation's rule for organisations (may an organisation
  turn it off) and for operators (today `MATURA_OPERATOR_SECOND_FACTOR`, shown read-only if it stays an environment
  setting). Weakening the operators' own rule is styled as a danger action with a typed confirmation.
- *My account › Security*: the person's second factor (set up, not set up, required by which organisation) with the
  action the access-features plan allows (manage at the identity provider, or remove when no organisation requires
  it).
- The existing "Second factor needed" page for operators (`app/SecondFactor.tsx`) is unchanged.

**The family of served pages.** Sign-in, sign-up, accept invitation, agent consent, the organisation chooser and
the "You're in" result are the first and often only screens a new person sees, and today they have three unrelated
looks (finding V10). They become one family: the canvas colour, a centred surface card of 420 px (full width on
phones) with `--radius-lg` and `--shadow-3`, the product mark above, the organisation's seal and name when the page
is about one organisation, the display type size for the title, provider buttons, the form, and one line of help
below the card. Light and dark follow the system. They are built in two places, the Keycloak theme (sign-in,
sign-up if Keycloak renders it, chooser) and maturad's templates (accept, consent, sign-up if maturad renders it),
from the same token values. Which system renders the sign-up page is the access-features plan's decision; the look
is the same either way.

## 8. Performance plan and budget

### 8.1 Budget (enforced by `scripts/portal-size.mjs`, run from `make portal-dist-check`)

| Measure | Now | Budget |
|---|---|---|
| Entry script, gzip | 147.4 kB | ≤ 135 kB |
| Largest route chunk, gzip | 18.9 kB (operator) | ≤ 30 kB |
| Stylesheet, gzip | 6.1 kB | ≤ 12 kB |
| Fonts (woff2, all files) | 0 | ≤ 110 kB, of which ≤ 55 kB preloaded |
| Bytes on the wire for a cold customer load (script, style, preloaded font) | 520.9 kB | ≤ 215 kB |
| Requests before the first page's data is requested (after returning from sign-in) | script → `config.json` → discovery → token → `/v1/me` → `/v1/me/tenants` → page | script → token → (`/v1/me`, `/v1/me/tenants`, page data together) |

Interaction targets, measured by a Playwright spec against the end-to-end stack on the CI runner (R0 records today's
values first; the targets are then confirmed or adjusted once, in writing, before R3 starts):

| Measure | Target |
|---|---|
| Navigation between two visited pages (click to content painted) | ≤ 100 ms, no skeleton |
| Navigation to a page not yet visited, after 150 ms of hover or focus on its link | no skeleton |
| Filter or search change | previous rows stay until the new ones arrive; no layout shift |
| Optimistic mutations (list in 8.3) | the row changes in the same frame as the click |
| Layout shift per page load (CLS) | ≤ 0.05 |
| Long tasks during navigation | none over 50 ms |

### 8.2 Loading

1. **Compress in maturad** (R7): at start-up `portal.New` gzips every embedded file over 1 kB once (standard
   library, best compression) and serves it when `Accept-Encoding` allows, with `Vary: Accept-Encoding` and a
   correct `Content-Length`. No new dependency, no change to the committed build. (Brotli would save roughly a
   further 15 % and needs either a dependency or pre-built `.br` files in `dist`; not proposed.)
2. **Split routes** (R3): `lazyRouteComponent` for every customer page except Overview and Organisations; the shell,
   the kit and the query client stay in the entry. With the pages (83 kB raw) out of the entry and the kit growing,
   the entry lands near 125–130 kB gzip.
3. **Loaders that prefetch** (R3): the router gets a context (`queryClient`, `ep`); each route's `loader` calls
   `queryClient.prefetchQuery` (not `ensureQueryData`: navigation must never wait) for the queries its page uses,
   through query-option factories exported next to each page (`membersQuery(ep, tid)`), so page and loader cannot
   disagree. `defaultPreload: "intent"` with `defaultPreloadDelay: 80` then fetches code and data on hover and focus.
4. **Start-up** (R3 and R7):
   - maturad writes the configuration into `index.html` as `<meta name="matura-portal-config" content="…">` (HTML
     escaped JSON; a meta element is not script, so the CSP and `portal_test.go` hold). The portal reads it and
     falls back to `config.json`, which stays for the development server and for tests.
   - Cache the OpenID discovery document in `sessionStorage` (it holds no token; the storage test looks for `eyJ`).
   - Start `/v1/me` and `/v1/me/tenants` together as soon as a token exists, before React renders. `queries.ts:43`
     gates the second on the first; `git blame` that line and keep the gate only if it guards something real (a
     likely reason is avoiding two 401 redirects, which `Auth.reauthenticate` already makes safe).
   - `<link rel="preload" as="font" type="font/woff2" crossorigin>` for the sans font in `index.html`.
5. **Query defaults** (R3): `staleTime` 30 s (lists) and 5 min (apps, roles, plans, as some already are), `gcTime`
   10 min, `placeholderData: keepPreviousData` on every filtered or paged query, and `refetchOnWindowFocus` kept.
6. **Narrow invalidation** (R6): replace `operatorKeys.all` with the keys an action actually changes
   (`operatorKeys.tenant(id)`, the tenants list, stats).
7. **Polling** (R5, R6): as in 7.2 and 7.3.
8. **Long lists** (R4, R5): `@tanstack/react-virtual` for the member table and the audit list above 200 rows,
   loaded with those pages only.

### 8.3 Optimistic mutations

Use the shared helper; roll back and toast on error; never optimistic for anything that returns a secret, deletes
irreversibly, or changes the caller's own access.

| Area | Optimistic |
|---|---|
| Members | role (already), deactivate, reactivate |
| Invitations | revoke, resend (sent count and state) |
| App access | enable, disable, grant (row appears pending), revoke (already) |
| Workspaces | create (pending row), rename |
| Agents | deactivate, reactivate |
| Audit destinations, webhooks | pause, resume, enable, disable |
| Directory sync | remove mapping, revoke token |
| Support | approve, deny, end, withdraw |
| Operator | suspend, resume, drain, activate, plan change (the plan label) |

Not optimistic: sign out everywhere, reset second factors, delete organisation or user or tenant, anything creating
a secret, security policy, single sign-on changes, manifest apply.

### 8.4 Allowed new dependencies

All pinned exactly, all bundled or copied into the build (nothing loaded from another origin).

| Package | Licence | Why | Cost |
|---|---|---|---|
| `@floating-ui/dom` | MIT | positions menus, popovers, tooltips, comboboxes through the CSS object model (CSP-safe) | about 8 kB gzip in the entry |
| `@tanstack/react-virtual` | MIT | virtual rows for long tables | about 5 kB gzip, in the two route chunks that use it |
| `@fontsource-variable/instrument-sans` (dev) | font: SIL OFL 1.1 | the sans font file, copied into `src/assets/fonts` at a pinned version, Latin and Latin Extended subsets only | 2 woff2 files |
| `@fontsource-variable/geist-mono` (dev) | font: SIL OFL 1.1 | the mono font, Latin subset | 1 woff2 file |

Fonts are declared with `@font-face` in `styles.css` pointing at the files under `src/assets/fonts` (Vite emits them
hashed under `assets/`, so they are served `immutable`); the fontsource CSS is not imported. Each font's licence
text is committed next to it and `NOTICE` gains a "Fonts" paragraph. Builders must confirm at install time that the
package versions exist, that the files carry the OFL, and the variable axes; if Instrument Sans is unavailable or
unsuitable, the fallback is Inter Variable (already named by `docs/plan/18`), same process.

Not allowed without a new decision: a component framework (Base UI, Radix, React Aria), an animation library, a
table library, a charting library, a CSS-in-JS runtime, an icon set other than `lucide-react`, a date library.
`docs/plan/18` chose Base UI and TanStack Table; this plan departs from that (owner decision D2) because the
existing kit already passes the tests that pin native `<dialog>` behaviour and the switcher's keyboard model, and
the kit's whole cost is 9 kB.

## 9. What the existing tests fix in place

From `web/portal/src/**/*.test.tsx`, `web/portal/src/test/harness.tsx`, `e2e/tests/*.spec.ts` and
`e2e/support/portal.ts`.

**Free to change:** layout, colour, spacing, type, class names (except those listed), component internals, element
order within a region where tests do not use `.first()`/`.at(-1)`.

**Fixed unless a work package says it updates the test:**

- One `h1` per page with its exact text, inside one `<main>` (`e2e/support/portal.ts:127-131`).
- `loaded()` waits for no `[aria-busy="true"]`, `.animate-pulse` or `.animate-spin` inside `main`: every loading
  state must use one of the three, and nothing that stays on screen may.
- `nav` named "Main"; the twelve link names; `aria-current="page"` on the active link; every address in
  `router.tsx` (`/portal/t/<id>/…`, `/portal/t/<address name>/…` rewritten to the id, `/portal/operator/…`,
  `/portal/account`, `/portal/organisations`, `?invite=true`).
- The switcher: trigger button containing the organisation name or "Choose organisation"; popup `dialog` named
  "Switch organisation"; `combobox` "Search organisations" above seven organisations, else a focused `listbox`
  "Organisations"; `aria-activedescendant`, `aria-selected`, `aria-current`; wrap-around arrows, Home, End, Enter,
  Escape returning focus to the trigger; option text exactly name then role (`"Acmeowner"` as text content), then
  status; "Installation" first for operators; "All organisations"; "Create organisation"; the `status` texts.
- The user menu: a button named with the email that opens a `menuitem` "Sign out".
- Dialogs: native `<dialog>`; a click on the dialog element itself is a backdrop click; the end-to-end helper clicks
  at (5, 5), so no dialog or sheet may cover the top-left corner; secret, token and link dialogs do not close on a
  backdrop click; a drag from inside to outside does not close; an `autoFocus` field gets focus; a destructive
  confirm button does not; Escape closes; the confirm button is the last button in the dialog's DOM.
- Toasts: `role="alert"` for errors and `role="status"` otherwise, inside one polite live region; their texts. No
  other element with `role="status"` or `role="alert"` may be present on pages whose tests query those roles
  unscoped (`organisations.test.tsx:88`, `sso.test.tsx`, `operator-second-factor.test.tsx`): new components that
  need a live region (palette results count, banner) must mount it only while they are open, and `Banner` uses
  `role="region"` or `note`, as today.
- Tables: rows found by `getByRole("row", { name: /^Members 1 5/ })` and similar, and by concatenated text
  (`"provisionedshared, managed by the platformsvc_…_shared"`): cell order and cell text in the tested tables (usage,
  services, bindings, tenants) must not change, and no extra text may be inserted at the start of a row. Stacked
  phone rows must keep `role="row"` semantics or the tests stay desktop-only (they are).
- Structural selectors: `main div.p-4` (role card), `main div.rounded-md` (app card), `main .text-danger` (domain
  error), `main tbody tr`, `main code` (first is the SCIM URL), `main pre` (audit details). The first three are
  replaced by role-based locators in R6, R4 and R5; the others are kept true.
- Storage keys `matura.portal.tenant`, `matura.portal.session`, `matura.portal.theme`, `matura.portal.oidc`,
  `matura.portal.dev`; no token in storage.
- Every accessible name, label, button text and message the tests query. Each builder generates the list for
  their pages before starting:
  `grep -rhoE "(getBy|findBy|queryBy|getAllBy)(Role|Text|LabelText|DisplayValue)\([^)]*\)" web/portal/src e2e/tests e2e/support | sort -u`,
  and treats every string in it as fixed.
- Any console error, page error or unexpected response of 400 or above fails an end-to-end test.
- `internal/api/portal_test.go`: the CSP parts, no `unsafe-`, no `<script>` or `<style` in `index.html`.
- `scripts/spdx.py --check`: every new `.ts`, `.tsx` and `.css` file starts with the SPDX line.

## 10. Work packages

Rules for every package:

- A package edits only the files it owns. A change needed elsewhere is requested from that owner.
- **`internal/portal/dist` is committed and every build rewrites it.** Builders do not commit `dist` on their
  branches. The integrator merges source, runs `make portal`, and commits `dist` once per integration. CI's
  `portal-dist-check` is expected to fail on builder branches and pass on the integration branch.
- `web/portal/src/styles.css` belongs to R1; `web/portal/src/ui/**` to R2. Pages may not add tokens or kit
  components; they ask.
- Each package ends with `make portal-test` green, and after integration `make e2e` green.
- No wording, role or address changes beyond section 7.4 and the three locator changes in section 9.

| Id | Package | Owns | Depends on |
|---|---|---|---|
| R0 | Baseline and guardrails | `scripts/portal-size.mjs` (new), `Makefile` (portal targets), `e2e/playwright.config.ts`, `e2e/support/portal.ts`, `e2e/tests/a11y.spec.ts` (new), `e2e/tests/perf.spec.ts` (new), `.github/workflows/ci.yml` (portal and e2e jobs) | — |
| R1 | Tokens, type, fonts | `web/portal/src/styles.css`, `web/portal/src/assets/fonts/**` (new), `web/portal/index.html`, `web/portal/package.json` and lock file (also edited by R2 for its two packages: R1 goes first, R2 rebases), `web/portal/src/ui/tokens.test.ts` (new), `NOTICE` | R0 |
| R2 | UI kit | `web/portal/src/ui/**` and its tests; moves `PageHeader`, `Card`, `Avatar` out of `app/states.tsx` (re-exported there so pages keep compiling) | R1 (token names are in section 4.1, so R2 can start at once) |
| R3 | Shell, navigation, routing, start-up | `web/portal/src/app/Shell.tsx`, `OrganisationSwitcher.tsx`, `OperatorLayout.tsx`, `router.tsx`, `queries.ts`, `theme.ts`, `context.ts`, `states.tsx`, new `app/TopBar.tsx`, `app/Rail.tsx`, `app/nav.ts`, `app/CommandPalette.tsx`, `app/commands.ts`, `app/shortcuts.ts`, `app/optimistic.ts`, `app/title.ts`; `web/portal/src/main.tsx`; `web/portal/src/lib/auth.ts`, `lib/retry.ts`; `web/portal/src/test/harness.tsx` | R2 |
| R4 | People and access pages | `web/portal/src/pages/{Home,Organisations,Overview,Members,ManageMember,Invitations,Apps,Roles,Workspaces,Agents,Account,NotFound,DevSignIn}.tsx`, `app/{CreateTenant,JoinPolicy,NotMember,PendingDeletion,SecondFactor}.tsx`, their tests, and the one locator in `e2e/tests/operator-apps.spec.ts:105` | R2, R3 |
| R5 | Security and settings pages | `web/portal/src/pages/{Sso,Scim,Audit,AuditSinks,Settings,Security}.tsx`, `app/{AuditLog,SupportBanner,SupportNote,UsageTable,support,AdminPage}.tsx`, their tests, the `.text-danger` locator in `e2e/tests/sso.spec.ts` | R2, R3 |
| R6 | Operator area | `web/portal/src/operator/**`, the operator tests in `web/portal/src/pages/operator*.test.tsx`, the `div.p-4` locator in `e2e/tests/operator-apps.spec.ts:17` | R2, R3 |
| R7 | Served pages and server | `internal/portal/portal.go`, `internal/api/portal_test.go`, `internal/api/accept.html`, `internal/api/consent.html`, `internal/api/trust.html` and its CSS source, `keycloak/extensions/src/main/resources/theme-resources/**` (styles only) | R1 (values only); otherwise independent |
| R8 | Documentation | `docs/guide/portal.md`, `docs/user-guide/*.md` and `images/*.png`, `docs/plan/18-ui-and-design-system.md` (mark what this plan supersedes), `CHANGELOG.md` | all |
| R9 | Access-feature screens in the portal | new files only: `web/portal/src/pages/launcher/**` (the "Your apps" section, the card, the top-bar popover), `web/portal/src/pages/settings/{SelfSignUp,SignInMethods}.tsx`, `web/portal/src/pages/account/{ConnectedAccounts,SecondFactor}.tsx`, `web/portal/src/operator/SignIn.tsx`, their tests and `e2e/tests/{launcher,signup,signin-methods}.spec.ts`. The one-line mounts are made by the owners of the host files: Overview and Account (R4), Settings and Security (R5), the route, navigation entry and top bar (R3), the operator route export (R6) | R2, R3, and the API from the access-features plan |
| R10 | Sign-in and sign-up pages | the Keycloak login theme under `keycloak/extensions/src/main/resources/theme-resources/**` (new templates and styles; R7 no longer touches this directory), the served sign-up template if maturad renders it, provider marks | R1 (values), R7 (the shared card styles), and the Keycloak side of the access-features plan |

R4, R5 and R6 run in parallel once R2 and R3 are merged. R7 runs alongside anything. R9 and R10 start when the
access-features plan's API and Keycloak work is available; until then R9 can build its screens against the vitest
harness's fake endpoints, with the field names it assumed listed at the top of each file for reconciliation. One
integrator owns merging and `dist`.

### Acceptance checks

**R0**
- `node scripts/portal-size.mjs` prints raw and gzip sizes per file and exits non-zero over the budget in 8.1; today
  it reports the entry script over budget (147.4 > 135), so it is added in "report only" mode and switched to
  failing in R3's change.
- `e2e/support/portal.ts` records `securitypolicyviolation` events and fails the test naming the directive.
- `a11y.spec.ts` visits every route in `router.tsx` as owner, member and operator, in light and dark
  (`emulateMedia`), at 1280 × 800 and 390 × 844, and asserts no axe violations and no horizontal scroll of the
  document. Violations that exist today are listed in the spec as expected failures with the finding number (A1–A9,
  M1–M6), so later packages remove them one by one; the spec fails when an expected failure passes.
- `perf.spec.ts` records, for Overview, Members, Audit log and operator Tenants: transfer size, the request chain
  before the first page query, CLS, and click-to-paint for a second navigation; the numbers are written to
  `docs/review/2026-11-29-portal-baseline.md` by the builder.

**R1**
- `tokens.test.ts` asserts the contrast rules of 4.1 for both themes and all eight identity colours.
- Dark values exist once in the source.
- The portal renders in Instrument Sans and Geist Mono in the end-to-end stack (assert
  `document.fonts.check("14px 'Instrument Sans Variable'")`), with no request leaving the origin and no CSP
  violation.
- Font files total ≤ 110 kB; licences committed; `NOTICE` updated.
- All existing tests pass unchanged.

**R2**
- Every component in section 6 exists with a vitest file covering its keyboard model and names.
- `Dialog` has an accessible name from its title; `dialog.test.tsx` passes unchanged and gains cases for the
  scrolling body, the sheet variant, and exit.
- `Menu`: arrow keys, Home, End, type-ahead, Escape returns focus; `role="menu"` kept.
- `Toast`: pauses on hover and focus; errors persist; still one live region.
- No component injects a `<style>` element (grep the built script for `createElement("style")`).
- Existing pages compile and all existing tests pass with no page edited.

**R3**
- The rail, top bar, breadcrumbs, palette, shortcuts, skip link and phone drawer exist as specified; the drawer is a
  `<dialog>`.
- Document titles follow 5.3 on every route (asserted in `pages.spec.ts` by a new loop).
- Entry script ≤ 135 kB gzip; the size script now fails over budget.
- Hovering a navigation link for 150 ms then clicking shows the page with no element matching the `loaded()`
  selector at any frame (Playwright: assert count 0 immediately after the click).
- The start-up request chain matches 8.1.
- `organisations.test.tsx`, `access.test.tsx`, `chooser`, `signin` and `pages` specs pass unchanged.

**R4, R5, R6** (each, for its pages)
- Every page uses `PageHeader`, `DataTable` or `Section`, `FilterBar`, `InfiniteList`, `StatusBadge`,
  `CopyField`/`OnceDialog`, `FormDialog` and `EmptyState` where section 7 says so; no hand-rolled copies remain
  (grep for `divide-y divide-border` records lists, `navigator.clipboard`, and width classes on `Dialog`).
- The optimistic list in 8.3 is implemented with rollback, each with a vitest that fails the request and asserts
  the row returns and an error toast shows.
- Filters and views live in the address; reloading keeps them.
- The expected-failure list in `a11y.spec.ts` is empty for the package's pages, at both viewports and both themes.
- No horizontal scroll at 390 px on any of its pages; every fact shown on desktop is reachable on the phone.
- Its unit and end-to-end tests pass, changed only as section 7.4 and section 9 allow.

**R7**
- `curl -H 'Accept-Encoding: gzip' /portal/assets/<script>` returns `Content-Encoding: gzip` and `Vary:
  Accept-Encoding`; without the header, the plain file; a Go test covers both and a ranged request.
- `index.html` carries the configuration meta element; `portal_test.go` still passes and gains a case for it;
  values with quotes and angle brackets are escaped (test with a product name containing `"<>&`).
- The accept and consent pages use the new values; `accept-page.test.ts` and the organisations spec's axe check on
  "You're in" pass unchanged.

**R9**
- A member with two enabled apps lands on `/portal/t/<id>` after sign-in, sees `h1` = the organisation's name and a
  region "Your apps" with two links "Open <App>", and reaches an app with one click or with Tab and Enter; the Apps
  popover offers the same from Members.
- Each launcher state in 7.5 has a vitest; the page has no layout shift when the cards arrive.
- Self sign-up: the setting's on, off, forbidden-by-the-installation and read-only (admin) states have tests; the
  sign-up link copies; the warning is present whenever the switch is on.
- Sign-in methods and second factor: a weaker choice shows its warning and asks for confirmation; a control the
  installation forbids is disabled with its reason; no client secret is ever rendered after it is saved.
- The new pages pass `a11y.spec.ts` at both viewports and themes, and existing tests pass unchanged (the Overview
  `h1`, the navigation links and the landing address in particular).

**R10**
- Sign-in, sign-up, accept, consent, chooser and "You're in" share the card layout and token values, in light and
  dark, at 320 px and 1280 px, with no axe violations (`chooser.spec.ts` and the organisations spec keep passing;
  the chooser's selectors are unchanged).
- Provider buttons render only for configured providers; every state listed in 7.5 for sign-in and sign-up has a
  screenshot in `docs/user-guide/images/`.
- No page loads anything from another origin except the redirect to the provider.

**R8**
- `docs/guide/portal.md` describes the palette, shortcuts, grouped navigation and the sheet for managing a member;
  the thirteen screenshots are retaken; `docs/plan/18` notes which of its decisions this plan replaces (Base UI,
  TanStack Table, Inter).

## 11. Decisions for the owner

| # | Decision | Recommendation |
|---|---|---|
| D1 | Visual direction "Ink and Paper": dark rail, pine-green accent, brass seal, identity colours | Accept. If the accent should stay blue, only `--accent*` and `--ring` change; the rest of the plan stands |
| D2 | Keep and extend the own UI kit instead of adopting Base UI and TanStack Table as `docs/plan/18` decided | Keep the own kit; add only `@floating-ui/dom` and `@tanstack/react-virtual` |
| D3 | Typeface: Instrument Sans + Geist Mono, self-hosted under the SIL OFL 1.1, which `docs/adr/0002` does not list | Accept and add "OFL-1.1 for bundled fonts" to the ADR. Alternative: Inter Variable (also OFL), which is safer and more common, and less distinctive |
| D4 | Body size 14 px instead of 13 px, and 40 px controls on touch screens | Accept. Tables show about 7 % fewer rows per screen |
| D5 | Compress in maturad with gzip at start-up | Accept. It costs a few megabytes of memory once and removes about 370 kB from every cold load |
| D6 | The Keycloak sign-in page is the first screen people see and uses Keycloak's default theme | Build it as R10, since Google and GitHub buttons and sign-up need a designed page anyway |
| D7 | Three small wording changes (section 7.4) | Accept |
| D8 | Server pagination for members (finding P13) needs an API change | Not now. Virtualise on the client first; add `limit` and `cursor` when an organisation passes about 2,000 members |
| D9 | Tenant-chosen brand colour (white-label), which `docs/plan/18` describes | Not in this redesign. The tokens are arranged so that a later change sets `--accent*` and `--rail-bg` per tenant |
| D10 | Where the app launcher lives | On Overview, as the first thing on the organisation's home, plus the Apps popover in the top bar. The alternative is a separate "Home" page with its own link, which changes the landing address and several tests |
| D11 | App icons in the launcher: the CSP forbids images from the apps' own origins | Monogram tiles now; icons only if maturad serves them itself (a manifest field and an endpoint, to be decided in the access-features plan). Do not loosen `img-src` |
| D12 | One operator page "Sign-in" for sign-in methods, second-factor rules and sign-up rules | Accept, even if some of its values stay environment settings shown read-only: operators need one place to see how people get in |
