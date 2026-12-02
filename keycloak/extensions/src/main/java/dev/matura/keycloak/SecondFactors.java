// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import jakarta.ws.rs.core.Response;
import org.jboss.logging.Logger;
import org.keycloak.authentication.AuthenticationFlowContext;
import org.keycloak.authentication.AuthenticationFlowError;
import org.keycloak.authentication.RequiredActionProvider;
import org.keycloak.models.AuthenticationExecutionModel;
import org.keycloak.models.KeycloakSessionFactory;
import org.keycloak.models.RealmModel;
import org.keycloak.models.RequiredActionProviderModel;
import org.keycloak.models.UserModel;
import org.keycloak.models.utils.KeycloakModelUtils;
import org.keycloak.models.utils.PostMigrationEvent;
import org.keycloak.models.credential.OTPCredentialModel;
import org.keycloak.models.credential.RecoveryAuthnCodesCredentialModel;
import org.keycloak.models.credential.WebAuthnCredentialModel;
import org.keycloak.sessions.CommonClientSessionModel;

import java.util.List;
import java.util.Set;

/** What Matura's authenticators know about a user's second factors. */
final class SecondFactors {

    /** Credential types that count as a second factor. Recovery codes only stand in for one that was lost. */
    static final List<String> TYPES = List.of(OTPCredentialModel.TYPE, WebAuthnCredentialModel.TYPE_TWOFACTOR,
            WebAuthnCredentialModel.TYPE_PASSWORDLESS);

    private static final Logger LOG = Logger.getLogger(SecondFactors.class);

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

    /** Keycloak's required actions that give a user a second factor of one of the {@link #TYPES}. */
    static final Set<String> ENROL_PROVIDERS = Set.of(UserModel.RequiredAction.CONFIGURE_TOTP.name(),
            "webauthn-register", "webauthn-register-passwordless");

    /** Keycloak's steps that ask a user for a second factor, or for a recovery code that stands in for one. */
    static final Set<String> CHALLENGES = Set.of("auth-otp-form", "webauthn-authenticator",
            "webauthn-authenticator-passwordless", "auth-recovery-authn-code-form");

    /**
     * For a sign-in that must have a second factor behind it: a user who has one must have been asked for it in this
     * sign-in; a user without one is given the required action that enrols one, so that the sign-in cannot finish
     * before they have it. A user who has one, or is about to, and has no recovery codes is asked to set them up too
     * (the realm's required action {@code CONFIGURE_RECOVERY_AUTHN_CODES}; Keycloak skips it when the realm disables
     * it).
     *
     * <p>Keycloak drops, without a word, a required action that the realm disables or does not have, and skips a
     * second-factor step the flow switches off. The sign-in then fails here, with a message for an administrator:
     * going on would let a password alone pass for two factors.
     *
     * @return whether the sign-in may go on; when not, it has been failed
     */
    static boolean require(AuthenticationFlowContext context, UserModel user, String enrolAction) {
        if (has(user)) {
            if (!asked(context)) {
                return fail(context, user, "this account has one that was not asked for: no second-factor step "
                        + "of the sign-in flow ran for it (Keycloak: Authentication, Flows)");
            }
        } else {
            // recovery codes do not make up for it: a password is enough to set those up
            String why = cannotEnrol(context.getSession().getKeycloakSessionFactory(), context.getRealm(),
                    enrolAction);
            if (why != null) {
                return fail(context, user, "this account has none and cannot set one up: " + why);
            }
            context.getAuthenticationSession().addRequiredAction(enrolAction);
        }
        promptForRecoveryCodes(context, user);
        return true;
    }

    /** Why the required action cannot enrol a second factor for anyone in the realm; null when it can. */
    static String cannotEnrol(KeycloakSessionFactory factory, RealmModel realm, String enrolAction) {
        RequiredActionProviderModel action = realm.getRequiredActionProviderByAlias(enrolAction);
        String name = "the required action \"" + enrolAction + "\" ";
        String fix = " (Keycloak: Authentication, Required actions; or the Matura extension's enrol-action option)";
        if (action == null) {
            return name + "does not exist in realm \"" + realm.getName() + "\"" + fix;
        }
        if (!action.isEnabled()) {
            return name + "is disabled in realm \"" + realm.getName() + "\"" + fix;
        }
        if (!ENROL_PROVIDERS.contains(action.getProviderId())) {
            return name + "does not enrol a second factor" + fix;
        }
        if (factory.getProviderFactory(RequiredActionProvider.class, action.getProviderId()) == null) {
            return name + "is not available in this Keycloak (is its feature disabled?)" + fix;
        }
        return null;
    }

    /** Whether a step of this sign-in asked the user for a second factor and got it. */
    private static boolean asked(AuthenticationFlowContext context) {
        RealmModel realm = context.getRealm();
        return context.getAuthenticationSession().getExecutionStatus().entrySet().stream()
                .filter(e -> e.getValue() == CommonClientSessionModel.ExecutionStatus.SUCCESS)
                .map(e -> realm.getAuthenticationExecutionById(e.getKey()))
                .anyMatch(e -> e != null && e.getAuthenticator() != null && CHALLENGES.contains(e.getAuthenticator()));
    }

    private static boolean fail(AuthenticationFlowContext context, UserModel user, String why) {
        String message = "This sign-in needs a second factor, and " + why + ". Ask your administrator to fix this.";
        LOG.errorf("Matura: realm %s refused the sign-in of user %s: %s", context.getRealm().getName(), user.getId(),
                why);
        context.failure(AuthenticationFlowError.CREDENTIAL_SETUP_REQUIRED,
                context.form().setError(message).createErrorPage(Response.Status.FORBIDDEN));
        return false;
    }

    /**
     * Says at start-up which realms use the step {@code authenticator} while its enrol action cannot enrol anyone, so
     * that sign-ins of people without a second factor will fail there.
     */
    static void warnAtStartup(KeycloakSessionFactory factory, String authenticator, String enrolAction) {
        factory.register(event -> {
            if (event instanceof PostMigrationEvent) {
                KeycloakModelUtils.runJobInTransaction(factory, session -> session.realms().getRealmsStream()
                        .filter(realm -> uses(realm, authenticator))
                        .forEach(realm -> {
                            String why = cannotEnrol(factory, realm, enrolAction);
                            if (why != null) {
                                LOG.errorf("Matura: sign-ins that need a second factor fail for people who have none "
                                        + "(step %s): %s", authenticator, why);
                            }
                        }));
            }
        });
    }

    private static boolean uses(RealmModel realm, String authenticator) {
        return realm.getAuthenticationFlowsStream()
                .flatMap(flow -> realm.getAuthenticationExecutionsStream(flow.getId()))
                .anyMatch(e -> authenticator.equals(e.getAuthenticator())
                        && e.getRequirement() != AuthenticationExecutionModel.Requirement.DISABLED);
    }

    static void promptForRecoveryCodes(AuthenticationFlowContext context, UserModel user) {
        if (!hasRecoveryCodes(user)) {
            context.getAuthenticationSession()
                    .addRequiredAction(UserModel.RequiredAction.CONFIGURE_RECOVERY_AUTHN_CODES.name());
        }
    }
}
