// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.ObjectMapper;

import java.io.IOException;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpConnectTimeoutException;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.net.http.HttpTimeoutException;
import java.time.Clock;
import java.time.Duration;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.atomic.AtomicLong;

/**
 * Calls maturad's internal API (technical specification §6): {@code POST /internal/v1/token-context}, whose answers
 * are cached for a few seconds so a burst of token requests for the same user, app and tenant costs one call, and the
 * sign-in checks {@code /internal/v1/sign-in-policy}, {@code /internal/v1/mfa-policy},
 * {@code /internal/v1/sso-login}, {@code /internal/v1/sso-groups} and {@code /internal/v1/tenant-choices}, which are
 * not cached.
 */
public final class MaturaClient {

    /** What maturad answered: claims to add, or why no token may be issued. */
    public record Answer(Map<String, Object> claims, String refusal, String detail) {
        public boolean refused() { return refusal != null; }
    }

    /**
     * The organisations a sign-in may choose between ({@code /internal/v1/tenant-choices}): how many can be chosen
     * ({@code fixed}, {@code none}, {@code one}, {@code several}), each with the fields the chooser's page shows, and
     * the one to preselect. {@code chosen} is the organisation a launch from Matura's portal recorded for this sign-in
     * session and client, selectable now, and {@code chosenAt} when (Unix milliseconds); null and 0 when none.
     */
    public record Choices(String mode, List<Map<String, Object>> items, String preselected, String chosen,
                          long chosenAt) {
        public Choices(String mode, List<Map<String, Object>> items, String preselected) {
            this(mode, items, preselected, null, 0);
        }
        public boolean selectable(String tenantId) {
            return items.stream().anyMatch(i -> tenantId.equals(i.get("id")) && Boolean.TRUE.equals(i.get("selectable")));
        }
    }

    /**
     * What the mapper knows about the token being issued. {@code audience} is what an agent's client asked a token
     * for (the {@code matura_app}, {@code audience} or {@code resource} parameter); maturad ignores it for apps.
     * {@code acrLevel} is the session's level of authentication (null: the realm has no step-up) and {@code idpAlias}
     * the identity provider it was signed in through, if any.
     */
    public record Request(String userId, String email, boolean emailVerified, String name, String locale,
                          String clientId, String tenant, String workspace, long sessionStarted, long sessionLastUse,
                          String audience, Integer acrLevel, String idpAlias) {
        public Request(String userId, String email, boolean emailVerified, String name, String locale,
                       String clientId, String tenant, String workspace, long sessionStarted, long sessionLastUse,
                       String audience) {
            this(userId, email, emailVerified, name, locale, clientId, tenant, workspace, sessionStarted, sessionLastUse,
                    audience, null, null);
        }
        public Request(String userId, String email, boolean emailVerified, String name, String locale,
                       String clientId, String tenant, String workspace, long sessionStarted, long sessionLastUse) {
            this(userId, email, emailVerified, name, locale, clientId, tenant, workspace, sessionStarted, sessionLastUse,
                    null);
        }
        public Request(String userId, String email, boolean emailVerified, String name, String locale,
                       String clientId, String tenant, String workspace) {
            this(userId, email, emailVerified, name, locale, clientId, tenant, workspace, 0, 0, null);
        }
        String key() {
            return userId + "|" + clientId + "|" + tenant + "|" + workspace + "|" + sessionStarted + "|" + audience
                    + "|" + acrLevel + "|" + idpAlias;
        }
    }

    private record Cached(Answer answer, long expiresAt) {}

    private static final ObjectMapper JSON = new ObjectMapper();
    // longer than Java remembers a host name's address in Matura's image (keycloak/matura-kc.sh)
    private static final long RETRY_MILLIS = 1_100;

    private final String base;
    private final URI endpoint;
    private final String token;
    private final HttpClient http;
    private final Duration ttl;
    private final Clock clock;
    private final Map<String, Cached> cache = new ConcurrentHashMap<>();
    private final int sweepAbove;                   // expired answers are removed once the cache holds more than this
    private final AtomicLong nextSweep = new AtomicLong(Long.MIN_VALUE);

