// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.keycloak.models.ClientModel;
import org.keycloak.models.ClientScopeModel;
import org.keycloak.models.ProtocolMapperModel;
import org.keycloak.models.RealmModel;

import java.net.URI;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Objects;
import java.util.Set;
import java.util.stream.Collectors;

/**
 * Outside MCP clients (docs/guide/mcp-clients.md): clients Keycloak made from a metadata document, at the first sign-in
 * request that named the document's https address as client id. What such a client may be is set here and not by its
 * document, each time Keycloak reads the document, and once more in every sign-in to it ({@link MaturaOutsideClient}).
 */
final class OutsideClients {

    /** The attribute Keycloak keeps on a client made from a document: when to read the document again. */
    static final String DOCUMENT_ATTRIBUTE = "cimd.cache.expiry.time.in.sec";
    static final String PREFIX = "https://";
    static final String MAPPER_NAME = "matura";

    private static final String OIDC = "openid-connect";
    private static final Set<String> LOOPBACK = Set.of("localhost", "127.0.0.1", "[::1]");
    /** The grants beside the authorisation code that a document could ask for, and PKCE with S256 for every sign-in. */
    static final Map<String, String> ATTRIBUTES = Map.of(
            "pkce.code.challenge.method", "S256",
            "oauth2.device.authorization.grant.enabled", "false",
            "oidc.ciba.grant.enabled", "false",
            "standard.token.exchange.enabled", "false",
            "oauth2.jwt.authorization.grant.enabled", "false");

    private OutsideClients() {}

    static boolean is(ClientModel client) {
        return client != null && isOutsideId(client.getClientId()) && client.getAttribute(DOCUMENT_ATTRIBUTE) != null;
    }

    static boolean isOutsideId(String clientId) {
        return clientId != null && clientId.startsWith(PREFIX);
    }

    /** Whether the address is on the person's own computer, where any program may answer. */
    static boolean loopback(String redirectUri) {
        URI uri = parse(redirectUri);
        return uri != null && uri.getHost() != null && LOOPBACK.contains(uri.getHost());
    }

    /** Whether a client may send people back there: https, or http on the person's own computer; never a pattern. */
    static boolean allowedRedirect(String redirectUri) {
        URI uri = parse(redirectUri);
        return uri != null && uri.getHost() != null && uri.getRawUserInfo() == null && !redirectUri.contains("*")
                && ("https".equals(uri.getScheme()) || ("http".equals(uri.getScheme()) && loopback(redirectUri)));
    }

    static String host(String address) {
        URI uri = parse(address);
        return uri == null || uri.getHost() == null ? "" : uri.getHost();
    }

    private static URI parse(String address) {
        try {
            return address == null ? null : URI.create(address);
        } catch (IllegalArgumentException e) {
            return null;
        }
    }

    /**
     * Sets what an outside client may be, whatever its document says: the authorisation code with PKCE and nothing else,
     * the realm's usual scopes, no page of Keycloak's own (Matura asks the person), and Matura's token mapper, which asks
     * maturad at every token. Writes only what differs.
     */
    static void narrow(RealmModel realm, ClientModel client) {
        if (!client.isStandardFlowEnabled()) client.setStandardFlowEnabled(true);
        if (client.isImplicitFlowEnabled()) client.setImplicitFlowEnabled(false);
        if (client.isDirectAccessGrantsEnabled()) client.setDirectAccessGrantsEnabled(false);
        if (client.isServiceAccountsEnabled()) client.setServiceAccountsEnabled(false);
        if (client.isFullScopeAllowed()) client.setFullScopeAllowed(false);
        if (client.isConsentRequired()) client.setConsentRequired(false);
        ATTRIBUTES.forEach((name, value) -> {
            if (!value.equals(client.getAttribute(name))) client.setAttribute(name, value);
        });
        // Keycloak lets a document name loopback addresses, for redirects; its keys are never fetched from one
        if (loopback(client.getAttribute("jwks.url"))) client.removeAttribute("jwks.url");
        Set<String> redirects = client.getRedirectUris();
        Set<String> allowed = redirects.stream().filter(OutsideClients::allowedRedirect).collect(Collectors.toSet());
        if (!allowed.equals(redirects)) client.setRedirectUris(allowed);
        scopes(realm, client, true);
        scopes(realm, client, false);
        mapper(client);
    }

    private static void scopes(RealmModel realm, ClientModel client, boolean byDefault) {
        Map<String, ClientScopeModel> wanted = new LinkedHashMap<>();
        realm.getDefaultClientScopesStream(byDefault).filter(s -> OIDC.equals(s.getProtocol()))
                .forEach(s -> wanted.put(s.getName(), s));
        Map<String, ClientScopeModel> has = Map.copyOf(client.getClientScopes(byDefault));
        has.forEach((name, scope) -> {
            if (!wanted.containsKey(name)) client.removeClientScope(scope);
        });
        wanted.forEach((name, scope) -> {
            if (!has.containsKey(name)) client.addClientScope(scope, byDefault);
        });
    }

    private static void mapper(ClientModel client) {
        List<ProtocolMapperModel> mappers = client.getProtocolMappersStream().toList();
        for (ProtocolMapperModel m : mappers) {
            if (!MaturaTokenMapper.ID.equals(m.getProtocolMapper())) client.removeProtocolMapper(m);
        }
        if (mappers.stream().noneMatch(m -> Objects.equals(MaturaTokenMapper.ID, m.getProtocolMapper()))) {
            ProtocolMapperModel m = new ProtocolMapperModel();
            m.setName(MAPPER_NAME);
            m.setProtocol(OIDC);
            m.setProtocolMapper(MaturaTokenMapper.ID);
            m.setConfig(new LinkedHashMap<>());
            client.addProtocolMapper(m);
        }
    }

    /** The two forms of one address: some programs add a slash to one without a path. */
    static boolean sameResource(String a, String b) {
        return bare(a).equals(bare(b));
    }

    private static String bare(String resource) {
        return resource.endsWith("/") ? resource.substring(0, resource.length() - 1) : resource;
    }
}
