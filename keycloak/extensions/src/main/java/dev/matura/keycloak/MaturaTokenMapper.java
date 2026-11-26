// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import jakarta.ws.rs.core.MultivaluedMap;
import jakarta.ws.rs.core.Response;
import org.keycloak.OAuthErrorException;
import org.keycloak.http.HttpRequest;
import org.keycloak.models.AuthenticatedClientSessionModel;
import org.keycloak.models.ClientSessionContext;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.ProtocolMapperModel;
import org.keycloak.models.UserModel;
import org.keycloak.models.UserSessionModel;
import org.keycloak.protocol.oidc.mappers.AbstractOIDCProtocolMapper;
import org.keycloak.protocol.oidc.mappers.OIDCAccessTokenMapper;
import org.keycloak.provider.ProviderConfigProperty;
import org.keycloak.representations.AccessToken;
import org.keycloak.services.ErrorResponseException;

import java.util.List;
import java.util.Map;

/**
 * Adds tid, tenant, wid, troles, roles, perms (or perms_ref), ver and pmode to access tokens, from maturad
 * (technical specification §6). The tenant comes from the parameter {@code matura_tenant} (slug or id) of the token
 * request (a code exchange or a refresh), else of the authorisation request, else it is the one the user used last;
 * the workspace comes from {@code matura_workspace} of the authorisation request. A user outside the tenant, or a
 * tenant that has not enabled the app, gets {@code access_denied} with the reason as description.
 *
 * <p>On an agent's client (TS15) it also sends the audience the request asked for ({@code matura_app},
 * {@code audience} or {@code resource} parameter), and maturad answers with the agent's tenant, the app's client id
 * as audience, {@code kind}, and for a person's token issued to the agent (token exchange) {@code act} and the
 * permissions both have.
 */
public class MaturaTokenMapper extends AbstractOIDCProtocolMapper implements OIDCAccessTokenMapper {

    public static final String ID = "matura-token-mapper";
    static final String TENANT_NOTE = "client_request_param_matura_tenant";
    static final String WORKSPACE_NOTE = "client_request_param_matura_workspace";
    /** Client-session notes, one per organisation: the workspace its tokens were last asked for. */
    static final String WORKSPACE_OF_NOTE = "matura.workspace:";
    /** User-session note: when the mapper last issued a token in the session (Unix ms), for idle timeouts. */
    static final String LAST_USE_NOTE = "matura.last_token";

    private static volatile MaturaClient client;

    static MaturaClient client() {
        MaturaClient c = client;
        if (c == null) {
            synchronized (MaturaTokenMapper.class) {
                if (client == null) {
                    client = MaturaClient.fromEnv();
                }
                c = client;
            }
        }
        return c;
    }

    @Override public String getId() { return ID; }
    @Override public String getDisplayType() { return "Matura tenant and permissions"; }
    @Override public String getDisplayCategory() { return TOKEN_MAPPER_CATEGORY; }
    @Override public String getHelpText() {
        return "Adds the Matura tenant, workspace, roles and permissions for this app to the access token.";
    }
    @Override public List<ProviderConfigProperty> getConfigProperties() { return List.of(); }

    @Override
    public AccessToken transformAccessToken(AccessToken token, ProtocolMapperModel mappingModel, KeycloakSession session,
                                            UserSessionModel userSession, ClientSessionContext clientSessionCtx) {
        AuthenticatedClientSessionModel cs = clientSessionCtx.getClientSession();
        UserModel user = userSession.getUser();
        String name = String.join(" ", nz(user.getFirstName()), nz(user.getLastName())).trim();
        long lastUse = parseLong(userSession.getNote(LAST_USE_NOTE));
        // The organisation this token request names wins over the one the client session remembers, which another
        // authorisation request in the same sign-in session (a second tab) may have replaced.
        String asked = requestedTenant(session);
        String tenant = asked == null ? cs.getNote(TENANT_NOTE) : asked;
        // a workspace belongs to one organisation: with one named here, only the workspace remembered for it
        String workspace = asked == null ? cs.getNote(WORKSPACE_NOTE) : cs.getNote(WORKSPACE_OF_NOTE + asked);
        MaturaClient.Request req = new MaturaClient.Request(user.getId(), user.getEmail(), user.isEmailVerified(), name,
                user.getFirstAttribute("locale"), cs.getClient().getClientId(), tenant,
                workspace, userSession.getStarted() * 1000L, lastUse, requestedAudience(session));
        MaturaClient.Answer answer;
        try {
            answer = client().tokenContext(req);
        } catch (Exception e) {
            // fail closed: no token without Matura's say
            throw new ErrorResponseException(OAuthErrorException.TEMPORARILY_UNAVAILABLE,
                    "matura_unavailable", Response.Status.SERVICE_UNAVAILABLE);
        }
        if (answer.refused()) {
            if ("session_expired".equals(answer.refusal())) {
                // the tenant's session limits are over: end the SSO session so the next sign-in asks again
                session.sessions().removeUserSession(session.getContext().getRealm(), userSession);
            }
            throw new ErrorResponseException(OAuthErrorException.ACCESS_DENIED, answer.refusal(), Response.Status.FORBIDDEN);
        }
        userSession.setNote(LAST_USE_NOTE, Long.toString(System.currentTimeMillis()));
        remember(cs, asked, workspace, answer.claims());
        MaturaClaims.apply(token, answer.claims());
        return token;
    }

