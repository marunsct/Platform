// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import jakarta.ws.rs.core.Response;
import org.jboss.logging.Logger;
import org.keycloak.authentication.AuthenticationFlowContext;
import org.keycloak.authentication.AuthenticationFlowError;
import org.keycloak.authentication.Authenticator;
import org.keycloak.authentication.authenticators.broker.AbstractIdpAuthenticator;
import org.keycloak.authentication.authenticators.broker.util.PostBrokerLoginConstants;
import org.keycloak.authentication.authenticators.broker.util.SerializedBrokeredIdentityContext;
import org.keycloak.models.AuthenticatorConfigModel;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.RealmModel;
import org.keycloak.models.RoleModel;
import org.keycloak.models.UserModel;
import org.keycloak.sessions.AuthenticationSessionModel;

import java.util.List;
import java.util.function.Supplier;
import java.util.stream.Stream;

/**
 * Guards sign-ins through a tenant's identity provider (TS13). In the first-login flow, before Keycloak creates or
 * links an account, it asks maturad whether the asserted email is in a domain the provider's tenant verified, so a
 * tenant's IdP can never take over someone else's address. In the post-login flow it asks again with the user id,
 * and maturad adds the user to the tenant if needed (just-in-time membership). When maturad asks for them, it then
 * passes on the groups the identity provider sent, which a mapper of the provider has put in a user attribute.
 *
 * <p>In the first-login flow it also looks at the account Keycloak is about to link, which maturad cannot see. An
 * account that holds the operator role is linked only when it already has a second factor: the tenant's identity
 * provider must not be what gets to set one up. An account that never verified its address may have been made by
 * someone who does not hold it, so it is not linked while anyone could sign in to it, or is half-way through doing so.
 * It is refused rather than cleared: removing its credentials would not end a sign-in that is already waiting for the
 * address to be verified, which the address's owner would then be asked to do.
 */
public class MaturaSsoAuthenticator implements Authenticator {

    /** The authenticator config key naming the role whose holders run the installation. */
    static final String OPERATOR_ROLE_KEY = "second_factor_role";
    /** The realm's config of the post-login flow's operator condition, which names the same role. */
    static final String OPERATOR_CONDITION_CONFIG = "matura sso operator role";
    static final String DEFAULT_OPERATOR_ROLE = "matura-operator";
    /** The user attribute that maturad's mapper on the identity provider fills at every sign-in. */
    static final String GROUPS_ATTRIBUTE = "matura_sso_groups";
    /** One more than maturad keeps, so that it sees when there were more. */
    private static final int MOST_GROUPS = 201;
    private static final int LONGEST_GROUP = 255;

    private static final Logger LOG = Logger.getLogger(MaturaSsoAuthenticator.class);
    private static final RateLimitedLog FAILURES = new RateLimitedLog(LOG);

    private final Supplier<MaturaClient> maturad;

    public MaturaSsoAuthenticator() {
        this(MaturaTokenMapper::client);
    }

    MaturaSsoAuthenticator(Supplier<MaturaClient> maturad) {
        this.maturad = maturad;
    }

    static SerializedBrokeredIdentityContext brokered(AuthenticationSessionModel authSession) {
        SerializedBrokeredIdentityContext ctx = SerializedBrokeredIdentityContext.readFromAuthenticationSession(
                authSession, PostBrokerLoginConstants.PBL_BROKERED_IDENTITY_CONTEXT);
        if (ctx == null) {
            ctx = SerializedBrokeredIdentityContext.readFromAuthenticationSession(
                    authSession, AbstractIdpAuthenticator.BROKERED_CONTEXT_NOTE);
        }
        return ctx;
    }

    @Override
    public void authenticate(AuthenticationFlowContext context) {
        SerializedBrokeredIdentityContext ctx = brokered(context.getAuthenticationSession());
        if (ctx == null) {
            context.failure(AuthenticationFlowError.IDENTITY_PROVIDER_ERROR);
            return;
        }
        UserModel user = context.getUser();
        String email = user != null && user.getEmail() != null ? user.getEmail() : ctx.getEmail();
        String name = String.join(" ", nz(ctx.getFirstName()), nz(ctx.getLastName())).trim();
        MaturaClient.Answer answer;
        try {
            if (user != null && ctx.getEmail() != null && !ctx.getEmail().equalsIgnoreCase(email)) {
                // the IdP now asserts another address than the account's: both must be in the tenant's domains
                MaturaClient.Answer first = maturad.get().ssoLogin(ctx.getIdentityProviderId(),
                        ctx.getEmail(), null, name);
                if (first.refused()) {
                    refuse(context, first);
                    return;
                }
            }
            answer = maturad.get().ssoLogin(ctx.getIdentityProviderId(), email,
                    user == null ? null : user.getId(), name);
            if (user != null && !answer.refused() && Boolean.TRUE.equals(answer.claims().get("groups"))
                    && !maturad.get().ssoGroups(ctx.getIdentityProviderId(), user.getId(), groups(user))) {
                LOG.warn("Matura: this maturad does not take groups from sign-in: roles stay as they were");
            }
        } catch (Exception e) {
            FAILURES.failure("a single sign-on was refused, because maturad could not be asked about it", e);
            context.failure(AuthenticationFlowError.INTERNAL_ERROR, context.form()
                    .setError("Sign-in is unavailable right now. Try again in a minute.")
                    .createErrorPage(Response.Status.SERVICE_UNAVAILABLE));
            return;
        }
        if (answer.refused()) {
            refuse(context, answer);
            return;
        }
        if (user == null && !mayLink(context, ctx)) {
            return;
        }
        context.success();
    }

