// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.keycloak.authentication.AuthenticationFlowContext;
import org.keycloak.authentication.Authenticator;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.RealmModel;
import org.keycloak.models.UserModel;

/**
 * The last step of the level-2 (step-up) sub-flow, after the challenge for users who have a second factor: a user
 * without one enrols one before the sign-in can finish, so a token with {@code acr: "2"} always had a second factor
 * behind it. It also prompts for recovery codes. Where the realm's settings leave no way to keep that promise, the
 * sign-in fails ({@link SecondFactors#require}).
 */
public class MaturaSecondFactorAuthenticator implements Authenticator {

    private final String enrolAction;

    MaturaSecondFactorAuthenticator(String enrolAction) {
        this.enrolAction = enrolAction;
    }

    @Override
    public void authenticate(AuthenticationFlowContext context) {
        if (SecondFactors.require(context, context.getUser(), enrolAction)) {
            context.success();
        }
    }

    @Override public void action(AuthenticationFlowContext context) { authenticate(context); }
    @Override public boolean requiresUser() { return true; }
    @Override public boolean configuredFor(KeycloakSession session, RealmModel realm, UserModel user) { return true; }
    @Override public void setRequiredActions(KeycloakSession session, RealmModel realm, UserModel user) {}
    @Override public void close() {}
}
