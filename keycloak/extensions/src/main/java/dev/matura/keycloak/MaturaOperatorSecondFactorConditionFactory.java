// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.keycloak.Config;
import org.keycloak.authentication.authenticators.conditional.ConditionalAuthenticator;
import org.keycloak.authentication.authenticators.conditional.ConditionalAuthenticatorFactory;
import org.keycloak.models.AuthenticationExecutionModel;
import org.keycloak.models.KeycloakSessionFactory;
import org.keycloak.provider.ProviderConfigProperty;

import java.util.List;

/** Registers {@link MaturaOperatorSecondFactorCondition} as {@code matura-operator-second-factor}. */
public class MaturaOperatorSecondFactorConditionFactory implements ConditionalAuthenticatorFactory {

    public static final String ID = "matura-operator-second-factor";

    @Override public String getId() { return ID; }
    @Override public String getDisplayType() { return "Condition - Matura operator second factor"; }
    @Override public String getHelpText() {
        return "True for holders of the role when the installation's operators need a second factor "
                + "(MATURA_OPERATOR_SECOND_FACTOR is not off); maturad unreachable counts as needed.";
    }
    @Override public boolean isConfigurable() { return true; }
    @Override public boolean isUserSetupAllowed() { return false; }
    @Override public AuthenticationExecutionModel.Requirement[] getRequirementChoices() {
        return new AuthenticationExecutionModel.Requirement[]{AuthenticationExecutionModel.Requirement.REQUIRED,
                AuthenticationExecutionModel.Requirement.DISABLED};
    }
    @Override public List<ProviderConfigProperty> getConfigProperties() {
        return List.of(new ProviderConfigProperty(MaturaOperatorSecondFactorCondition.ROLE, "User role",
                "The realm role whose holders give a second factor (the installation's operator role).",
                ProviderConfigProperty.ROLE_TYPE, null));
    }
    @Override public ConditionalAuthenticator getSingleton() { return MaturaOperatorSecondFactorCondition.SINGLETON; }

    @Override public void init(Config.Scope config) {}
    @Override public void postInit(KeycloakSessionFactory factory) {}
    @Override public void close() {}
}
