// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import jakarta.ws.rs.core.Response;
import org.jboss.logging.Logger;
import org.keycloak.authentication.AuthenticationFlowContext;
import org.keycloak.authentication.AuthenticationFlowError;
import org.keycloak.authentication.Authenticator;
import org.keycloak.authentication.authenticators.broker.util.SerializedBrokeredIdentityContext;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.RealmModel;
import org.keycloak.models.UserModel;
import org.keycloak.sessions.AuthenticationSessionModel;

import java.util.function.Supplier;

/**
 * The first step of a first sign-in with Google or GitHub (realm flow {@code matura social first login}, access
 * features §2.3), before Keycloak makes an account or links the social identity to one. It looks for the account the
 * identity would be linked to, which maturad cannot see, and asks maturad ({@code /internal/v1/social-login}) whether
 * the sign-in may go on: an account whose address was never confirmed is never linked (whoever registered it may know
 * its password), an address of an organisation with single sign-on only is refused, and where the realm takes no new
 * accounts only an invitation or a sign-up code ({@code matura_signup} in the authorisation request) lets one be made.
 * If maturad cannot be asked, the sign-in fails.
 */
public class MaturaSocialAuthenticator implements Authenticator {

    /** The client note Keycloak keeps the authorisation request's {@code matura_signup} parameter in. */
    static final String SIGNUP_NOTE = "client_request_param_matura_signup";

    private static final Logger LOG = Logger.getLogger(MaturaSocialAuthenticator.class);

    private final Supplier<MaturaClient> maturad;

    public MaturaSocialAuthenticator() {
        this(MaturaTokenMapper::client);
    }

    MaturaSocialAuthenticator(Supplier<MaturaClient> maturad) {
        this.maturad = maturad;
    }

    @Override
    public void authenticate(AuthenticationFlowContext context) {
        AuthenticationSessionModel auth = context.getAuthenticationSession();
        SerializedBrokeredIdentityContext ctx = MaturaSsoAuthenticator.brokered(auth);
        if (ctx == null) {
            context.failure(AuthenticationFlowError.IDENTITY_PROVIDER_ERROR);
            return;
        }
        RealmModel realm = context.getRealm();
        String email = blank(ctx.getEmail()) ? null : ctx.getEmail().trim();
        UserModel account = existing(context.getSession(), realm, email, ctx.getModelUsername());
        MaturaClient.Answer answer;
        try {
            answer = maturad.get().socialLogin(ctx.getIdentityProviderId(), email, account != null,
                    account != null && account.isEmailVerified(), realm.isRegistrationAllowed(),
                    auth.getClientNote(SIGNUP_NOTE));
        } catch (Exception e) {
            LOG.warnf("Matura: could not ask maturad about a first sign-in through %s: %s",
                    ctx.getIdentityProviderId(), e.toString());
            context.failure(AuthenticationFlowError.INTERNAL_ERROR, context.form()
                    .setError("Sign-in is unavailable right now. Try again in a minute.")
                    .createErrorPage(Response.Status.SERVICE_UNAVAILABLE));
            return;
        }
        if (answer.refused()) {
            String message = answer.detail() == null || answer.detail().equals("null")
                    ? "This account cannot sign in here." : answer.detail();
            LOG.infof("Matura: realm %s refused a first sign-in through %s: %s", realm.getName(),
                    ctx.getIdentityProviderId(), answer.refusal());
            context.failure(AuthenticationFlowError.ACCESS_DENIED, context.form().setError(message)
                    .createErrorPage(Response.Status.FORBIDDEN));
            return;
        }
        context.success();
    }

    /**
     * The account Keycloak's {@code idp-create-user-if-unique} would find and then offer to link: by the address,
     * else by the user name (the address, when the realm uses addresses as user names).
     */
    static UserModel existing(KeycloakSession session, RealmModel realm, String email, String assertedUsername) {
        UserModel account = email == null ? null : session.users().getUserByEmail(realm, email);
        if (account == null) {
            String username = realm.isRegistrationEmailAsUsername() ? email : assertedUsername;
            account = blank(username) ? null : session.users().getUserByUsername(realm, username);
        }
        return account;
    }

    private static boolean blank(String s) { return s == null || s.isBlank(); }

    @Override public void action(AuthenticationFlowContext context) { context.success(); }
    @Override public boolean requiresUser() { return false; }
    @Override public boolean configuredFor(KeycloakSession session, RealmModel realm, UserModel user) { return true; }
    @Override public void setRequiredActions(KeycloakSession session, RealmModel realm, UserModel user) {}
    @Override public void close() {}
}
