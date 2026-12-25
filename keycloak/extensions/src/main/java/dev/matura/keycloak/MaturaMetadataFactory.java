// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.keycloak.Config;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.KeycloakSessionFactory;
import org.keycloak.protocol.oidc.representations.OIDCConfigurationRepresentation;
import org.keycloak.representations.idm.ClientPoliciesRepresentation;
import org.keycloak.services.clientpolicy.ClientPolicyException;
import org.keycloak.wellknown.WellKnownProvider;
import org.keycloak.wellknown.WellKnownProviderFactory;

import java.util.List;

/**
 * Keycloak's own server metadata, less the support for client metadata documents in a realm that accepts none. Keycloak
 * announces that support for every realm once the feature is in the image; a program that reads it sends people to a
 * sign-in that can only fail, instead of saying that it needs a client id.
 */
public abstract class MaturaMetadataFactory implements WellKnownProviderFactory {

    /** The client-policy condition that lets metadata documents in. */
    static final String CONDITION = "client-id-uri";

    private final String alias;

    MaturaMetadataFactory(String alias) {
        this.alias = alias;
    }

    @Override
    public WellKnownProvider create(KeycloakSession session) {
        return new WellKnownProvider() {
            @Override
            public Object getConfig() {
                Object config = session.getProvider(WellKnownProvider.class, alias).getConfig();
                if (config instanceof OIDCConfigurationRepresentation rep && !acceptsDocuments(session)) {
                    withoutDocuments(rep);
                }
                return config;
            }

            @Override public void close() {}
        };
    }

    static void withoutDocuments(OIDCConfigurationRepresentation rep) {
        if (!Boolean.TRUE.equals(rep.getClientIdMetadataDocumentSupported())) {
            return;
        }
        rep.setClientIdMetadataDocumentSupported(null);
        List<String> methods = rep.getTokenEndpointAuthMethodsSupported();
        if (methods != null) { // Keycloak adds "none" with the feature only
            rep.setTokenEndpointAuthMethodsSupported(methods.stream().filter(m -> !"none".equals(m)).toList());
        }
    }

    private static boolean acceptsDocuments(KeycloakSession session) {
        try {
            return acceptsDocuments(session.clientPolicy().getClientPolicies(session.getContext().getRealm(), false));
        } catch (ClientPolicyException e) {
            return false;
        }
    }

    static boolean acceptsDocuments(ClientPoliciesRepresentation policies) {
        return policies != null && policies.getPolicies() != null && policies.getPolicies().stream()
                .anyMatch(p -> Boolean.TRUE.equals(p.isEnabled()) && p.getConditions() != null && p.getConditions().stream()
                        .anyMatch(c -> CONDITION.equals(c.getConditionProviderId())));
    }

    @Override public String getId() { return "matura-" + alias; }
    @Override public String getAlias() { return alias; }
    @Override public int getPriority() { return 1; } // the lowest wins; Keycloak's own have 100
    @Override public void init(Config.Scope config) {}
    @Override public void postInit(KeycloakSessionFactory factory) {}
    @Override public void close() {}
}
