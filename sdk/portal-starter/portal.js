// SPDX-License-Identifier: Apache-2.0
// A portal for one organisation, in the browser, without a build step: sign in through Matura (authorisation code
// with PKCE), show the organisation's name and logo, list the apps the person may open, sign out.
// Tokens stay in this module's memory. The access token goes to the Matura API and nowhere else. No secret here.

const setting = (name) => document.querySelector(`meta[name="matura-${name}"]`).content;
const api = setting("api").replace(/\/+$/, "");
const issuer = setting("issuer");
const organisation = setting("organisation");
const clientId = setting("client-id");
const home = location.origin + location.pathname; // register exactly this as a return and a sign-out address
const FLOW = "matura.starter"; // sessionStorage: the sign-in under way (state, nonce, PKCE verifier); never a token
let idToken = ""; // kept to sign out

const $ = (id) => document.getElementById(id);
const base64url = (bytes) => btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
const random = () => base64url(crypto.getRandomValues(new Uint8Array(32)));
const claimsOf = (jwt) => JSON.parse(new TextDecoder().decode(
  Uint8Array.from(atob(jwt.split(".")[1].replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0))));

async function fetchJSON(url, init = {}) {
  const res = await fetch(url, { ...init, credentials: "omit", cache: "no-store", redirect: "error" });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw Object.assign(new Error(body.detail || body.error_description || `HTTP ${res.status}`), { body });
  return body;
}

async function provider() {
  const found = await fetchJSON(`${issuer}/.well-known/openid-configuration`);
  if (found.issuer !== issuer) throw new Error("The identity provider names another issuer.");
  return found;
}

async function signIn(extra = {}) {
  const flow = { state: random(), nonce: random(), verifier: random(), stepUp: "acr_values" in extra };
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(flow.verifier));
  const url = new URL((await provider()).authorization_endpoint);
  url.search = new URLSearchParams({
    response_type: "code", client_id: clientId, redirect_uri: home, scope: "openid", state: flow.state,
    nonce: flow.nonce, code_challenge: base64url(new Uint8Array(digest)), code_challenge_method: "S256", ...extra,
  });
  sessionStorage.setItem(FLOW, JSON.stringify(flow));
  location.assign(url);
}

// the answer to a sign-in: returns the access token, or null when this page load is no such answer
async function finishSignIn() {
  const query = new URLSearchParams(location.search);
  if (!query.has("state")) return null;
  history.replaceState(null, "", home); // the code leaves the address bar first
  const flow = JSON.parse(sessionStorage.getItem(FLOW) || "{}");
  sessionStorage.removeItem(FLOW);
  if (query.get("state") !== flow.state || (query.has("iss") && query.get("iss") !== issuer)) return null;
  if (query.has("error")) throw Object.assign(new Error(query.get("error")), { body: Object.fromEntries(query) });
  const endpoint = (await provider()).token_endpoint;
  const tokens = await fetchJSON(endpoint, {
    method: "POST",
    body: new URLSearchParams({ grant_type: "authorization_code", client_id: clientId, code: query.get("code"),
      redirect_uri: home, code_verifier: flow.verifier }),
  }).catch((error) => {
    // a refusal the browser may not read arrives as a failed request
    if (!error.body) error.message = "the sign-in was refused, perhaps because you are not a member of this organisation";
    throw Object.assign(error, { stepUp: flow.stepUp });
  });
  const claims = claimsOf(tokens.id_token);
  if (claims.iss !== issuer || claims.nonce !== flow.nonce || ![claims.aud].flat().includes(clientId)
    || claims.exp * 1000 + 30_000 < Date.now()) throw new Error("The ID token does not belong to this sign-in.");
  idToken = tokens.id_token;
  return tokens.access_token;
}

async function signOut() {
  const url = new URL((await provider()).end_session_endpoint);
  url.search = new URLSearchParams({ client_id: clientId, post_logout_redirect_uri: home,
    ...(idToken && { id_token_hint: idToken }) });
  location.assign(url);
}

const allowed = (address, pattern) => (typeof address === "string" && pattern.test(address) ? address : "");
const WEB = /^https?:\/\//i;
const IMAGE = /^data:image\/(png|svg\+xml|webp);base64,[a-z0-9+/=]+$/i; // shown in an <img> only
const element = (tag, text = "") => Object.assign(document.createElement(tag), { textContent: text });

function link(id, address, pattern = WEB) {
  const href = allowed(address, pattern);
  $(id).hidden = !href;
  if (href) $(id).href = href;
}

function tile(app) {
  const url = allowed(app.url, WEB); // absent while the app is being set up
  const box = element(url ? "a" : "div");
  if (url) Object.assign(box, { href: url, rel: "noopener noreferrer" });
  const icon = allowed(app.icon, IMAGE);
  if (icon) box.append(Object.assign(element("img"), { src: icon, alt: "" }));
  box.append(element("strong", app.name), element("span", app.description || ""),
    element("small", app.state === "setting-up" ? "Being set up" : app.roles.join(", ")));
  const item = element("li");
  item.append(box);
  return item;
}

async function show(accessToken) {
  const read = (path) => fetchJSON(`${api}/v1/portal/${encodeURIComponent(organisation)}${path}`,
    { headers: { Authorization: `Bearer ${accessToken}` } });
  const [{ organisation: org, links }, { items }] = await Promise.all([read(""), read("/apps")]);
  document.title = $("name").textContent = org.name;
  const logo = allowed(org.logo, IMAGE);
  if (logo) Object.assign($("logo"), { src: logo, hidden: false });
  // through the CSSOM, which `style-src 'self'` permits
  if (/^#[0-9a-f]{6}$/i.test(org.accent)) document.documentElement.style.setProperty("--accent", org.accent);
  $("welcome").textContent = org.welcome || "";
  $("welcome").hidden = !org.welcome;
  link("account", links.account);
  link("organisations", links.organisations);
  link("manage", links.manage);
  link("support", org.support_url, /^(https:|mailto:)/i);
  $("apps").replaceChildren(...items.map(tile));
  $("status").textContent = items.length ? "" : `You have no access to an app in ${org.name}. Ask one of its admins.`;
}

function fail(error) {
  const code = error.body?.error_description;
  // once: a second factor is asked for, never in a loop
  if (code === "mfa_required" && !error.stepUp) return signIn({ acr_values: "2" }).catch(fail);
  $("status").textContent = code === "not_a_member" ? "You are not a member of this organisation."
    : `Something went wrong: ${error.message}`;
  $("sign-in").hidden = false;
}

$("sign-in").addEventListener("click", () => signIn().catch(fail));
$("sign-out").addEventListener("click", () => signOut().catch(fail));

try {
  const accessToken = await finishSignIn();
  // also after a refusal: the person may want to sign in as someone else
  $("sign-out").hidden = false;
  if (accessToken) await show(accessToken);
  else {
    $("sign-out").hidden = true;
    $("sign-in").hidden = false;
    $("status").textContent = "Sign in to open your apps.";
  }
} catch (error) {
  $("sign-out").hidden = false;
  await fail(error);
}