    /**
     * First login: whether Keycloak may go on to link the identity to the account it would find, if there is one. It
     * looks the way {@code idp-create-user-if-unique} does: by the asserted address, else by the user name.
     *
     * @return whether the sign-in may go on; when not, it has been failed
     */
    private static boolean mayLink(AuthenticationFlowContext context, SerializedBrokeredIdentityContext ctx) {
        KeycloakSession session = context.getSession();
        RealmModel realm = context.getRealm();
        String email = ctx.getEmail();
        UserModel account = session.users().getUserByEmail(realm, email);
        if (account == null) {
            String username = realm.isRegistrationEmailAsUsername() ? email : ctx.getModelUsername();
            account = username == null ? null : session.users().getUserByUsername(realm, username);
        }
        if (account == null) {
            return true;
        }
        RoleModel role = realm.getRole(operatorRole(context));
        boolean operator = role != null && account.hasRole(role);
        if (operator && !SecondFactors.has(account)) {
            return deny(context, account, "This account runs this installation and has no second factor, so an "
                    + "organisation's identity provider cannot sign it in. Its holder signs in without it and sets "
                    + "one up first.");
        }
        if (!email.equalsIgnoreCase(account.getEmail())) {
            return deny(context, account, "Another account, with a different email address, already has this sign-in "
                    + "name. Ask your administrator.");
        }
        if (!account.isEmailVerified() && (operator || inUse(session, realm, account))) {
            return deny(context, account, "An account with this address exists but has not verified it, so this "
                    + "sign-in cannot use it. Ask your administrator to delete that account. Do not verify it unless "
                    + "you created it yourself.");
        }
        return true;
    }

    /**
     * Whether anyone can sign in to the account, or is signing up for it: it has a credential (here or in a user
     * directory) or an identity-provider link, or it is waiting for its address to be verified, which is where a
     * sign-up stops. An account an import or an administrator made and nobody has used has none of these.
     */
    private static boolean inUse(KeycloakSession session, RealmModel realm, UserModel account) {
        return account.getFederationLink() != null
                || account.credentialManager().getStoredCredentialsStream().findAny().isPresent()
                || session.users().getFederatedIdentitiesStream(realm, account).findAny().isPresent()
                || account.getRequiredActionsStream()
                        .anyMatch(UserModel.RequiredAction.VERIFY_EMAIL.name()::equals);
    }

    /** The operator role: this step's config, else the one the realm's operator condition names. */
    private static String operatorRole(AuthenticationFlowContext context) {
        String role = setting(context.getAuthenticatorConfig(), OPERATOR_ROLE_KEY);
        if (role == null) {
            role = setting(context.getRealm().getAuthenticatorConfigByAlias(OPERATOR_CONDITION_CONFIG),
                    "condUserRole");
        }
        return role == null ? DEFAULT_OPERATOR_ROLE : role;
    }

    private static String setting(AuthenticatorConfigModel config, String key) {
        String value = config == null || config.getConfig() == null ? null : config.getConfig().get(key);
        return value == null || value.isBlank() ? null : value.trim();
    }

    private static boolean deny(AuthenticationFlowContext context, UserModel account, String message) {
        LOG.warnf("Matura: realm %s refused to link user %s to an identity provider: %s",
                context.getRealm().getName(), account.getId(), message);
        context.failure(AuthenticationFlowError.ACCESS_DENIED, context.form().setError(message)
                .createErrorPage(Response.Status.FORBIDDEN));
        return false;
    }

    private static void refuse(AuthenticationFlowContext context, MaturaClient.Answer answer) {
        String message = answer.detail() == null || answer.detail().equals("null")
                ? "Your organisation's identity provider cannot sign in this account." : answer.detail();
        context.failure(AuthenticationFlowError.ACCESS_DENIED, context.form().setError(message)
                .createErrorPage(Response.Status.FORBIDDEN));
    }

    /** The groups of this sign-in: the same ones in the same order each time, when there are too many. */
    private static List<String> groups(UserModel user) {
        try (Stream<String> sent = user.getAttributeStream(GROUPS_ATTRIBUTE)) {
            return sent.filter(g -> g != null && g.codePointCount(0, g.length()) <= LONGEST_GROUP)
                    .sorted().limit(MOST_GROUPS).toList();
        }
    }

    private static String nz(String s) { return s == null ? "" : s; }

    @Override public void action(AuthenticationFlowContext context) { context.success(); }
    @Override public boolean requiresUser() { return false; }
    @Override public boolean configuredFor(KeycloakSession session, RealmModel realm, UserModel user) { return true; }
    @Override public void setRequiredActions(KeycloakSession session, RealmModel realm, UserModel user) {}
    @Override public void close() {}
}
