// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import com.sun.net.httpserver.HttpServer;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.keycloak.representations.AccessToken;

import java.io.IOException;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.time.ZoneId;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicLong;
import java.util.concurrent.atomic.AtomicReference;

import static org.junit.jupiter.api.Assertions.*;

class MaturaClientTest {

    HttpServer server;
    AtomicInteger calls = new AtomicInteger();
    AtomicReference<String> lastAuth = new AtomicReference<>();
    AtomicReference<String> lastBody = new AtomicReference<>();
    volatile int status = 200;
    volatile String answer = """
            {"tid":"0192b7a4-6000-7000-8000-000000000001","tenant":"acme","wid":"0192b7a4-6001-7000-8000-000000000001",
             "troles":["member"],"roles":["editor"],"perms":["run.start","workflow.read"],"ver":{"u":12,"m":40,"t":7},
             "pmode":"shared"}""";

    volatile String mfaAnswer = "{\"required\":true,\"tenants\":[\"acme\"]}";
    volatile int ssoStatus = 200;
    volatile String ssoAnswer = "{\"tid\":\"x\",\"tenant\":\"acme\",\"joined\":true}";

    @BeforeEach
    void start() throws IOException {
        server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        server.createContext("/internal/v1/token-context", ex -> {
            calls.incrementAndGet();
            lastAuth.set(ex.getRequestHeaders().getFirst("Authorization"));
            lastBody.set(new String(ex.getRequestBody().readAllBytes(), StandardCharsets.UTF_8));
            byte[] b = answer.getBytes(StandardCharsets.UTF_8);
            ex.sendResponseHeaders(status, b.length);
            ex.getResponseBody().write(b);
            ex.close();
        });
        server.createContext("/internal/v1/mfa-policy", ex -> {
            lastBody.set(new String(ex.getRequestBody().readAllBytes(), StandardCharsets.UTF_8));
            byte[] b = mfaAnswer.getBytes(StandardCharsets.UTF_8);
            ex.sendResponseHeaders(200, b.length);
            ex.getResponseBody().write(b);
            ex.close();
        });
        server.createContext("/internal/v1/sso-login", ex -> {
            lastBody.set(new String(ex.getRequestBody().readAllBytes(), StandardCharsets.UTF_8));
            byte[] b = ssoAnswer.getBytes(StandardCharsets.UTF_8);
            ex.sendResponseHeaders(ssoStatus, b.length);
            ex.getResponseBody().write(b);
            ex.close();
        });
        server.createContext("/internal/v1/sso-groups", ex -> {
            lastBody.set(new String(ex.getRequestBody().readAllBytes(), StandardCharsets.UTF_8));
            byte[] b = groupsAnswer.getBytes(StandardCharsets.UTF_8);
            ex.sendResponseHeaders(groupsStatus, b.length);
            ex.getResponseBody().write(b);
            ex.close();
        });
        server.createContext("/internal/v1/operator-second-factor", ex -> {
            lastBody.set(new String(ex.getRequestBody().readAllBytes(), StandardCharsets.UTF_8));
            byte[] b = operatorAnswer.getBytes(StandardCharsets.UTF_8);
            ex.sendResponseHeaders(operatorStatus, b.length);
            ex.getResponseBody().write(b);
            ex.close();
        });
        server.createContext("/internal/v1/social-login", ex -> {
            lastBody.set(new String(ex.getRequestBody().readAllBytes(), StandardCharsets.UTF_8));
            byte[] b = socialAnswer.getBytes(StandardCharsets.UTF_8);
            ex.sendResponseHeaders(socialStatus, b.length);
            ex.getResponseBody().write(b);
            ex.close();
        });
        server.createContext("/internal/v1/tenant-choices", ex -> {
            lastBody.set(new String(ex.getRequestBody().readAllBytes(), StandardCharsets.UTF_8));
            byte[] b = choicesAnswer.getBytes(StandardCharsets.UTF_8);
            ex.sendResponseHeaders(200, b.length);
            ex.getResponseBody().write(b);
            ex.close();
        });
        server.start();
    }

    volatile String choicesAnswer = """
            {"mode":"several","items":[{"id":"a","selectable":true},{"id":"b","selectable":true}],"preselected":"a"}""";

