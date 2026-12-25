// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import jakarta.ws.rs.core.MediaType;
import jakarta.ws.rs.core.Response;
import org.jboss.logging.Logger;
import org.keycloak.authentication.AuthenticationFlowContext;
import org.keycloak.authentication.AuthenticationFlowError;
import org.keycloak.authentication.Authenticator;
import org.keycloak.models.AuthenticatorConfigModel;
import org.keycloak.models.Constants;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.RealmModel;
import org.keycloak.models.RoleModel;
import org.keycloak.models.UserModel;
import org.keycloak.models.credential.OTPCredentialModel;
import org.keycloak.sessions.AuthenticationSessionModel;
import org.keycloak.sessions.CommonClientSessionModel;

import java.util.Map;

/**
 * Runs after a sign-in with credentials Keycloak itself holds, or with a social account: it asks maturad whether the
 * user may sign in that way at all (a tenant that requires single sign-on refuses it for addresses in its domains,
 * except for its owners, the break-glass accounts) and whether a second factor is required. The execution's
 * {@code method} setting says where it runs:
 *
 * <ul>
 * <li>{@code password}, {@code social}, {@code reset} (forgotten password): when a second factor is required, or the
 * user has one (an authenticator app, a security key or a passkey; recovery codes alone are not one, so that a person
 * who removed their factor is not made to set one up again), it raises the level of authentication the sign-in must
 * reach to
 * {@value #SECOND_FACTOR_LEVEL}, so the flow's level-2 sub-flow challenges the factor (or enrols one) and the token
 * says {@code acr: "2"}. It never lowers the level an app asked for.</li>
 * <li>{@code direct_grant}: refuses when a second factor is required and the grant could not have checked one. A
 * one-time code that was checked gives the grant level {@value #SECOND_FACTOR_LEVEL} ({@code acr: "2"}) and is noted
 * on the session, for the token mapper.</li>
 * </ul>
 *
 * The execution's {@code second_factor_role} setting names a realm role whose holders need a second factor whatever
 * their tenants say: the realm file sets it to the installation's operator role. It counts the role however it is held
 * (directly, through a group or in a composite role). A password grant of such an account is refused unless it checked
 * a one-time code. maturad's answer says whether the installation asks that of its operators at all
 * ({@code operator_second_factor}: {@code off} when {@code MATURA_OPERATOR_SECOND_FACTOR=off}); anything else, or no
 * such field (an older maturad), counts as required.
 *
 * <p>If maturad cannot be reached, sign-in fails (closed).
 */
public class MaturaSignInPolicyAuthenticator implements Authenticator {

    private static final Logger LOG = Logger.getLogger(MaturaSignInPolicyAuthenticator.class);
    private static final RateLimitedLog FAILURES = new RateLimitedLog(LOG);

    static final String METHOD = "method";
    static final String SECOND_FACTOR_ROLE = "second_factor_role";
    static final int SECOND_FACTOR_LEVEL = 2;
    /** Keycloak's step that checks the one-time code of a password grant. */
    static final String OTP_GRANT_STEP = "direct-grant-validate-otp";

    static String method(AuthenticatorConfigModel config) {
        String m = setting(config, METHOD);
        return m == null ? "password" : m;
    }

    private static String setting(AuthenticatorConfigModel config, String name) {
        String v = config == null || config.getConfig() == null ? null : config.getConfig().get(name);
        return v == null || v.isBlank() ? null : v.trim();
    }

    /** Whether the user holds the role the step requires a second factor of; false when it names none. */
    static boolean holdsSecondFactorRole(AuthenticatorConfigModel config, RealmModel realm, UserModel user) {
        String name = setting(config, SECOND_FACTOR_ROLE);
        if (name == null) {
            return false;
        }
        RoleModel role = realm.getRole(name);
        if (role == null) {
            LOG.warnf("Matura: realm %s has no role %s, which its sign-in policy requires a second factor of",
                    realm.getName(), name);
            return false;
        }
        return user.hasRole(role);
    }

    /** Whether maturad's answer says the installation's operators need a second factor: unless it says off. */
    static boolean operatorSecondFactorRequired(Map<String, Object> answer) {
        return !"off".equals(answer.get("operator_second_factor"));
    }

    /**
     * Whether this sign-in must show a second factor: the user holds the step's role and the installation asks that of
     * operators, or maturad says one of the user's organisations requires it.
     */
    static boolean secondFactorRequired(boolean holdsRole, Map<String, Object> answer) {
        return (holdsRole && operatorSecondFactorRequired(answer)) || Boolean.TRUE.equals(answer.get("mfa_required"));
    }

    /**
     * Whether a browser sign-in is raised to level 2: when a second factor is required, or the user has one. Recovery
     * codes alone do not raise it: they only stand in for a factor that a rule requires.
     */
    static boolean raisesLevel(boolean required, UserModel user) {
        return required || SecondFactors.has(user);
    }

