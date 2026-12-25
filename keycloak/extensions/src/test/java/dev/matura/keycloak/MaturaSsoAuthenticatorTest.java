// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import com.sun.net.httpserver.HttpServer;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.keycloak.authentication.AuthenticationFlowContext;
import org.keycloak.authentication.authenticators.broker.AbstractIdpAuthenticator;
import org.keycloak.authentication.authenticators.broker.util.SerializedBrokeredIdentityContext;
import org.keycloak.credential.CredentialModel;
import org.keycloak.forms.login.LoginFormsProvider;
import org.keycloak.models.AuthenticatorConfigModel;
import org.keycloak.models.FederatedIdentityModel;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.RealmModel;
import org.keycloak.models.RoleModel;
import org.keycloak.models.SubjectCredentialManager;
import org.keycloak.models.UserModel;
import org.keycloak.models.UserProvider;
import org.keycloak.sessions.AuthenticationSessionModel;
import org.keycloak.util.JsonSerialization;

import java.io.IOException;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Duration;
import java.util.ArrayList;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.function.BiFunction;
import java.util.stream.Stream;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

/**
 * The first sign-in through a tenant's identity provider, when an account for the address already exists: an
 * installation operator's account is not linked while it has no second factor, nor is an account that never verified
 * its address while someone could be using it.
 */
class MaturaSsoAuthenticatorTest {

    private static final String ADDRESS = "cfo@acme.test";

    private HttpServer maturad;
    private int answer = 200;
    private String allowed = "{\"tenant\":\"acme\"}";
    private int groupsAnswer = 200;
    private final List<String> groupsSent = new CopyOnWriteArrayList<>();

    @BeforeEach
    void start() throws IOException {
        maturad = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        maturad.createContext("/internal/v1/sso-login", ex -> {
            ex.getRequestBody().readAllBytes();
            byte[] b = (answer == 200 ? allowed
                    : "{\"error\":\"access_denied\",\"error_description\":\"domain_not_verified\"}")
                    .getBytes(StandardCharsets.UTF_8);
            ex.sendResponseHeaders(answer, b.length);
            ex.getResponseBody().write(b);
            ex.close();
        });
        maturad.createContext("/internal/v1/sso-groups", ex -> {
            groupsSent.add(new String(ex.getRequestBody().readAllBytes(), StandardCharsets.UTF_8));
            byte[] b = "{}".getBytes(StandardCharsets.UTF_8);
            ex.sendResponseHeaders(groupsAnswer, b.length);
            ex.getResponseBody().write(b);
            ex.close();
        });
        maturad.start();
    }

    @AfterEach
    void stop() { maturad.stop(0); }

    /** An account in the realm and what happened to it. */
    private static final class Account {
        String email = ADDRESS;
        String username = ADDRESS;
        boolean verified;
        String federationLink;
        final Set<String> roles = new LinkedHashSet<>();
        final List<CredentialModel> credentials = new ArrayList<>();
        final List<String> links = new ArrayList<>();
        final List<String> actions = new ArrayList<>();
        final List<String> groups = new ArrayList<>();

        Account verified() {
            verified = true;
            return this;
        }

        Account has(String... types) {
            for (String type : types) {
                CredentialModel c = new CredentialModel();
                c.setId("c" + credentials.size());
                c.setType(type);
                credentials.add(c);
            }
            return this;
        }

        Account role(String name) {
            roles.add(name);
            return this;
        }

        Account linked(String provider) {
            links.add(provider);
            return this;
        }

        Account awaits(String... required) {
            actions.addAll(List.of(required));
            return this;
        }

        String state() {
            return "credentials=" + credentials.stream().map(CredentialModel::getType).toList() + " links=" + links
                    + " actions=" + actions;
        }

        UserModel model() {
            SubjectCredentialManager manager = stub(SubjectCredentialManager.class, (m, a) -> switch (m) {
                case "isConfiguredFor" -> credentials.stream().anyMatch(c -> c.getType().equals(a[0]));
                case "getStoredCredentialsStream" -> List.copyOf(credentials).stream();
                default -> null;
            });
            return stub(UserModel.class, (m, a) -> switch (m) {
                case "credentialManager" -> manager;
                case "getId" -> "u1";
                case "getUsername" -> username;
                case "getEmail" -> email;
                case "isEmailVerified" -> verified;
                case "getFederationLink" -> federationLink;
                case "hasRole" -> roles.contains(((RoleModel) a[0]).getName());
                case "getRequiredActionsStream" -> List.copyOf(actions).stream();
                case "getAttributeStream" -> "matura_sso_groups".equals(a[0]) ? List.copyOf(groups).stream() : null;
                default -> null;
            });
        }
    }

