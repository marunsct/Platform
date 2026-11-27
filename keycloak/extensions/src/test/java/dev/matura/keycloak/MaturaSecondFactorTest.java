// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.junit.jupiter.api.Test;
import org.keycloak.authentication.AuthenticationFlowContext;
import org.keycloak.authentication.Authenticator;
import org.keycloak.authentication.RequiredActionFactory;
import org.keycloak.forms.login.LoginFormsProvider;
import org.keycloak.models.AuthenticationExecutionModel;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.KeycloakSessionFactory;
import org.keycloak.models.RealmModel;
import org.keycloak.models.RequiredActionProviderModel;
import org.keycloak.models.SubjectCredentialManager;
import org.keycloak.models.UserModel;
import org.keycloak.sessions.AuthenticationSessionModel;
import org.keycloak.sessions.CommonClientSessionModel.ExecutionStatus;

import java.lang.reflect.Proxy;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.function.BiFunction;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

/**
 * A sign-in step that stands for a second factor succeeds only when one was given in this sign-in, or the user is sure
 * to set one up before it finishes. Otherwise the sign-in fails, whatever the realm is configured like.
 */
class MaturaSecondFactorTest {

    private static final String TOTP = "CONFIGURE_TOTP";

    /** One sign-in: the realm's required actions, the user's credentials and the steps that already succeeded. */
    private static final class SignIn {
        final Map<String, RequiredActionProviderModel> actions = new HashMap<>();
        final Set<String> installed = new java.util.HashSet<>(Set.of(TOTP, "webauthn-register",
                "webauthn-register-passwordless", "VERIFY_EMAIL"));
        final Set<String> credentials = new java.util.HashSet<>();
        final List<String> succeededSteps = new ArrayList<>();
        final List<String> added = new ArrayList<>();
        String outcome;
        String error;

        SignIn() {
            action(TOTP, true);
        }

        SignIn action(String alias, boolean enabled) {
            RequiredActionProviderModel m = new RequiredActionProviderModel();
            m.setAlias(alias);
            m.setProviderId(alias);
            m.setEnabled(enabled);
            actions.put(alias, m);
            return this;
        }

        SignIn has(String... types) {
            credentials.addAll(List.of(types));
            return this;
        }

        SignIn gave(String authenticator) {
            succeededSteps.add(authenticator);
            return this;
        }

