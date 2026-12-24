// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import jakarta.ws.rs.core.MultivaluedMap;
import org.jboss.logging.Logger;
import org.keycloak.Config;
import org.keycloak.authentication.FormAction;
import org.keycloak.authentication.FormActionFactory;
import org.keycloak.authentication.FormContext;
import org.keycloak.authentication.ValidationContext;
import org.keycloak.events.Errors;
import org.keycloak.forms.login.LoginFormsProvider;
import org.keycloak.models.AuthenticationExecutionModel;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.KeycloakSessionFactory;
import org.keycloak.models.RealmModel;
import org.keycloak.models.UserModel;
import org.keycloak.models.utils.FormMessage;
import org.keycloak.provider.ProviderConfigProperty;

import java.util.List;

/**
 * Registration form step {@code matura-sso-registration}: refuses sign-up with an address in a domain whose
 * organisation requires single sign-on, before an account with a password is made.
 */
public class MaturaSsoRegistration implements FormAction, FormActionFactory {

    public static final String ID = "matura-sso-registration";

    private static final RateLimitedLog FAILURES = new RateLimitedLog(Logger.getLogger(MaturaSsoRegistration.class));

    @Override
    public void validate(ValidationContext context) {
        MultivaluedMap<String, String> form = context.getHttpRequest().getDecodedFormParameters();
        String email = form.getFirst(UserModel.EMAIL);
        if (email == null || email.isBlank()) {
            context.success(); // the user creation step reports it
            return;
        }
        String refusal = null;
        try {
            MaturaClient.Answer answer = MaturaTokenMapper.client().signInPolicy(null, email.trim(), "registration");
            if (answer.refused()) {
                refusal = answer.detail();
            }
        } catch (Exception e) {
            FAILURES.failure("a sign-up was refused, because maturad could not be asked about it", e);
            refusal = "Sign-up is unavailable right now. Try again in a minute.";
        }
        if (refusal == null) {
            context.success();
            return;
        }
        context.error(Errors.NOT_ALLOWED);
        context.validationError(form, List.of(new FormMessage(UserModel.EMAIL, refusal)));
    }

    @Override public void buildPage(FormContext context, LoginFormsProvider form) {}
    @Override public void success(FormContext context) {}
    @Override public boolean requiresUser() { return false; }
    @Override public boolean configuredFor(KeycloakSession session, RealmModel realm, UserModel user) { return true; }
    @Override public void setRequiredActions(KeycloakSession session, RealmModel realm, UserModel user) {}

    @Override public String getId() { return ID; }
    @Override public String getDisplayType() { return "Matura single sign-on check"; }
    @Override public String getReferenceCategory() { return "matura-sso"; }
    @Override public String getHelpText() {
        return "Refuses sign-up for addresses whose organisation requires single sign-on.";
    }
    @Override public boolean isConfigurable() { return false; }
    @Override public boolean isUserSetupAllowed() { return false; }
    @Override public AuthenticationExecutionModel.Requirement[] getRequirementChoices() {
        return new AuthenticationExecutionModel.Requirement[]{AuthenticationExecutionModel.Requirement.REQUIRED,
                AuthenticationExecutionModel.Requirement.DISABLED};
    }
    @Override public List<ProviderConfigProperty> getConfigProperties() { return List.of(); }
    @Override public FormAction create(KeycloakSession session) { return this; }
    @Override public void init(Config.Scope config) {}
    @Override public void postInit(KeycloakSessionFactory factory) {}
    @Override public void close() {}
}