    @Test
    void tenantChoicesSendTheSessionAndReadTheLaunchedOrganisation() throws Exception {
        MaturaClient.Choices c = client().tenantChoices("u1", "notes", null, "sid-1");
        assertTrue(lastBody.get().contains("\"session_id\":\"sid-1\""));
        assertEquals("a", c.preselected());
        assertNull(c.chosen(), "an answer without chosen (an older maturad) parses");
        assertEquals(0, c.chosenAt());

        choicesAnswer = """
                {"mode":"several","items":[{"id":"a","selectable":true},{"id":"b","selectable":true}],
                 "preselected":"a","chosen":"b","chosen_at":1764763200123}""";
        c = client().tenantChoices("u1", "notes", "acme-sso", "sid-1");
        assertEquals("b", c.chosen());
        assertEquals(1764763200123L, c.chosenAt());
        assertTrue(lastBody.get().contains("\"idp_alias\":\"acme-sso\""));

        client().tenantChoices("u1", "notes", null);
        assertFalse(lastBody.get().contains("session_id"), "no session: none is sent");
        client().tenantChoices("u1", "notes", null, " ");
        assertFalse(lastBody.get().contains("session_id"));
    }

    volatile int groupsStatus = 200;
    volatile String groupsAnswer = "{}";
    volatile int operatorStatus = 200;
    volatile String operatorAnswer = "{\"operator_second_factor\":\"required\"}";
    volatile int socialStatus = 200;
    volatile String socialAnswer = "{}";

    @Test
    void asksWhetherOperatorsNeedASecondFactor() throws Exception {
        assertTrue(client().operatorSecondFactorRequired());
        assertEquals("{}", lastBody.get());
        operatorAnswer = "{\"operator_second_factor\":\"off\"}";
        assertFalse(client().operatorSecondFactorRequired());
        operatorAnswer = "{}";
        assertTrue(client().operatorSecondFactorRequired(), "no field: required");
        operatorStatus = 500;
        assertThrows(IOException.class, () -> client().operatorSecondFactorRequired());
    }

    @Test
    void asksAboutAFirstSocialSignIn() throws Exception {
        MaturaClient.Answer a = client().socialLogin("github", "ann@acme.test", true, false, true, "code-1");
        assertFalse(a.refused());
        assertTrue(lastBody.get().contains("\"provider\":\"github\""));
        assertTrue(lastBody.get().contains("\"account_exists\":true"));
        assertTrue(lastBody.get().contains("\"account_email_verified\":false"));
        assertTrue(lastBody.get().contains("\"signup\":\"code-1\""));
        socialStatus = 403;
        socialAnswer = "{\"error\":\"access_denied\",\"error_description\":\"account_unconfirmed\",\"detail\":\"x\"}";
        a = client().socialLogin("google", "ann@acme.test", true, false, true, null);
        assertTrue(a.refused());
        assertEquals("account_unconfirmed", a.refusal());
        assertFalse(lastBody.get().contains("signup"));
    }

    @AfterEach
    void stop() { server.stop(0); }

    MaturaClient client() {
        return new MaturaClient("http://127.0.0.1:" + server.getAddress().getPort() + "/", "secret-token",
                Duration.ofSeconds(5), Clock.systemUTC());
    }

    MaturaClient.Request req(String tenant) {
        return new MaturaClient.Request("0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d11", "ana@acme.test", true, "Ana",
                null, "agentcanvas", tenant, null);
    }

    @Test
    void addsClaimsAndCaches() throws Exception {
        MaturaClient c = client();
        MaturaClient.Answer a = c.tokenContext(req("acme"));
        assertFalse(a.refused());
        assertEquals("Bearer secret-token", lastAuth.get());
        assertTrue(lastBody.get().contains("\"client_id\":\"agentcanvas\""));
        assertTrue(lastBody.get().contains("\"tenant\":\"acme\""));

        AccessToken token = new AccessToken();
        token.getOtherClaims().put("perms_ref", "stale");
        MaturaClaims.apply(token, a.claims());
        Map<String, Object> claims = token.getOtherClaims();
        assertEquals("acme", claims.get("tenant"));
        assertEquals(List.of("run.start", "workflow.read"), claims.get("perms"));
        assertEquals("shared", claims.get("pmode"));
        assertFalse(claims.containsKey("perms_ref"), "stale claims are removed");

        c.tokenContext(req("acme"));
        assertEquals(1, calls.get(), "second request within the TTL is cached");
        c.tokenContext(req("globex"));
        assertEquals(2, calls.get(), "another tenant is another key");
    }

