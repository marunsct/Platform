// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.junit.jupiter.api.Test;
import org.keycloak.models.ClientModel;
import org.keycloak.models.ClientScopeModel;
import org.keycloak.models.ProtocolMapperModel;
import org.keycloak.models.RealmModel;
import org.keycloak.protocol.oidc.representations.OIDCConfigurationRepresentation;
import org.keycloak.representations.idm.ClientPoliciesRepresentation;
import org.keycloak.representations.idm.ClientPolicyConditionRepresentation;
import org.keycloak.representations.idm.ClientPolicyRepresentation;

import java.lang.reflect.Proxy;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.function.BiFunction;
import java.util.stream.Stream;

import static org.junit.jupiter.api.Assertions.*;

class OutsideClientsTest {

    private static final String ID = "https://claude.example.test/client.json";

    @SuppressWarnings("unchecked")
    private static <T> T answering(Class<T> type, BiFunction<String, Object[], Object> answer) {
        return (T) Proxy.newProxyInstance(type.getClassLoader(), new Class<?>[] {type},
                (proxy, method, args) -> answer.apply(method.getName(), args));
    }

    private static ClientScopeModel scope(String name) {
        return answering(ClientScopeModel.class, (method, args) -> switch (method) {
            case "getName" -> name;
            case "getProtocol" -> "openid-connect";
            default -> null;
        });
    }

    /** A client as a document that asks for everything would make it; writes are kept, and counted. */
    private static final class Greedy {
        final Map<String, Boolean> flags = new HashMap<>(Map.of("StandardFlowEnabled", false, "ImplicitFlowEnabled", true,
                "DirectAccessGrantsEnabled", true, "ServiceAccountsEnabled", true, "FullScopeAllowed", true,
                "ConsentRequired", true));
        final Map<String, String> attributes = new HashMap<>(Map.of(OutsideClients.DOCUMENT_ATTRIBUTE, "1",
                "oauth2.device.authorization.grant.enabled", "true", "jwks.url", "https://localhost/keys"));
        final Map<String, ClientScopeModel> optional = new LinkedHashMap<>(Map.of("admin", scope("admin")));
        final Map<String, ClientScopeModel> byDefault = new LinkedHashMap<>();
        final List<ProtocolMapperModel> mappers = new ArrayList<>();
        Set<String> redirects = Set.of("https://claude.example.test/cb", "https://claude.example.test/*",
                "http://localhost:3000/cb", "http://claude.example.test/cb", "app://claude.example.test/cb");
        int writes;

        final ClientModel model = answering(ClientModel.class, (method, args) -> {
            if (method.startsWith("is") && flags.containsKey(method.substring(2))) {
                return flags.get(method.substring(2));
            }
            if (method.startsWith("set") || method.startsWith("add") || method.startsWith("remove")) {
                writes++;
            }
            if (method.startsWith("set") && flags.containsKey(method.substring(3))) {
                return flags.put(method.substring(3), (Boolean) args[0]);
            }
            switch (method) {
                case "getClientId": return ID;
                case "getAttribute": return attributes.get((String) args[0]);
                case "setAttribute": return attributes.put((String) args[0], (String) args[1]);
                case "removeAttribute": return attributes.remove((String) args[0]);
                case "getRedirectUris": return redirects;
                case "setRedirectUris": redirects = Set.copyOf(asStrings(args[0])); return null;
                case "getClientScopes": return (Boolean) args[0] ? byDefault : optional;
                case "addClientScope":
                    return ((Boolean) args[1] ? byDefault : optional).put(((ClientScopeModel) args[0]).getName(),
                            (ClientScopeModel) args[0]);
                case "removeClientScope": return optional.remove(((ClientScopeModel) args[0]).getName());
                case "getProtocolMappersStream": return mappers.stream();
                case "addProtocolMapper": mappers.add((ProtocolMapperModel) args[0]); return args[0];
                default: return null;
            }
        });

        @SuppressWarnings("unchecked")
        private static Set<String> asStrings(Object set) { return (Set<String>) set; }
    }