    /** One first sign-in through the identity provider, which asserts ADDRESS. */
    private final class SignIn {
        Account account;
        boolean emailAsUsername = true;
        String assertedUsername = ADDRESS;
        Map<String, String> stepConfig;
        Map<String, String> operatorCondition;
        String outcome;
        String error;
        boolean postLogin; // the account exists and the flow runs with it

        SignIn(Account account) {
            this.account = account;
        }

        SignIn run() {
            SerializedBrokeredIdentityContext brokered = new SerializedBrokeredIdentityContext();
            brokered.setIdentityProviderId("t-acme");
            brokered.setEmail(ADDRESS);
            brokered.setModelUsername(assertedUsername);
            String note;
            try {
                note = JsonSerialization.writeValueAsString(brokered);
            } catch (IOException e) {
                throw new AssertionError(e);
            }
            UserModel user = account == null ? null : account.model();
            UserProvider users = stub(UserProvider.class, (m, a) -> switch (m) {
                case "getUserByEmail" -> account != null && a[1].toString().equalsIgnoreCase(account.email)
                        ? user : null;
                case "getUserByUsername" -> account != null && a[1].toString().equalsIgnoreCase(account.username)
                        ? user : null;
                case "getFederatedIdentitiesStream" -> List.copyOf(account.links).stream()
                        .map(p -> new FederatedIdentityModel(p, "id", "name"));
                default -> null;
            });
            KeycloakSession session = stub(KeycloakSession.class, (m, a) -> "users".equals(m) ? users : null);
            RealmModel realm = stub(RealmModel.class, (m, a) -> switch (m) {
                case "getName" -> "matura";
                case "isRegistrationEmailAsUsername" -> emailAsUsername;
                case "getRole" -> stub(RoleModel.class, (rm, ra) -> "getName".equals(rm) ? a[0] : null);
                case "getAuthenticatorConfigByAlias" ->
                        "matura sso operator role".equals(a[0]) ? config(operatorCondition) : null;
                default -> null;
            });
            AuthenticationSessionModel auth = stub(AuthenticationSessionModel.class, (m, a) -> switch (m) {
                case "getRealm" -> realm;
                case "getAuthNote" -> AbstractIdpAuthenticator.BROKERED_CONTEXT_NOTE.equals(a[0]) ? note : null;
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
                case "getUser" -> postLogin ? user : null;
                case "getAuthenticationSession" -> auth;
                case "getAuthenticatorConfig" -> config(stepConfig);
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
            MaturaClient client = new MaturaClient("http://127.0.0.1:" + maturad.getAddress().getPort(), "token",
                    Duration.ZERO, Clock.systemUTC());
            new MaturaSsoAuthenticator(() -> client).authenticate(context);
            return this;
        }

        void signsInAndKeeps(String why) {
            String before = account == null ? null : account.state();
            run();
            assertEquals("success", outcome, why + ": " + error);
            if (account != null) {
                assertEquals(before, account.state(), why + ": the account is left as it was");
            }
        }

        void isRefusedAndKeeps(String why, String says) {
            String before = account.state();
            run();
            assertEquals("failure", outcome, why);
            assertTrue(error != null && error.contains(says), why + ": " + error);
            assertEquals(before, account.state(), why + ": the account is left as it was");
        }
    }

    private static AuthenticatorConfigModel config(Map<String, String> values) {
        if (values == null) {
            return null;
        }
        AuthenticatorConfigModel c = new AuthenticatorConfigModel();
        c.setConfig(values);
        return c;
    }

    @Test
    void anUnverifiedAccountSomeoneCanSignInToIsNotLinked() {
        String says = "has not verified it";
        new SignIn(new Account().has("password")).isRefusedAndKeeps("a password", says);
        new SignIn(new Account().has("webauthn-passwordless")).isRefusedAndKeeps("a passkey", says);
        new SignIn(new Account().linked("social")).isRefusedAndKeeps("a social sign-in", says);
        // a sign-up that waits for the address to be verified has no password yet
        new SignIn(new Account().awaits("VERIFY_EMAIL", "UPDATE_PASSWORD")).isRefusedAndKeeps("a sign-up", says);
        Account directory = new Account();
        directory.federationLink = "ldap";
        new SignIn(directory).isRefusedAndKeeps("the directory holds its password", says);
    }

    @Test
    void accountsNobodyElseCanBeUsingAreLinked() {
        new SignIn(new Account().verified().has("password", "webauthn-passwordless").linked("social"))
                .signsInAndKeeps("a verified account");
        // as a user import leaves it
        new SignIn(new Account().awaits("UPDATE_PASSWORD")).signsInAndKeeps("an imported account nobody has used");
        new SignIn(null).signsInAndKeeps("no account yet");
    }

    @Test
    void anOperatorWithoutASecondFactorIsNotLinked() {
        String says = "has no second factor";
        new SignIn(new Account().verified().has("password").role("matura-operator"))
                .isRefusedAndKeeps("password only", says);
        new SignIn(new Account().verified().has("password", "recovery-authn-codes").role("matura-operator"))
                .isRefusedAndKeeps("recovery codes are not a second factor", says);
        new SignIn(new Account().has("password").role("matura-operator")).isRefusedAndKeeps("unverified", says);
    }

    @Test
    void anOperatorWithASecondFactorIsLinkedOnlyWhenVerified() {
        // the post-login flow then asks for the operator's factor
        new SignIn(new Account().verified().has("password", "otp").role("matura-operator"))
                .signsInAndKeeps("a verified operator with a second factor");
        new SignIn(new Account().has("password", "otp").role("matura-operator"))
                .isRefusedAndKeeps("an unverified operator", "has not verified it");
    }

    @Test
    void theOperatorRoleIsTheOneTheRealmNames() {
        SignIn own = new SignIn(new Account().verified().has("password").role("platform-admin"));
        own.stepConfig = Map.of("second_factor_role", "platform-admin");
        own.isRefusedAndKeeps("named by this step's config", "has no second factor");

        SignIn condition = new SignIn(new Account().verified().has("password").role("platform-admin"));
        condition.operatorCondition = Map.of("condUserRole", "platform-admin");
        condition.isRefusedAndKeeps("named by the post-login flow's condition", "has no second factor");

        SignIn other = new SignIn(new Account().verified().has("password").role("matura-operator"));
        other.stepConfig = Map.of("second_factor_role", "platform-admin");
        other.signsInAndKeeps("the default name means nothing once another is configured");
    }

    @Test
    void anAccountFoundByItsUserNameWithAnotherAddressIsNotLinked() {
        for (String email : new String[]{"someone@elsewhere.test", null}) {
            Account a = new Account().verified().has("password");
            a.email = email;
            new SignIn(a).isRefusedAndKeeps("user name is the asserted address, email " + email, "sign-in name");
        }
        // a realm whose user names are not addresses: the provider names the account
        Account named = new Account().has("password");
        named.email = null;
        named.username = "admin";
        SignIn s = new SignIn(named);
        s.emailAsUsername = false;
        s.assertedUsername = "admin";
        s.isRefusedAndKeeps("asserted user name of an account without an address", "sign-in name");
    }

    @Test
    void nothingChangesWhenMaturaRefusesTheAddress() {
        answer = 403;
        new SignIn(new Account().verified()).isRefusedAndKeeps("refused by maturad", "cannot sign in this account");
    }

    /** The post-login step for an account whose identity provider sent these groups. */
    private SignIn afterLogin(String... groups) {
        Account a = new Account().verified();
        a.groups.addAll(List.of(groups));
        SignIn s = new SignIn(a);
        s.postLogin = true;
        return s;
    }

    @Test
    void groupsAreSentOnlyWhenMaturaAsksForThem() {
        afterLogin("a").signsInAndKeeps("maturad does not ask");
        allowed = "{\"tenant\":\"acme\",\"groups\":true}";
        new SignIn(null).signsInAndKeeps("before there is an account");
        assertEquals(List.of(), groupsSent);

        afterLogin("b", "x".repeat(256), "a").signsInAndKeeps("asked");
        afterLogin().signsInAndKeeps("no groups");
        assertEquals(List.of("{\"alias\":\"t-acme\",\"user_id\":\"u1\",\"groups\":[\"a\",\"b\"]}",
                "{\"alias\":\"t-acme\",\"user_id\":\"u1\",\"groups\":[]}"), groupsSent);

        groupsAnswer = 404;
        afterLogin("a").signsInAndKeeps("a maturad without the route");
        groupsAnswer = 500;
        afterLogin("a").isRefusedAndKeeps("the groups could not be recorded", "unavailable");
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