    @Test
    void theSessionsLevelIsSentAndSteppingUpIsAnotherKey() throws Exception {
        MaturaClient c = client();
        c.tokenContext(req("acme"));
        assertFalse(lastBody.get().contains("acr_level"), "unknown: not sent");
        assertFalse(lastBody.get().contains("idp_alias"));
        for (int level : new int[]{1, 2}) {
            c.tokenContext(new MaturaClient.Request("u1", "ana@acme.test", true, "Ana", null, "agentcanvas", "acme",
                    null, 0, 0, null, level, "t-acme"));
            assertTrue(lastBody.get().contains("\"acr_level\":" + level), lastBody.get());
            assertTrue(lastBody.get().contains("\"idp_alias\":\"t-acme\""), lastBody.get());
        }
        assertEquals(3, calls.get());
    }

    /** A large cache is swept of expired answers, but at most once a second (not on every call). */
    @Test
    void sweepsExpiredAnswersAtMostOnceASecond() throws Exception {
        AtomicLong now = new AtomicLong(1_000_000);
        Clock clock = new Clock() {
            @Override public ZoneId getZone() { return ZoneOffset.UTC; }
            @Override public Clock withZone(ZoneId zone) { return this; }
            @Override public Instant instant() { return Instant.ofEpochMilli(now.get()); }
        };
        MaturaClient c = new MaturaClient("http://127.0.0.1:" + server.getAddress().getPort(), "secret-token",
                Duration.ofMillis(100), clock, 0);
        c.tokenContext(req("one"));         // sweeps; nothing has expired
        now.addAndGet(500);
        c.tokenContext(req("two"));         // "one" has expired, but the last sweep was half a second ago
        assertEquals(2, c.cached());
        now.addAndGet(500);
        c.tokenContext(req("three"));       // a second after the last sweep: "one" and "two" go
        assertEquals(1, c.cached());
    }

    @Test
    void refusalIsReported() throws Exception {
        status = 403;
        answer = "{\"error\":\"access_denied\",\"error_description\":\"app_not_enabled\",\"detail\":\"not enabled\"}";
        MaturaClient.Answer a = client().tokenContext(req("acme"));
        assertTrue(a.refused());
        assertEquals("app_not_enabled", a.refusal());
    }

    @Test
    void serverErrorsThrow() {
        status = 500;
        answer = "{}";
        assertThrows(IOException.class, () -> client().tokenContext(req("acme")));
    }

    /** maturad was restarted: the connection fails, and the same question is asked once more. An answer is final. */
    @Test
    void aFailedConnectionIsTriedOnceMore() throws Exception {
        try (ServerSocket maturad = new ServerSocket(0, 0, InetAddress.getLoopbackAddress())) {
            AtomicInteger connections = new AtomicInteger();
            Thread restarting = new Thread(() -> {
                try {
                    while (true) {
                        try (Socket s = maturad.accept()) {
                            if (connections.incrementAndGet() % 2 == 1) {
                                continue; // closed without a word
                            }
                            s.getInputStream().read(new byte[8192]);
                            s.getOutputStream().write(("HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 17\r\n\r\n"
                                    + "{\"required\":true}").getBytes(StandardCharsets.UTF_8));
                        }
                    }
                } catch (IOException closed) {
                    // the test is over
                }
            });
            restarting.start();
            MaturaClient client = new MaturaClient("http://127.0.0.1:" + maturad.getLocalPort(), "secret-token",
                    Duration.ofSeconds(5), Clock.systemUTC());
            assertTrue(client.mfaRequired("u1"));
            assertEquals(2, connections.get());
        }
        status = 500;
        answer = "{}";
        assertThrows(IOException.class, () -> client().tokenContext(req("acme")));
        assertEquals(1, calls.get(), "an answer is not asked for again");
    }