    /** The level the sign-in must reach: at least 2 with a second factor to ask for, else what was requested. */
    static String requiredLevel(String requested, boolean secondFactor) {
        if (!secondFactor) {
            return requested;
        }
        try {
            if (requested != null && Integer.parseInt(requested) >= SECOND_FACTOR_LEVEL) {
                return requested;
            }
        } catch (NumberFormatException e) {
            // not a level: replaced below
        }
        return Integer.toString(SECOND_FACTOR_LEVEL);
    }

    @Override
    public void authenticate(AuthenticationFlowContext context) {
        String method = method(context.getAuthenticatorConfig());
        UserModel user = context.getUser();
        if (user == null) {
            context.attempted(); // as a required step this ends the flow
            return;
        }
        MaturaClient.Answer answer;
        try {
            answer = MaturaTokenMapper.client().signInPolicy(user.getId(), user.getEmail(), method);
        } catch (Exception e) {
            FAILURES.failure("a sign-in was refused, because maturad could not be asked about it", e);
            fail(context, method, AuthenticationFlowError.INTERNAL_ERROR, Response.Status.SERVICE_UNAVAILABLE,
                    "temporarily_unavailable", "Sign-in is unavailable right now. Try again in a minute.");
            return;
        }
        if (answer.refused()) {
            fail(context, method, AuthenticationFlowError.ACCESS_DENIED, Response.Status.FORBIDDEN, "access_denied",
                    answer.detail());
            return;
        }
        boolean operator = holdsSecondFactorRole(context.getAuthenticatorConfig(), context.getRealm(), user);
        boolean required = secondFactorRequired(operator, answer.claims());
        if ("direct_grant".equals(method)) {
            boolean checked = checkedOneTimeCode(context);
            // having a one-time code is not enough: the flow must have asked for it
            if (required && (!checked || !user.credentialManager().isConfiguredFor(OTPCredentialModel.TYPE))) {
                fail(context, method, AuthenticationFlowError.ACCESS_DENIED, Response.Status.FORBIDDEN,
                        "access_denied", "This account must sign in with a second factor: set one up by signing in "
                                + "in a browser, then send its one-time code with the password grant (totp).");
                return;
            }
            if (checked) {
                AuthenticationSessionModel auth = context.getAuthenticationSession();
                auth.setUserSessionNote(MaturaTokenMapper.SECOND_FACTOR_NOTE, "true");
                // the level the grant reached, so that its tokens and their refreshes say acr "2" like a browser
                // sign-in that gave a factor; maturad asks it of operators. The authentication note, not a client
                // note: Keycloak sets the client session's level from it when it attaches the session.
                auth.setAuthNote(Constants.LEVEL_OF_AUTHENTICATION, Integer.toString(SECOND_FACTOR_LEVEL));
            }
        } else {
            AuthenticationSessionModel auth = context.getAuthenticationSession();
            String requested = auth.getClientNote(Constants.REQUESTED_LEVEL_OF_AUTHENTICATION);
            String level = requiredLevel(requested, raisesLevel(required, user));
            if (level != null) {
                auth.setClientNote(Constants.REQUESTED_LEVEL_OF_AUTHENTICATION, level);
            }
        }
        context.success();
    }

    /** Whether a step of this password grant checked a one-time code, which then counts as a second factor. */
    private static boolean checkedOneTimeCode(AuthenticationFlowContext context) {
        RealmModel realm = context.getRealm();
        return context.getAuthenticationSession().getExecutionStatus().entrySet().stream()
                .filter(e -> e.getValue() == CommonClientSessionModel.ExecutionStatus.SUCCESS)
                .map(e -> realm.getAuthenticationExecutionById(e.getKey()))
                .anyMatch(e -> e != null && OTP_GRANT_STEP.equals(e.getAuthenticator()));
    }

    private static void fail(AuthenticationFlowContext context, String method, AuthenticationFlowError error,
                             Response.Status status, String code, String message) {
        if ("direct_grant".equals(method)) {
            context.failure(error, Response.status(status).type(MediaType.APPLICATION_JSON_TYPE)
                    .entity(Map.of("error", code, "error_description", message)).build());
            return;
        }
        // a person sees the page in their language; a client gets the words above
        String shown = "temporarily_unavailable".equals(code) ? Texts.SIGN_IN_UNAVAILABLE : message;
        context.failure(error, context.form().setError(shown).createErrorPage(status));
    }

    @Override public void action(AuthenticationFlowContext context) { context.success(); }
    @Override public boolean requiresUser() { return false; }
    @Override public boolean configuredFor(KeycloakSession session, RealmModel realm, UserModel user) { return true; }
    @Override public void setRequiredActions(KeycloakSession session, RealmModel realm, UserModel user) {}
    @Override public void close() {}
}
