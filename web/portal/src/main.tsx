// SPDX-License-Identifier: Apache-2.0
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import "./styles.css";
import { AppContext, type AppContextValue } from "./app/context";
import { makeQueryClient, queries } from "./app/queries";
import { BASE_PATH, makeRouter } from "./app/router";
import { StartScreen, StartupProblem } from "./app/startup";
import { applyTheme, readTheme } from "./app/theme";
import { LANGUAGE_KEY, loadLanguage, t } from "./i18n";
import { createApiClient } from "./lib/api";
import { DevAuth, loadConfig, OidcAuth, RedirectingError, type Auth, type PortalConfig } from "./lib/auth";
import { endpoints } from "./lib/endpoints";
import { ToastProvider } from "./ui";

applyTheme(readTheme());
const rootEl = document.getElementById("root")!;
const root = createRoot(rootEl);

const retry = () => ({ label: t("Try again"), run: () => location.assign(BASE_PATH + "/") });
const leaving = () => root.render(<StartScreen label={t("Signing in")} text={t("Signing you in…")} />);

function storedLanguage(): string | null {
  try {
    return localStorage.getItem(LANGUAGE_KEY);
  } catch {
    return null; // a private window: the browser's languages decide
  }
}

/** The portal itself. Who is signed in and their organisations are asked for at once, before anything renders. */
async function start(config: PortalConfig, auth: Auth) {
  const ctx: AppContextValue = { config, auth, ep: endpoints(createApiClient({ auth })) };
  const qc = makeQueryClient();
  void qc.prefetchQuery(queries.me(ctx.ep));
  void qc.prefetchQuery(queries.tenants(ctx.ep));
  const router = makeRouter(undefined, { queryClient: qc, ep: ctx.ep });
  // the outline stays until the first page's chunk is here: rendering before that would show an empty window
  await router.load().catch(() => {}); // the router shows what went wrong
  root.render(
    <StrictMode>
      <AppContext.Provider value={ctx}>
        <QueryClientProvider client={qc}>
          <ToastProvider>
            <RouterProvider router={router} />
          </ToastProvider>
        </QueryClientProvider>
      </AppContext.Provider>
    </StrictMode>,
  );
}

async function boot() {
  root.render(<StartScreen label={t("Loading")} />);
  const config = await loadConfig(document, window.fetch.bind(window), BASE_PATH);
  // the outline is on screen meanwhile; English asks for nothing
  await loadLanguage(config.languages, storedLanguage(), navigator.languages);
  const env = { fetch: window.fetch.bind(window), storage: sessionStorage, navigate: (u: string) => location.assign(u), origin: location.origin, basePath: BASE_PATH };

  if (config.auth === "dev") {
    const auth = new DevAuth(env);
    if (auth.current()) return start(config, auth);
    const { DevSignIn } = await import("./pages/DevSignIn"); // development only: a chunk of its own
    root.render(<DevSignIn auth={auth} onDone={() => void start(config, auth)} />);
    return;
  }

  if (!config.issuer || !config.client_id) {
    root.render(<StartupProblem product={config.product} title={t("Sign-in is not configured")} detail={t("Set MATURA_ISSUER (and MATURA_PORTAL_CLIENT_ID) on maturad, then reload.")} action={retry()} />);
    return;
  }
  const onSignOutFailed = (run: () => void) =>
    root.render(<StartupProblem title={t("You may still be signed in")} detail={t("Could not sign you out at the identity provider. Close the browser, or try again.")} action={{ label: t("Try again"), run }} />);
  const auth = new OidcAuth(config, { ...env, onSignOutFailed });
  if (location.pathname === BASE_PATH + "/callback") {
    const next = await auth.handleCallback(location.search);
    history.replaceState(null, "", next); // the code and state leave the address bar and history
  } else if (location.pathname === BASE_PATH + "/join") {
    // the one page shown before sign-in: a sign-up link names its organisation and offers the ways in
    const startSignIn = (extra: Record<string, string>) =>
      void auth.login(BASE_PATH + "/join", extra).catch((err: unknown) => {
        if (err instanceof RedirectingError) return leaving();
        root.render(<StartupProblem title={t("Couldn't start signing in")} detail={err instanceof Error ? err.message : String(err)} action={retry()} />);
      });
    const { JoinStart } = await import("./pages/Join"); // a chunk of its own: most visitors never see it
    root.render(
      <StrictMode>
        <JoinStart startSignIn={startSignIn} />
      </StrictMode>,
    );
    return;
  } else {
    await auth.login(location.pathname + location.search + location.hash);
  }
  start(config, auth);
}

boot().catch((err: unknown) => {
  if (err instanceof RedirectingError) return leaving();
  root.render(<StartupProblem title={t("Couldn't start the portal")} detail={err instanceof Error ? err.message : String(err)} action={retry()} />);
});