    /** Why maturad could not be asked is logged, at most once a minute, and never with the internal token. */
    @Test
    void aFailureIsLoggedWithoutTheToken() {
        List<String> lines = new ArrayList<>();
        AtomicLong now = new AtomicLong();
        RateLimitedLog log = new RateLimitedLog(lines::add, now::get);
        status = 500;
        answer = "{}";
        for (int i = 0; i < 3; i++) {
            log.failure("no token", assertThrows(IOException.class, () -> client().tokenContext(req("acme"))));
        }
        now.set(60_000);
        log.failure("no token", new IllegalArgumentException("invalid header value: \"Bearer secret-token\n\""));
        assertEquals(List.of(
                "Matura: no token: java.io.IOException: maturad answered 500 for /internal/v1/token-context",
                "Matura: no token: java.lang.IllegalArgumentException: invalid header value: \"Bearer *** (and 2 more "
                        + "failures since the last message)"), lines);
        assertEquals("java.net.ConnectException", RateLimitedLog.describe(new java.net.ConnectException()));
    }

    @Test
    void aTokenThatNoRequestCanCarryIsNamedNotQuoted() {
        IllegalStateException e = assertThrows(IllegalStateException.class,
                () -> new MaturaClient("http://127.0.0.1:1", "secret-token\n", Duration.ZERO, Clock.systemUTC()));
        assertTrue(e.getMessage().contains("MATURA_INTERNAL_TOKEN"), e.getMessage());
        assertFalse(e.getMessage().contains("secret"), e.getMessage());
    }

    @Test
    void mfaPolicy() throws Exception {
        assertTrue(client().mfaRequired("u1"));
        assertTrue(lastBody.get().contains("\"user_id\":\"u1\""));
        mfaAnswer = "{\"required\":false,\"tenants\":[]}";
        assertFalse(client().mfaRequired("u1"));
    }

    @Test
    void ssoLogin() throws Exception {
        MaturaClient.Answer a = client().ssoLogin("t-acme", "ana@acme.test", "u1", "Ana");
        assertFalse(a.refused());
        assertEquals(true, a.claims().get("joined"));
        assertTrue(lastBody.get().contains("\"alias\":\"t-acme\""));

        ssoStatus = 403;
        ssoAnswer = "{\"error\":\"access_denied\",\"error_description\":\"domain_not_verified\",\"detail\":\"no\"}";
        a = client().ssoLogin("t-acme", "ceo@globex.test", null, null);
        assertTrue(a.refused());
        assertEquals("domain_not_verified", a.refusal());
        assertFalse(lastBody.get().contains("user_id"), "no user id before the account exists");
    }

    @Test
    void ssoGroupsAreSentAndOnlyAMissingRouteIsNoError() throws Exception {
        assertTrue(client().ssoGroups("t-acme", "u1", List.of("a", "b")));
        assertEquals("{\"alias\":\"t-acme\",\"user_id\":\"u1\",\"groups\":[\"a\",\"b\"]}", lastBody.get());
        groupsStatus = 404;
        groupsAnswer = "404 page not found";
        assertFalse(client().ssoGroups("t-acme", "u1", List.of()));
        assertTrue(lastBody.get().contains("\"groups\":[]"), "none is a list too");
        groupsStatus = 503;
        groupsAnswer = "{}";
        assertThrows(IOException.class, () -> client().ssoGroups("t-acme", "u1", List.of()));
    }

    @Test
    void sessionTimesAreSent() throws Exception {
        client().tokenContext(new MaturaClient.Request("u", null, true, null, null, "agentcanvas", "acme", null,
                1700000000000L, 1700000060000L));
        assertTrue(lastBody.get().contains("\"session_started\":1700000000000"));
        assertTrue(lastBody.get().contains("\"session_last_use\":1700000060000"));
    }

    /** Ending what a person allowed an outside client holds from the next token on. */
    @Test
    void answersForOutsideClientsAreNotKept() throws Exception {
        MaturaClient c = client();
        MaturaClient.Request req = new MaturaClient.Request("u", "u@x", true, "U", "", "https://claude.example.test/c.json",
                null, null);
        c.tokenContext(req);
        c.tokenContext(req);
        assertEquals(2, calls.get());
        assertEquals(0, c.cached());
    }