    /**
     * After a token is issued (never after a refusal, so a refused switch changes nothing): an organisation named by
     * the token request becomes the client session's, so later refreshes without the parameter stay in it, and the
     * workspace used is remembered for that organisation.
     */
    private static void remember(AuthenticatedClientSessionModel cs, String asked, String workspace,
                                 Map<String, Object> claims) {
        if (!(claims.get("tid") instanceof String tid)) {
            return;
        }
        if (asked != null) {
            cs.setNote(TENANT_NOTE, tid);
            if (workspace == null) {
                cs.removeNote(WORKSPACE_NOTE);
            } else {
                cs.setNote(WORKSPACE_NOTE, workspace);
            }
        }
        if (workspace != null) {
            cs.setNote(WORKSPACE_OF_NOTE + tid, workspace);
            if (claims.get("tenant") instanceof String slug) {
                cs.setNote(WORKSPACE_OF_NOTE + slug, workspace);
            }
        }
    }

    /**
     * The {@code matura_tenant} form parameter of a code exchange or refresh at the token endpoint; null otherwise,
     * so that no other endpoint that runs mappers can move a session to another organisation.
     */
    static String requestedTenant(KeycloakSession session) {
        try {
            HttpRequest req = session.getContext().getHttpRequest();
            if (req == null || !"POST".equals(req.getHttpMethod())) {
                return null;
            }
            return tokenRequestTenant(session.getContext().getUri().getPath(), req.getDecodedFormParameters());
        } catch (RuntimeException e) {
            return null;
        }
    }

    static final String TOKEN_PATH = "/protocol/openid-connect/token";

    static String tokenRequestTenant(String path, Map<String, List<String>> form) {
        if (path == null || !path.endsWith(TOKEN_PATH) || form == null) {
            return null;
        }
        String grant = first(form, "grant_type");
        if (!"authorization_code".equals(grant) && !"refresh_token".equals(grant)) {
            return null;
        }
        return first(form, "matura_tenant");
    }

    private static String first(Map<String, List<String>> form, String name) {
        List<String> v = form.get(name);
        return v == null || v.isEmpty() || v.get(0) == null || v.get(0).isBlank() ? null : v.get(0).trim();
    }

    /** Audience parameters an agent's client may send: Matura's own, RFC 8693's and RFC 8707's (in that order). */
    static final List<String> AUDIENCE_PARAMS = List.of("matura_app", "audience", "resource");

    /** The audience the token request asked for, from its form parameters; null outside the token endpoint. */
    static String requestedAudience(KeycloakSession session) {
        try {
            HttpRequest req = session.getContext().getHttpRequest();
            if (req == null || !"POST".equals(req.getHttpMethod())) {
                return null;
            }
            MultivaluedMap<String, String> form = req.getDecodedFormParameters();
            return form == null ? null : firstAudience(form);
        } catch (RuntimeException e) {
            return null;
        }
    }

    static String firstAudience(Map<String, List<String>> form) {
        for (String name : AUDIENCE_PARAMS) {
            String v = first(form, name);
            if (v != null) {
                return v;
            }
        }
        return null;
    }

    private static long parseLong(String s) {
        try {
            return s == null ? 0 : Long.parseLong(s);
        } catch (NumberFormatException e) {
            return 0;
        }
    }

    private static String nz(String s) { return s == null ? "" : s; }
}
