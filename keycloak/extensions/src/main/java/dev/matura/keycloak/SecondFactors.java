// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.keycloak.authentication.AuthenticationFlowContext;
import org.keycloak.models.UserModel;
import org.keycloak.models.credential.OTPCredentialModel;
import org.keycloak.models.credential.RecoveryAuthnCodesCredentialModel;
import org.keycloak.models.credential.WebAuthnCredentialModel;

import java.util.List;

/** What Matura's authenticators know about a user's second factors. */
final class SecondFactors {

    /** Credential types that count as a second factor. Recovery codes only stand in for one that was lost. */
    static final List<String> TYPES = List.of(OTPCredentialModel.TYPE, WebAuthnCredentialModel.TYPE_TWOFACTOR,
            WebAuthnCredentialModel.TYPE_PASSWORDLESS);

    private SecondFactors() {}

    static boolean has(UserModel user) {
        return TYPES.stream().anyMatch(t -> user.credentialManager().isConfiguredFor(t));
    }

    static boolean hasRecoveryCodes(UserModel user) {
        return user.credentialManager().isConfiguredFor(RecoveryAuthnCodesCredentialModel.TYPE);
    }

    /** Whether Matura's flows have something to ask the user for after the password. */
    static boolean canBeChallenged(UserModel user) {
        return has(user) || hasRecoveryCodes(user);
    }

    /**
     * Adds the required action that enrols a second factor when the user has none. A user who has one, or is about to,
     * and has no recovery codes is asked to set them up in the same sign-in (the realm's required action
     * {@code CONFIGURE_RECOVERY_AUTHN_CODES}; Keycloak skips it when the realm disables it).
     */
    static void enrolIfMissing(AuthenticationFlowContext context, UserModel user, String enrolAction) {
        if (!has(user)) {
            context.getAuthenticationSession().addRequiredAction(enrolAction);
        }
        promptForRecoveryCodes(context, user);
    }

    static void promptForRecoveryCodes(AuthenticationFlowContext context, UserModel user) {
        if (!hasRecoveryCodes(user)) {
            context.getAuthenticationSession()
                    .addRequiredAction(UserModel.RequiredAction.CONFIGURE_RECOVERY_AUTHN_CODES.name());
        }
    }
}