    @Test
    void agentAudienceIsSentAndKeyed() throws Exception {
        MaturaClient c = client();
        c.tokenContext(new MaturaClient.Request("u", null, false, null, null, "agent-1", null, null, 0, 0, "agentcanvas"));
        assertTrue(lastBody.get().contains("\"audience\":\"agentcanvas\""));
        c.tokenContext(new MaturaClient.Request("u", null, false, null, null, "agent-1", null, null, 0, 0, "devflow"));
        assertEquals(2, calls.get(), "another audience is another key");
        c.tokenContext(new MaturaClient.Request("u", null, false, null, null, "agent-1", null, null, 0, 0, null));
        assertFalse(lastBody.get().contains("audience"), "no audience parameter, none sent");
    }

    @Test
    void delegatedClaims() {
        AccessToken token = new AccessToken();
        token.addAudience("account");
        Map<String, Object> act = Map.of("sub", "0192b7a4-0000-7000-8000-00000000a6e7", "kind", "agent",
                "client_id", "agent-1");
        MaturaClaims.apply(token, Map.of("kind", "human", "act", act, "aud", "agentcanvas",
                "perms", List.of("workflow.read")));
        assertEquals("human", token.getOtherClaims().get("kind"));
        assertEquals(act, token.getOtherClaims().get("act"));
        assertTrue(token.hasAudience("agentcanvas"));
        assertTrue(token.hasAudience("account"), "existing audiences stay");
        assertFalse(token.getOtherClaims().containsKey("aud"));

        MaturaClaims.apply(token, Map.of("kind", "agent"));
        assertFalse(token.getOtherClaims().containsKey("act"), "a stale act is removed");
    }

    @Test
    void audienceParameterOrder() {
        assertEquals("agentcanvas", MaturaTokenMapper.firstAudience(Map.of("audience", List.of("devflow"),
                "matura_app", List.of("agentcanvas"))));
        assertEquals("https://canvas.example/mcp", MaturaTokenMapper.firstAudience(Map.of("resource",
                List.of("https://canvas.example/mcp"))));
        assertNull(MaturaTokenMapper.firstAudience(Map.of("audience", List.of(" "))));
    }

    @Test
    void claimsUnderTheAppsOwnNames() {
        AccessToken token = new AccessToken();
        token.setSubject("sub-1");
        MaturaClaims.apply(token, Map.of("roles", List.of("editor"), "perms", List.of("doc.read", "doc.write"),
                MaturaClaims.EXTRA, Map.of("groups", List.of("editor"), "permissions", List.of("doc.read", "doc.write"))));
        Map<String, Object> claims = token.getOtherClaims();
        assertEquals(List.of("editor"), claims.get("groups"));
        assertEquals(List.of("doc.read", "doc.write"), claims.get("permissions"));
        assertEquals(List.of("doc.read", "doc.write"), claims.get("perms"), "Matura's own claim stays");
        assertFalse(claims.containsKey("perms_ref"));
        assertFalse(claims.containsKey(MaturaClaims.EXTRA), "the carrier is not a claim");
    }

    @Test
    void anAnswerCannotOverwriteAStandardOrMaturaClaim() {
        AccessToken token = new AccessToken();
        token.setSubject("sub-1");
        MaturaClaims.apply(token, Map.of("tid", "t1", MaturaClaims.EXTRA, Map.of(
                "tid", List.of("other"), "sub", List.of("x"), "SID", List.of("x"), "a.b", List.of("x"),
                "1st", List.of("x"), "ok_name", List.of("x"), "notalist", "x", "mixed", List.of("a", 1))));
        Map<String, Object> claims = token.getOtherClaims();
        assertEquals("t1", claims.get("tid"));
        assertEquals("sub-1", token.getSubject());
        assertEquals(List.of("x"), claims.get("ok_name"));
        for (String bad : List.of("sub", "SID", "a.b", "1st", "notalist", "mixed")) {
            assertFalse(claims.containsKey(bad), bad);
        }
    }

    @Test
    void claimNameRule() {
        assertTrue(MaturaClaims.allowedExtra("groups"));
        assertTrue(MaturaClaims.allowedExtra("app:roles-1"));
        assertFalse(MaturaClaims.allowedExtra("roles"));
        assertFalse(MaturaClaims.allowedExtra("Perms"));
        assertFalse(MaturaClaims.allowedExtra("a".repeat(41)));
        assertFalse(MaturaClaims.allowedExtra(""));
        assertFalse(MaturaClaims.allowedExtra(null));
    }
}
