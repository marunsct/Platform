// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.jboss.logging.Logger;
import org.keycloak.authentication.AuthenticationFlowContext;
import org.keycloak.authentication.authenticators.conditional.ConditionalAuthenticator;
import org.keycloak.models.AuthenticatorConfigModel;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.RealmModel;
import org.keycloak.models.RoleModel;
import org.keycloak.models.UserModel;
import org.keycloak.models.utils.KeycloakModelUtils;

import java.util.concurrent.Callable;

/**
 * A condition that is true when the user holds the role its setting names ({@code condUserRole}, as Keycloak's own
 * {@code conditional-user-role} has it) <em>and</em> maturad says the installation's operators need a second factor
 * ({@code MATURA_OPERATOR_SECOND_FACTOR} is not {@code off}). It gates the sub-flow that asks an operator who signed in
 * through an organisation's identity provider for a second factor of Matura's (realm flow {@code matura sso operator}),
 * which has no sign-in policy step to ask maturad. If maturad cannot be reached, or answers anything but {@code off},
 * the condition holds for the role's holders: the safe side.
 */
public class MaturaOperatorSecondFactorCondition implements ConditionalAuthenticator {

    static final MaturaOperatorSecondFactorCondition SINGLETON = new MaturaOperatorSecondFactorCondition();
    static final String ROLE = "condUserRole";

    private static final Logger LOG = Logger.getLogger(MaturaOperatorSecondFactorCondition.class);

    /** Whether the condition holds: the role's holder, unless maturad says off; a failure to ask counts as required. */
    static boolean matches(boolean holdsRole, Callable<Boolean> required) {
        if (!holdsRole) {
            return false;
        }
        try {
            return !Boolean.FALSE.equals(required.call());
        } catch (Exception e) {
            LOG.warnf("Matura: could not ask maturad whether operators need a second factor; asking for one: %s",
                    e.toString());
            return true;
        }
    }

    /** Whether the user holds the role the condition names; false when it names none or the realm lacks it. */
    static boolean holdsRole(AuthenticatorConfigModel config, RealmModel realm, UserModel user) {
        String name = config == null || config.getConfig() == null ? null : config.getConfig().get(ROLE);
        if (user == null || name == null || name.isBlank()) {
            return false;
        }
        RoleModel role = KeycloakModelUtils.getRoleFromString(realm, name.trim());
        if (role == null) {
            LOG.warnf("Matura: realm %s has no role %s, which a second-factor condition names", realm.getName(), name);
            return false;
        }
        return user.hasRole(role);
    }

    @Override
    public boolean matchCondition(AuthenticationFlowContext context) {
        boolean holder = holdsRole(context.getAuthenticatorConfig(), context.getRealm(), context.getUser());
        return matches(holder, () -> MaturaTokenMapper.client().operatorSecondFactorRequired());
    }

    @Override public void action(AuthenticationFlowContext context) {}
    @Override public boolean requiresUser() { return true; }
    @Override public void setRequiredActions(KeycloakSession session, RealmModel realm, UserModel user) {}
    @Override public void close() {}
}
