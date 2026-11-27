// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.keycloak.Config;
import org.keycloak.authentication.Authenticator;
import org.keycloak.authentication.AuthenticatorFactory;
import org.keycloak.models.AuthenticationExecutionModel;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.KeycloakSessionFactory;
import org.keycloak.provider.ProviderConfigProperty;

import java.util.List;

/** Registers {@link MaturaSecondFactorAuthenticator} as {@code matura-second-factor}. */
public class MaturaSecondFactorAuthenticatorFactory implements AuthenticatorFactory {

    public static final String ID = "matura-second-factor";
    private String enrolAction;

    @Override public String getId() { return ID; }
    @Override public String getDisplayType() { return "Matura second factor enrolment"; }
    @Override public String getReferenceCategory() { return "mfa"; }
    @Override public String getHelpText() {
        return "Enrols a second factor for users who have none and prompts for recovery codes (level-2 sub-flow).";
    }
    @Override public boolean isConfigurable() { return false; }
    @Override public boolean isUserSetupAllowed() { return false; }
    @Override public AuthenticationExecutionModel.Requirement[] getRequirementChoices() {
        return new AuthenticationExecutionModel.Requirement[]{AuthenticationExecutionModel.Requirement.REQUIRED,
                AuthenticationExecutionModel.Requirement.DISABLED};
    }
    @Override public List<ProviderConfigProperty> getConfigProperties() { return List.of(); }

    @Override public Authenticator create(KeycloakSession session) { return new MaturaSecondFactorAuthenticator(enrolAction); }

    /** SPI option {@code --spi-authenticator--matura-second-factor--enrol-action}: e.g. webauthn-register. */
    @Override public void init(Config.Scope config) { enrolAction = EnrolOption.read(config); }
    @Override public void postInit(KeycloakSessionFactory factory) {
        SecondFactors.warnAtStartup(factory, ID, enrolAction);
    }
    @Override public void close() {}
}