    public MaturaClient(String baseUrl, String token, Duration ttl, Clock clock) {
        this(baseUrl, token, ttl, clock, 10_000);
    }

    MaturaClient(String baseUrl, String token, Duration ttl, Clock clock, int sweepAbove) {
        if (!token.chars().allMatch(c -> c >= ' ' && c < 0x7f)) {
            // said here, because Java's HTTP client would quote the token in its exception
            throw new IllegalStateException(
                    "MATURA_INTERNAL_TOKEN holds a line break or another character that no request can carry");
        }
        this.sweepAbove = sweepAbove;
        this.base = baseUrl.replaceAll("/+$", "");
        this.endpoint = URI.create(base + "/internal/v1/token-context");
        this.token = token;
        this.ttl = ttl;
        this.clock = clock;
        this.http = HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(2)).build();
    }

    /** From MATURA_URL and MATURA_INTERNAL_TOKEN, with a 5-second cache. */
    public static MaturaClient fromEnv() {
        String url = System.getenv().getOrDefault("MATURA_URL", "http://maturad:6001");
        String token = System.getenv("MATURA_INTERNAL_TOKEN");
        if (token == null || token.isBlank()) {
            throw new IllegalStateException("MATURA_INTERNAL_TOKEN is not set for Keycloak");
        }
        return new MaturaClient(url, token, Duration.ofSeconds(5), Clock.systemUTC());
    }

    public Answer tokenContext(Request req) throws IOException, InterruptedException {
        long now = clock.millis();
        // what a person allowed an outside client ends at once: its answers are not kept
        boolean kept = !OutsideClients.isOutsideId(req.clientId());
        Cached hit = kept ? cache.get(req.key()) : null;
        if (hit != null && hit.expiresAt() > now) {
            return hit.answer();
        }
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("user_id", req.userId());
        body.put("email", req.email() == null ? "" : req.email());
        body.put("email_verified", req.emailVerified());
        body.put("name", req.name() == null ? "" : req.name());
        body.put("locale", req.locale() == null ? "" : req.locale());
        body.put("client_id", req.clientId());
        body.put("tenant", req.tenant() == null ? "" : req.tenant());
        body.put("workspace", req.workspace() == null ? "" : req.workspace());
        body.put("session_started", req.sessionStarted());
        body.put("session_last_use", req.sessionLastUse());
        if (req.audience() != null && !req.audience().isBlank()) {
            body.put("audience", req.audience());
        }
        if (req.acrLevel() != null) {
            body.put("acr_level", req.acrLevel());
        }
        if (req.idpAlias() != null && !req.idpAlias().isBlank()) {
            body.put("idp_alias", req.idpAlias());
        }
        Answer answer = post(endpoint, body);
        if (!kept) {
            return answer;
        }
        cache.put(req.key(), new Cached(answer, now + ttl.toMillis()));
        sweep(now);
        return answer;
    }

    /**
     * Removes expired answers from a large cache, at most once a second: a sweep reads every entry, and with more live
     * ones than {@code sweepAbove} it would otherwise run on every call.
     */
    private void sweep(long now) {
        if (cache.size() <= sweepAbove) {
            return;
        }
        long due = nextSweep.get();
        if (now >= due && nextSweep.compareAndSet(due, now + 1_000)) {
            cache.entrySet().removeIf(e -> e.getValue().expiresAt() <= now);
        }
    }

    int cached() { return cache.size(); }

    /**
     * The organisations the user may choose between when signing in to the client, not cached. {@code idpAlias} is
     * the identity provider just signed in through, or null; {@code sessionId} the sign-in session the request belongs
     * to (its id becomes the tokens' {@code sid}), or null, for the organisation a launch recorded.
     */
    public Choices tenantChoices(String userId, String clientId, String idpAlias, String sessionId)
            throws IOException, InterruptedException {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("user_id", userId);
        body.put("client_id", clientId);
        if (idpAlias != null) {
            body.put("idp_alias", idpAlias);
        }
        if (sessionId != null && !sessionId.isBlank()) {
            body.put("session_id", sessionId);
        }
        Answer a = post(URI.create(base + "/internal/v1/tenant-choices"), body);
        if (a.refused() || !(a.claims().get("mode") instanceof String mode)) {
            throw new IOException("maturad gave no organisation choices");
        }
        List<Map<String, Object>> items = JSON.convertValue(a.claims().getOrDefault("items", List.of()),
                new TypeReference<List<Map<String, Object>>>() {});
        Object preselected = a.claims().get("preselected");
        Object chosen = a.claims().get("chosen");
        long chosenAt = a.claims().get("chosen_at") instanceof Number n ? n.longValue() : 0;
        return new Choices(mode, items, preselected == null ? null : preselected.toString(),
                chosen == null ? null : chosen.toString(), chosenAt);
    }

    /** What to ask the person about an outside client ({@code /internal/v1/outside-client}), not cached. */
    Answer outsideClient(String userId, String clientId, String resource) throws IOException, InterruptedException {
        return post(URI.create(base + "/internal/v1/outside-client"), Map.of("user_id", userId, "client_id", clientId,
                "resource", resource == null ? "" : resource));
    }

    /** Records what the person allows an outside client ({@code /internal/v1/outside-consent}). */
    Answer outsideConsent(String userId, String clientId, String clientName, String resource, String tenant,
                          List<String> permissions, int days) throws IOException, InterruptedException {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("user_id", userId);
        body.put("client_id", clientId);
        body.put("client_name", clientName == null ? "" : clientName);
        body.put("resource", resource == null ? "" : resource);
        body.put("tenant_id", tenant);
        body.put("permissions", permissions);
        body.put("days", days);
        return post(URI.create(base + "/internal/v1/outside-consent"), body);
    }

    /** {@link #tenantChoices(String, String, String, String)} without a sign-in session. */
    public Choices tenantChoices(String userId, String clientId, String idpAlias)
            throws IOException, InterruptedException {
        return tenantChoices(userId, clientId, idpAlias, null);
    }

    /** Whether the user must sign in with a second factor (a tenant of theirs requires MFA). */
    public boolean mfaRequired(String userId) throws IOException, InterruptedException {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("user_id", userId);
        Answer a = post(URI.create(base + "/internal/v1/mfa-policy"), body);
        if (a.refused()) {
            throw new IOException("maturad refused the MFA policy question: " + a.refusal());
        }
        return Boolean.TRUE.equals(a.claims().get("required"));
    }

    /**
     * Checks a sign-in through a tenant's identity provider; with a user id the user joins the tenant. A refusal
     * (address outside the tenant's verified domains, unknown provider…) comes back as a refused Answer.
     */
    public Answer ssoLogin(String alias, String email, String userId, String name) throws IOException, InterruptedException {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("alias", alias);
        body.put("email", email == null ? "" : email);
        if (userId != null) {
            body.put("user_id", userId);
        }
        body.put("name", name == null ? "" : name);
        return post(URI.create(base + "/internal/v1/sso-login"), body);
    }

    /**
     * Replaces the user's groups from sign-in by those this one brought; to be called when {@link #ssoLogin} answered
     * {@code groups}.
     *
     * @return false when this maturad does not know the route (another one, newer, answered before)
     */
    public boolean ssoGroups(String alias, String userId, List<String> groups) throws IOException, InterruptedException {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("alias", alias);
        body.put("user_id", userId);
        body.put("groups", groups);
        Answer a;
        try {
            a = post(URI.create(base + "/internal/v1/sso-groups"), body);
        } catch (UnknownRoute e) {
            return false;
        }
        if (a.refused()) {
            throw new IOException("maturad refused the groups of a sign-in: " + a.refusal());
        }
        return true;
    }

    /**
     * Whether a sign-in with credentials Keycloak holds, or a social account, may go ahead for this address, and
     * whether it needs a second factor ({@code mfa_required}). A refusal (the organisation requires single sign-on)
     * comes back as a refused Answer. {@code userId} is null at registration.
     */
    public Answer signInPolicy(String userId, String email, String method) throws IOException, InterruptedException {
        Map<String, Object> body = new LinkedHashMap<>();
        if (userId != null) {
            body.put("user_id", userId);
        }
        body.put("email", email == null ? "" : email);
        body.put("method", method);
        return post(URI.create(base + "/internal/v1/sign-in-policy"), body);
    }

    /**
     * Whether the installation's operators need a second factor ({@code /internal/v1/operator-second-factor}): true
     * unless maturad says {@code off}. A failure to ask is thrown; callers count it as required.
     */
    public boolean operatorSecondFactorRequired() throws IOException, InterruptedException {
        Answer a = post(URI.create(base + "/internal/v1/operator-second-factor"), Map.of());
        return a.refused() || !"off".equals(a.claims().get("operator_second_factor"));
    }

    /**
     * Whether a first sign-in with a social account may make or link an account ({@code /internal/v1/social-login},
     * access features §2.3). A refusal (no address, single sign-on only, an unconfirmed account with that address,
     * registration closed) comes back as a refused Answer with the code and the text for the page.
     *
     * @param provider             the provider's alias: google or github
     * @param accountExists        whether an account already has the address
     * @param accountEmailVerified whether that account confirmed it
     * @param registrationAllowed  whether the realm takes new accounts
     * @param signup               the request's {@code matura_signup} code, or null
     */
    public Answer socialLogin(String provider, String email, boolean accountExists, boolean accountEmailVerified,
                              boolean registrationAllowed, String signup) throws IOException, InterruptedException {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("provider", provider);
        body.put("email", email == null ? "" : email);
        body.put("account_exists", accountExists);
        body.put("account_email_verified", accountEmailVerified);
        body.put("registration_allowed", registrationAllowed);
        if (signup != null && !signup.isBlank()) {
            body.put("signup", signup);
        }
        return post(URI.create(base + "/internal/v1/social-login"), body);
    }

    /**
     * Sends the request, and once more when its connection failed: maturad was replaced or restarted, and a sign-in
     * need not fail for that. The questions change nothing that asking again would do twice. A maturad that takes too
     * long to answer is not asked again.
     */
    private HttpResponse<String> send(HttpRequest req) throws IOException, InterruptedException {
        try {
            return http.send(req, HttpResponse.BodyHandlers.ofString());
        } catch (HttpTimeoutException e) {
            if (!(e instanceof HttpConnectTimeoutException)) {
                throw e;
            }
        } catch (IOException e) {
            // tried again below
        }
        Thread.sleep(RETRY_MILLIS);
        return http.send(req, HttpResponse.BodyHandlers.ofString());
    }

    /** A 404: this maturad has no such route. */
    private static final class UnknownRoute extends IOException {
        private static final long serialVersionUID = 1L;

        UnknownRoute(URI uri) {
            super("maturad answered 404 for " + uri.getPath());
        }
    }

    private Answer post(URI uri, Map<String, Object> body) throws IOException, InterruptedException {
        HttpRequest httpReq = HttpRequest.newBuilder(uri)
                .timeout(Duration.ofSeconds(3))
                .header("Authorization", "Bearer " + token)
                .header("Content-Type", "application/json")
                .POST(HttpRequest.BodyPublishers.ofString(JSON.writeValueAsString(body)))
                .build();
        HttpResponse<String> res = send(httpReq);
        if (res.statusCode() == 404) { // its body need not be JSON
            throw new UnknownRoute(uri);
        }
        Map<String, Object> out = res.body().isBlank() ? Map.of()
                : JSON.readValue(res.body(), new TypeReference<Map<String, Object>>() {});
        if (res.statusCode() == 200) {
            return new Answer(out, null, null);
        }
        if (res.statusCode() == 403 && "access_denied".equals(out.get("error"))) {
            return new Answer(Map.of(), String.valueOf(out.get("error_description")), String.valueOf(out.get("detail")));
        }
        throw new IOException("maturad answered " + res.statusCode() + " for " + uri.getPath());
    }
}
