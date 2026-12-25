// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.sun.net.httpserver.HttpServer;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.keycloak.authentication.AuthenticationFlowContext;
import org.keycloak.authentication.authenticators.broker.AbstractIdpAuthenticator;
import org.keycloak.authentication.authenticators.broker.util.SerializedBrokeredIdentityContext;
import org.keycloak.forms.login.LoginFormsProvider;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.RealmModel;
import org.keycloak.models.UserModel;
import org.keycloak.models.UserProvider;
import org.keycloak.sessions.AuthenticationSessionModel;
import org.keycloak.util.JsonSerialization;

import java.io.IOException;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Duration;
import java.util.Map;
import java.util.function.BiFunction;
import java.util.stream.Stream;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

/**
 * The first sign-in with a social account: what the step tells maturad about the account it would be linked to, and
 * that it goes on only when maturad says so.
 */
class MaturaSocialAuthenticatorTest {

    private static final ObjectMapper JSON = new ObjectMapper();

    private HttpServer maturad;
    private int status = 200;
    private String body = "{}";
    private Map<String, Object> asked;

    @BeforeEach
    void start() throws IOException {
        maturad = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        maturad.createContext("/internal/v1/social-login", ex -> {
            asked = JSON.readValue(ex.getRequestBody().readAllBytes(), new TypeReference<Map<String, Object>>() {});
            byte[] b = body.getBytes(StandardCharsets.UTF_8);
            ex.sendResponseHeaders(status, b.length);
            ex.getResponseBody().write(b);
            ex.close();
        });
        maturad.start();
    }

    @AfterEach
    void stop() { maturad.stop(0); }

    /** One first sign-in through "google" asserting {@code email}, with these accounts in the realm. */
    private final class SignIn {
        String email = "ann@acme.test";
        String accountEmail;
        boolean accountVerified;
        boolean registration = true;
        String signup;
        String outcome;
        String error;

        SignIn run(String url) {
            SerializedBrokeredIdentityContext brokered = new SerializedBrokeredIdentityContext();
            brokered.setIdentityProviderId("google");
            brokered.setEmail(email);
            brokered.setModelUsername("ann-on-google");
            String note;
            try {
                note = JsonSerialization.writeValueAsString(brokered);
            } catch (IOException e) {
                throw new AssertionError(e);
            }
            UserModel account = accountEmail == null ? null : stub(UserModel.class, (m, a) -> switch (m) {
                case "getId" -> "u1";
                case "getEmail" -> accountEmail;
                case "isEmailVerified" -> accountVerified;
                default -> null;
            });
            UserProvider users = stub(UserProvider.class, (m, a) -> switch (m) {
                case "getUserByEmail", "getUserByUsername" ->
                        account != null && a[1].toString().equalsIgnoreCase(accountEmail) ? account : null;
                default -> null;
            });
            KeycloakSession session = stub(KeycloakSession.class, (m, a) -> "users".equals(m) ? users : null);
            RealmModel realm = stub(RealmModel.class, (m, a) -> switch (m) {
                case "getName" -> "matura";
                case "isRegistrationEmailAsUsername" -> true;
                case "isRegistrationAllowed" -> registration;
                default -> null;
            });
            AuthenticationSessionModel auth = stub(AuthenticationSessionModel.class, (m, a) -> switch (m) {
                case "getRealm" -> realm;
                case "getAuthNote" -> AbstractIdpAuthenticator.BROKERED_CONTEXT_NOTE.equals(a[0]) ? note : null;
                case "getClientNote" -> MaturaSocialAuthenticator.SIGNUP_NOTE.equals(a[0]) ? signup : null;
                default -> null;
            });
            LoginFormsProvider[] form = new LoginFormsProvider[1];
            form[0] = stub(LoginFormsProvider.class, (m, a) -> {
                if ("setError".equals(m)) {
                    error = TextsTest.shown((String) a[0]); // as the page says it
                    return form[0];
                }
                return null;
            });
            AuthenticationFlowContext context = stub(AuthenticationFlowContext.class, (m, a) -> switch (m) {
                case "getRealm" -> realm;
                case "getSession" -> session;
                case "getAuthenticationSession" -> auth;
                case "form" -> form[0];
                case "success" -> {
                    outcome = "success";
                    yield null;
                }
                case "failure" -> {
                    outcome = "failure";
                    yield null;
                }
                default -> null;
            });
            MaturaClient client = new MaturaClient(url, "token", Duration.ZERO, Clock.systemUTC());
            new MaturaSocialAuthenticator(() -> client).authenticate(context);
            return this;
        }