    @Test
    void theDocumentDoesNotDecideWhatTheClientMayBe() {
        RealmModel realm = answering(RealmModel.class, (method, args) -> "getDefaultClientScopesStream".equals(method)
                ? Stream.of(scope((Boolean) args[0] ? "basic" : "offline_access")) : null);
        Greedy client = new Greedy();
        assertTrue(OutsideClients.is(client.model));
        OutsideClients.narrow(realm, client.model);
        assertEquals(Map.of("StandardFlowEnabled", true, "ImplicitFlowEnabled", false, "DirectAccessGrantsEnabled", false,
                "ServiceAccountsEnabled", false, "FullScopeAllowed", false, "ConsentRequired", false), client.flags);
        OutsideClients.ATTRIBUTES.forEach((name, value) -> assertEquals(value, client.attributes.get(name), name));
        assertFalse(client.attributes.containsKey("jwks.url"));
        assertEquals(Set.of("https://claude.example.test/cb", "http://localhost:3000/cb"), client.redirects);
        assertEquals(Set.of("basic"), client.byDefault.keySet());
        assertEquals(Set.of("offline_access"), client.optional.keySet());
        assertEquals(List.of(MaturaTokenMapper.ID), client.mappers.stream().map(ProtocolMapperModel::getProtocolMapper).toList());
        // every sign-in does this: what is right already is not written again
        client.writes = 0;
        OutsideClients.narrow(realm, client.model);
        assertEquals(0, client.writes);
    }

    @Test
    void onlyAClientMadeFromADocumentIsOutside() {
        assertFalse(OutsideClients.is(null));
        for (String id : List.of("notes", "http://claude.example.test/c.json", "agent-0123456789ab")) {
            assertFalse(OutsideClients.is(answering(ClientModel.class, (method, args) ->
                    "getClientId".equals(method) ? id : "getAttribute".equals(method) ? "1" : null)), id);
        }
        // one an operator made by hand under an https address
        assertFalse(OutsideClients.is(answering(ClientModel.class, (method, args) ->
                "getClientId".equals(method) ? ID : null)));
    }

    @Test
    void addresses() {
        for (String yes : List.of("http://localhost:1/cb", "http://127.0.0.1/cb", "http://[::1]:33418/cb")) {
            assertTrue(OutsideClients.loopback(yes), yes);
            assertTrue(OutsideClients.allowedRedirect(yes), yes);
        }
        for (String no : List.of("https://localhost.evil.test/cb", "https://evil.test/localhost", "nonsense", "")) {
            assertFalse(OutsideClients.loopback(no), no);
        }
        assertFalse(OutsideClients.loopback(null));
        for (String no : List.of("javascript:alert(1)", "http://evil.test/cb", "https://a@evil.test/cb", "/cb", "app:/cb")) {
            assertFalse(OutsideClients.allowedRedirect(no), no);
        }
        assertTrue(OutsideClients.sameResource("https://a.test", "https://a.test/"));
        assertFalse(OutsideClients.sameResource("https://a.test/mcp", "https://a.test"));
    }

    @Test
    void theSignInGoesOnOnlyOnMaturadsWord() {
        assertTrue(MaturaOutsideClient.present(new MaturaClient.Answer(Map.of("consent", "present"), null, null)));
        assertFalse(MaturaOutsideClient.present(new MaturaClient.Answer(Map.of("consent", "needed"), null, null)));
        assertFalse(MaturaOutsideClient.present(new MaturaClient.Answer(Map.of(), "outside_clients_off", "")));
        assertFalse(MaturaOutsideClient.present(null)); // maturad did not answer
        List<Map<String, Object>> two = List.of(Map.of("id", "a"), Map.of("id", "b"));
        assertNull(MaturaOutsideClient.organisation(two, null));
        assertNull(MaturaOutsideClient.organisation(two, "c"));
        assertEquals(two.get(1), MaturaOutsideClient.organisation(two, "b"));
        assertEquals(two.get(0), MaturaOutsideClient.organisation(two.subList(0, 1), null));
        assertEquals(0, MaturaOutsideClient.days("ever"));
        assertEquals(0, MaturaOutsideClient.days(null));
    }

    @Test
    void metadataSaysOnlyWhatTheRealmAccepts() {
        OIDCConfigurationRepresentation rep = new OIDCConfigurationRepresentation();
        rep.setClientIdMetadataDocumentSupported(true);
        rep.setTokenEndpointAuthMethodsSupported(List.of("private_key_jwt", "none"));
        MaturaMetadataFactory.withoutDocuments(rep);
        assertNull(rep.getClientIdMetadataDocumentSupported());
        assertEquals(List.of("private_key_jwt"), rep.getTokenEndpointAuthMethodsSupported());

        ClientPolicyConditionRepresentation condition = new ClientPolicyConditionRepresentation();
        condition.setConditionProviderId(MaturaMetadataFactory.CONDITION);
        ClientPolicyRepresentation policy = new ClientPolicyRepresentation();
        policy.setConditions(List.of(condition));
        ClientPoliciesRepresentation policies = new ClientPoliciesRepresentation();
        assertFalse(MaturaMetadataFactory.acceptsDocuments(policies));
        policies.setPolicies(List.of(policy));
        assertFalse(MaturaMetadataFactory.acceptsDocuments(policies));
        policy.setEnabled(true);
        assertTrue(MaturaMetadataFactory.acceptsDocuments(policies));
    }
}
