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

/** Registers {@link MaturaSignInPolicyAuthenticator} as {@code matura-sign-in-policy}. */
public class MaturaSignInPolicyAuthenticatorFactory implements AuthenticatorFactory {

    public static final String ID = "matura-sign-in-policy";
    @Override public String getId() { return ID; }
    @Override public String getDisplayType() { return "Matura sign-in policy"; }
    @Override public String getReferenceCategory() { return "matura-sign-in-policy"; }
    @Override public String getHelpText() {
        return "Refuses sign-ins a tenant's SSO-only setting forbids and requires a second factor where policy does.";
    }
    @Override public boolean isConfigurable() { return true; }
    @Override public boolean isUserSetupAllowed() { return false; }
    @Override public AuthenticationExecutionModel.Requirement[] getRequirementChoices() {
        return new AuthenticationExecutionModel.Requirement[]{AuthenticationExecutionModel.Requirement.REQUIRED,
                AuthenticationExecutionModel.Requirement.DISABLED};
    }
    @Override public List<ProviderConfigProperty> getConfigProperties() {
        ProviderConfigProperty method = new ProviderConfigProperty(MaturaSignInPolicyAuthenticator.METHOD, "Method",
                "Where this step runs.", ProviderConfigProperty.LIST_TYPE, "password");
        method.setOptions(List.of("password", "social", "reset", "direct_grant"));
        ProviderConfigProperty role = new ProviderConfigProperty(MaturaSignInPolicyAuthenticator.SECOND_FACTOR_ROLE,
                "Second factor for role", "Holders of this realm role need a second factor, whatever their "
                        + "organisations require (the installation's operator role). Empty: nobody for a role.",
                ProviderConfigProperty.STRING_TYPE, null);
        return List.of(method, role);
    }

    @Override public Authenticator create(KeycloakSession session) { return new MaturaSignInPolicyAuthenticator(); }

    @Override public void init(Config.Scope config) {}
    @Override public void postInit(KeycloakSessionFactory factory) {}
    @Override public void close() {}
}
