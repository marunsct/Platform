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

/** Registers {@link MaturaSocialAuthenticator} as {@code matura-social}. */
public class MaturaSocialAuthenticatorFactory implements AuthenticatorFactory {

    public static final String ID = "matura-social";

    @Override public String getId() { return ID; }
    @Override public String getDisplayType() { return "Matura social first sign-in"; }
    @Override public String getReferenceCategory() { return "matura-social"; }
    @Override public String getHelpText() {
        return "Asks Matura whether a first sign-in with Google or GitHub may make or link an account: never to an "
                + "account whose address was never confirmed.";
    }
    @Override public boolean isConfigurable() { return false; }
    @Override public boolean isUserSetupAllowed() { return false; }
    @Override public AuthenticationExecutionModel.Requirement[] getRequirementChoices() {
        return new AuthenticationExecutionModel.Requirement[]{AuthenticationExecutionModel.Requirement.REQUIRED,
                AuthenticationExecutionModel.Requirement.DISABLED};
    }
    @Override public List<ProviderConfigProperty> getConfigProperties() { return List.of(); }
    @Override public Authenticator create(KeycloakSession session) { return new MaturaSocialAuthenticator(); }
    @Override public void init(Config.Scope config) {}
    @Override public void postInit(KeycloakSessionFactory factory) {}
    @Override public void close() {}
}
