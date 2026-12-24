// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import jakarta.ws.rs.core.Response;
import org.jboss.logging.Logger;
import org.keycloak.authentication.AuthenticationFlowContext;
import org.keycloak.authentication.AuthenticationFlowError;
import org.keycloak.authentication.Authenticator;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.RealmModel;
import org.keycloak.models.UserModel;

/**
 * Enforces tenant MFA policies (TS12) in realms whose flows were imported before the step-up flows, which use
 * {@code matura-sign-in-policy} and {@code matura-second-factor} instead. It runs after the password and the
 * conditional second-factor step, and in the post-login flow of social identity providers. It asks maturad whether the user
 * belongs to a tenant whose security policy requires MFA; if so and the user has no second factor yet, it adds the
 * required action that enrols one (TOTP by default), so the sign-in cannot finish without it. Users who already have
 * a second factor were challenged for it by the step before; if they were not, or none can be enrolled, the sign-in
 * fails ({@link SecondFactors#require}). If maturad cannot be reached, sign-in fails (closed).
 */
public class MaturaMfaPolicyAuthenticator implements Authenticator {

    private static final RateLimitedLog FAILURES =
            new RateLimitedLog(Logger.getLogger(MaturaMfaPolicyAuthenticator.class));

    private final String enrolAction;

    /** Whether the user must have a second factor, as maturad says. */
    interface Policy {
        boolean requiresSecondFactor(String userId) throws Exception;
    }

    private final Policy policy;

    MaturaMfaPolicyAuthenticator(String enrolAction) {
        this(enrolAction, user -> MaturaTokenMapper.client().mfaRequired(user));
    }

    MaturaMfaPolicyAuthenticator(String enrolAction, Policy policy) {
        this.enrolAction = enrolAction;
        this.policy = policy;
    }

    @Override
    public void authenticate(AuthenticationFlowContext context) {
        UserModel user = context.getUser();
        if (user == null) {
            context.attempted();
            return;
        }
        boolean required;
        try {
            required = policy.requiresSecondFactor(user.getId());
        } catch (Exception e) {
            FAILURES.failure("a sign-in was refused, because maturad could not be asked whether it needs a second factor",
                    e);
            context.failure(AuthenticationFlowError.INTERNAL_ERROR, context.form()
                    .setError("Sign-in is unavailable right now. Try again in a minute.")
                    .createErrorPage(Response.Status.SERVICE_UNAVAILABLE));
            return;
        }
        if (required) {
            if (!SecondFactors.require(context, user, enrolAction)) {
                return;
            }
        } else if (SecondFactors.has(user)) {
            SecondFactors.promptForRecoveryCodes(context, user);
        }
        context.success();
    }

    @Override public void action(AuthenticationFlowContext context) { authenticate(context); }
    @Override public boolean requiresUser() { return true; }
    @Override public boolean configuredFor(KeycloakSession session, RealmModel realm, UserModel user) { return true; }
    @Override public void setRequiredActions(KeycloakSession session, RealmModel realm, UserModel user) {}
    @Override public void close() {}
}
