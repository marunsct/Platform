// SPDX-License-Identifier: Apache-2.0
// The sample app in a browser, with oidc-client-ts: choosing and switching organisation (app guide §9.1). Matura's
// parameters are extraQueryParams on the authorisation request and extraTokenParams on a refresh. Served by
// notes_web.py at /spa; browser test e2e/tests/notes-app.spec.ts.
const [authority, clientId] = document.body.dataset.oidc.split("|");
const users = new oidc.UserManager({
  authority,
  client_id: clientId,
  redirect_uri: `${location.origin}/spa/callback`,
  scope: "openid",
  automaticSilentRenew: false, // a real app renews, sending matura_tenant with every refresh (several tabs)
});
const element = (id) => document.getElementById(id);

// The organisation of a token is its `tid`; its address name is `tenant`. Verify tokens on your server: this only
// reads them to show them.
const claims = (user) => JSON.parse(atob(user.access_token.split(".")[1].replace(/-/g, "+").replace(/_/g, "/")));

// 1. a Switch button: Matura's chooser, then back here
const choose = () => users.signinRedirect({ extraQueryParams: { matura_tenant: "@choose" } });

// 2. your own switcher: a refresh for another organisation, without leaving the page
async function switchTo(slug) {
  try {
    await show(await users.signinSilent({ extraTokenParams: { matura_tenant: slug } }));
  } catch (e) {
    const reason = e.error_description ?? e.message;
    if (reason === "mfa_required") return users.signinRedirect({ acr_values: "2", extraQueryParams: { matura_tenant: slug } });
    if (reason === "session_expired") return users.signinRedirect({ extraQueryParams: { matura_tenant: slug } });
    element("problem").textContent = `Matura refused: ${reason}`; // the tokens held stay as they were
  }
}

async function show(user) {
  const slug = claims(user).tenant;
  const response = await fetch("/spa/organisations", { headers: { Authorization: `Bearer ${user.access_token}` } });
  if (!response.ok) return users.signinRedirect();
  const organisations = await response.json();
  element("title").textContent = `Notes of ${organisations.find((o) => o.slug === slug)?.name ?? "nobody"}`;
  element("problem").textContent = "";
  element("organisations").replaceChildren(...organisations.map((o) => {
    const item = document.createElement("li");
    item.append(`${o.name} `);
    if (!o.selectable) {
      item.append(`(${o.reason})`);
    } else if (o.slug !== slug) {
      const button = document.createElement("button");
      button.type = "button";
      button.textContent = `Switch to ${o.name}`;
      button.addEventListener("click", () => switchTo(o.slug));
      item.append(button);
    }
    return item;
  }));
}

async function start() {
  element("switch").addEventListener("click", choose);
  if (location.pathname === "/spa/callback") {
    const user = await users.signinRedirectCallback();
    history.replaceState(null, "", "/spa");
    return show(user);
  }
  const user = await users.getUser();
  return user && !user.expired ? show(user) : users.signinRedirect();
}

start().catch((e) => {
  element("title").textContent = "No access";
  element("problem").textContent = `Matura refused: ${e.error_description ?? e.message}`;
});