        SignIn run() { return run("http://127.0.0.1:" + maturad.getAddress().getPort()); }
    }

    @Test
    void aNewAccountIsAskedAbout() {
        SignIn s = new SignIn();
        s.signup = "demo-code";
        s.registration = false;
        s.run();
        assertEquals("success", s.outcome);
        assertEquals("google", asked.get("provider"));
        assertEquals("ann@acme.test", asked.get("email"));
        assertEquals(false, asked.get("account_exists"));
        assertEquals(false, asked.get("account_email_verified"));
        assertEquals(false, asked.get("registration_allowed"));
        assertEquals("demo-code", asked.get("signup"));
    }

    @Test
    void theAccountItWouldBeLinkedToIsDescribed() {
        SignIn s = new SignIn();
        s.accountEmail = "Ann@ACME.test";
        s.run();
        assertEquals(true, asked.get("account_exists"));
        assertEquals(false, asked.get("account_email_verified"), "an account that never confirmed its address");
        assertNull(asked.get("signup"));

        s = new SignIn();
        s.accountEmail = "ann@acme.test";
        s.accountVerified = true;
        s.run();
        assertEquals(true, asked.get("account_exists"));
        assertEquals(true, asked.get("account_email_verified"));
    }

    @Test
    void noAddressIsAskedAboutToo() {
        status = 403;
        body = "{\"error\":\"access_denied\",\"error_description\":\"social_no_email\","
                + "\"detail\":\"Your GitHub account shows no email address.\"}";
        SignIn s = new SignIn();
        s.email = null;
        s.run();
        assertEquals("", asked.get("email"));
        assertEquals("failure", s.outcome);
        assertEquals("Your GitHub account shows no email address.", s.error);
    }

    @Test
    void aRefusalStopsTheSignInWithMaturasWords() {
        status = 403;
        body = "{\"error\":\"access_denied\",\"error_description\":\"account_unconfirmed\","
                + "\"detail\":\"An account with this address exists and its address was never confirmed.\"}";
        SignIn s = new SignIn();
        s.accountEmail = "ann@acme.test";
        s.run();
        assertEquals("failure", s.outcome);
        assertTrue(s.error.contains("never confirmed"), s.error);
    }

    @Test
    void maturadFailingOrUnreachableFailsClosed() {
        status = 500;
        body = "{}";
        SignIn s = new SignIn().run();
        assertEquals("failure", s.outcome);
        assertTrue(s.error.contains("unavailable"), s.error);

        s = new SignIn().run("http://127.0.0.1:1");
        assertEquals("failure", s.outcome);
        assertTrue(s.error.contains("unavailable"), s.error);
    }

    /** An interface that answers only what the test needs. */
    private static <T> T stub(Class<T> type, BiFunction<String, Object[], Object> answers) {
        return type.cast(java.lang.reflect.Proxy.newProxyInstance(type.getClassLoader(), new Class<?>[]{type},
                (proxy, method, args) -> {
                    Object v = answers.apply(method.getName(), args);
                    if (v == null && method.getReturnType() == boolean.class) {
                        return Boolean.FALSE;
                    }
                    return v == null && Stream.class.equals(method.getReturnType()) ? Stream.empty() : v;
                }));
    }
}