        AuthenticationFlowContext context() {
            SubjectCredentialManager manager = stub(SubjectCredentialManager.class,
                    (m, a) -> "isConfiguredFor".equals(m) ? credentials.contains((String) a[0]) : null);
            UserModel user = stub(UserModel.class, (m, a) -> switch (m) {
                case "credentialManager" -> manager;
                case "getId" -> "u1";
                case "getUsername" -> "ann";
                default -> null;
            });
            RealmModel realm = stub(RealmModel.class, (m, a) -> switch (m) {
                case "getName" -> "matura";
                case "getRequiredActionProviderByAlias" -> actions.get((String) a[0]);
                case "getAuthenticationExecutionById" -> {
                    AuthenticationExecutionModel e = new AuthenticationExecutionModel();
                    e.setAuthenticator((String) a[0]);
                    yield e;
                }
                default -> null;
            });
            RequiredActionFactory factory = stub(RequiredActionFactory.class, (m, a) -> null);
            KeycloakSessionFactory sessions = stub(KeycloakSessionFactory.class,
                    (m, a) -> "getProviderFactory".equals(m) && installed.contains((String) a[1]) ? factory : null);
            KeycloakSession session = stub(KeycloakSession.class,
                    (m, a) -> "getKeycloakSessionFactory".equals(m) ? sessions : null);
            Map<String, ExecutionStatus> status = new HashMap<>();
            succeededSteps.forEach(s -> status.put(s, ExecutionStatus.SUCCESS));
            AuthenticationSessionModel auth = stub(AuthenticationSessionModel.class, (m, a) -> switch (m) {
                case "addRequiredAction" -> {
                    added.add(String.valueOf(a[0]));
                    yield null;
                }
                case "getExecutionStatus" -> status;
                default -> null;
            });
            LoginFormsProvider[] form = new LoginFormsProvider[1];
            form[0] = stub(LoginFormsProvider.class, (m, a) -> {
                if ("setError".equals(m)) {
                    error = (String) a[0];
                    return form[0];
                }
                return null;
            });
            return stub(AuthenticationFlowContext.class, (m, a) -> switch (m) {
                case "getUser" -> user;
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
        }
    }

    private static List<Authenticator> authenticators(String enrolAction) {
        return List.of(new MaturaSecondFactorAuthenticator(enrolAction),
                new MaturaMfaPolicyAuthenticator(enrolAction, user -> true));
    }

    private static void fails(String why, java.util.function.Supplier<SignIn> state, String enrolAction) {
        for (Authenticator a : authenticators(enrolAction)) {
            SignIn s = state.get();
            a.authenticate(s.context());
            assertEquals("failure", s.outcome, why + ": " + a.getClass().getSimpleName());
            assertNotNull(s.error, why);
            assertTrue(s.error.contains("administrator"), why + ": " + s.error);
        }
    }

    private static List<String> succeeds(String why, java.util.function.Supplier<SignIn> state, String enrolAction) {
        List<String> added = null;
        for (Authenticator a : authenticators(enrolAction)) {
            SignIn s = state.get();
            a.authenticate(s.context());
            assertEquals("success", s.outcome, why + ": " + a.getClass().getSimpleName() + " " + s.error);
            added = s.added;
        }
        return added;
    }

    @Test
    void someoneWithoutASecondFactorEnrolsOne() {
        assertTrue(succeeds("TOTP is enabled", SignIn::new, TOTP).contains(TOTP));
        assertTrue(succeeds("security keys instead",
                () -> new SignIn().action("webauthn-register", true), "webauthn-register")
                .contains("webauthn-register"));
    }

    @Test
    void theSignInFailsWhenNoSecondFactorCanBeEnrolled() {
        fails("the action is disabled", () -> new SignIn().action(TOTP, false), TOTP);
        fails("the realm has no such action", SignIn::new, "webauthn-register");
        fails("the option is misspelt", SignIn::new, "configure-totp");
        fails("the option names an action that enrols no second factor",
                () -> new SignIn().action("VERIFY_EMAIL", true), "VERIFY_EMAIL");
        fails("the action's provider is not installed", () -> {
            SignIn s = new SignIn();
            s.installed.remove(TOTP);
            return s;
        }, TOTP);
        // recovery codes can be set up with a password alone, so they do not make up for the missing factor
        fails("only recovery codes",
                () -> new SignIn().action(TOTP, false).has("recovery-authn-codes").gave("auth-recovery-authn-code-form"),
                TOTP);
    }

    @Test
    void aSecondFactorTheSignInAskedForIsEnough() {
        for (String[] f : new String[][]{{"otp", "auth-otp-form"}, {"webauthn", "webauthn-authenticator"},
                {"webauthn-passwordless", "webauthn-authenticator-passwordless"},
                {"otp", "auth-recovery-authn-code-form"}}) {
            succeeds(f[1], () -> new SignIn().action(TOTP, false).has(f[0]).gave(f[1]), TOTP);
        }
    }

    @Test
    void theSignInFailsWhenTheFlowDidNotAskForTheSecondFactor() {
        fails("no step asked", () -> new SignIn().has("otp"), TOTP);
        fails("only the password was checked", () -> new SignIn().has("webauthn").gave("auth-username-password-form"),
                TOTP);
    }

    /** An interface that answers only what the test needs. */
    private static <T> T stub(Class<T> type, BiFunction<String, Object[], Object> answers) {
        return type.cast(Proxy.newProxyInstance(type.getClassLoader(), new Class<?>[]{type}, (proxy, method, args) -> {
            Object v = answers.apply(method.getName(), args);
            return v == null && method.getReturnType() == boolean.class ? Boolean.FALSE : v;
        }));
    }
}
