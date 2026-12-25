# @matura/react

Hooks and components for a React app whose backend uses Matura's sign-in kit: who is signed in, what they may do,
switching organisation, signing out. It works with every kit ([Python](../python/README.md#sign-people-in),
[TypeScript](../typescript/README.md#sign-people-in-maturasdksignin), [Go](../go/README.md#sign-people-in-nethttp)): all
answer the same [routes](../../docs/spec/03-app-integration-contract.md#132-routes-under-prefix). It calls only those, and
never sees a token or uses the browser's storage. React 18 or later; no other dependency.

The package is not in the npm registry yet. From a checkout of this repository:

```sh
(cd sdk/react && npm ci && npm pack)
npm install ./sdk/react/matura-react-0.1.0.tgz   # in your app
```

## The provider

```tsx
import { MaturaProvider, SignedIn, SignedOut, SignInButton, OrganisationSwitcher, UserMenu } from "@matura/react";
import "@matura/react/styles.css"; // optional

<MaturaProvider basePath="/auth">
  <SignedOut><SignInButton returnTo="/notes" /></SignedOut>
  <SignedIn><OrganisationSwitcher /><UserMenu /></SignedIn>
  <App />
</MaturaProvider>
```

`basePath` is the kit's `prefix`, `/auth` by default. The pages and the kit must have one origin; with a development
server for the pages, let it proxy `/auth` to the backend and make its address the kit's `MATURA_APP_URL`.

In Next.js, put the provider in `app/layout.tsx`. The package is marked `"use client"`, so server components can use its
components; the hooks need a file of yours that starts with `"use client"`.

## Hooks

```tsx
const { status, user, organisation, can, refresh } = useUser();
if (can("note.write")) …

const { current, organisations, switchTo, choose } = useOrganisation();
await switchTo("beta", { returnTo: "/notes" });
```

**`useUser()`**

| | |
|---|---|
| `status` | `"loading"`, `"signed-in"` or `"signed-out"` |
| `user` | `{ id, email, name }`, or null; `email` and `name` are `""` when not known |
| `organisation` | `{ id, slug }`, or null |
| `organisationRoles`, `roles`, `permissions` | lists of names |
| `stepUp` | whether the person signed in with a second factor |
| `portalUrl` | Matura's portal, or null |
| `can(permission)` | whether to show something |
| `refresh()` | asks the backend again |
| `error` | the code of the last question that failed, or null |

- **`can` hides, it does not protect.** Check the permission in the backend too, with the kit's `require`.
- With more than 40 permissions a token only refers to them: `permissions` is then empty, and `can` asks the backend. It
  says `false` until the answer is there, and remembers it until `refresh()`.
- **An outage is not a sign-out.** While the backend cannot answer, `status` stays what it was (`"loading"` at first) and
  `error` says why: `unavailable`, `unexpected_answer` when `basePath` leads elsewhere, or a
  [code of the kit](../../docs/spec/03-app-integration-contract.md#132-routes-under-prefix) such as `tenant_suspended`. Show
  a message then, with `refresh()` and `<SignOutButton />`.
- Another tab may have switched the organisation. If that matters on your page, call `refresh()` when it gets the focus.

**`useOrganisation()`**

| | |
|---|---|
| `current` | the organisation at work, with its `name` once the list is there |
| `organisations` | `{ id, slug, name, selectable, reason, requires_mfa, current }` each; empty without `MATURA_URL` in the backend |
| `loading` | whether the list is still to come |
| `switchTo(organisation, { returnTo })` | switches, then opens `returnTo` or reloads the page |
| `choose({ returnTo })` | lets Matura ask which one |

`switchTo` goes to sign-in by itself when the organisation needs a second factor or the session is over, and comes back.
Any other refusal rejects with a `MaturaError`: `code` (`not_a_member`, `app_not_enabled`, `unavailable`, …) and `status`.

## Components

| Component | Element, with its class | Props |
|---|---|---|
| `SignInButton` | a link, `matura-sign-in` | `returnTo`, `organisation` (`"@choose"`: be asked), `children` |
| `SignOutButton` | a button, `matura-sign-out`, in a form | `children` |
| `OrganisationSwitcher` | a form with a select and a button, `matura-organisation-switcher` | `returnTo`, `children` (the button), `labels` |
| `UserMenu` | `<details>`, `matura-user-menu` | `children` (more entries), `labels` |
| `SignedIn`, `SignedOut` | none | `children` |

- All but the last two take `className`, added to the element named. The stylesheet is optional and small. On a wide screen
  the menu opens towards the left, for a name at the right of the page; elsewhere, turn it with
  `.matura-user-menu-items { inset-inline: 0 auto; }`.
- `returnTo` is a path of your app. The backend checks it, so a value from the page's address does no harm.
- Signing out needs no script. When a sign-out or a switch is refused, the browser posts the form itself, and the backend's
  error page says why.
- The answer to such a post can lead on to Matura's sign-in server. If your Content-Security-Policy has `form-action`, add
  that server's origin to it.

**In your language:**

```tsx
<SignInButton>Anmelden</SignInButton>
<OrganisationSwitcher labels={{ organisation: "Organisation", choose: "Andere wählen…" }}>Wechseln</OrganisationSwitcher>
<UserMenu labels={{ signedInAs: "Angemeldet als {email}", manage: "Organisation verwalten", signOut: "Abmelden" }} />
```

## Development

`npm ci`, `npm run typecheck`, `npm test`. The tests run the components against the kit in `../typescript` too.
`sdk/check-packages.sh react` installs the built package into an empty project with React 18.
