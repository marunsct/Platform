// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.junit.jupiter.api.Test;

import java.util.List;
import java.util.Map;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNull;

class MaturaTokenMapperTest {

    private static final String TOKEN = "/realms/matura/protocol/openid-connect/token";

    private static Map<String, List<String>> form(String grant, String tenant) {
        return Map.of("grant_type", List.of(grant), "matura_tenant", List.of(tenant));
    }

    @Test
    void aRefreshOrCodeExchangeMayNameTheOrganisation() {
        assertEquals("globex", MaturaTokenMapper.tokenRequestTenant(TOKEN, form("refresh_token", "globex")));
        assertEquals("globex", MaturaTokenMapper.tokenRequestTenant(TOKEN, form("authorization_code", " globex ")));
        assertEquals("@last", MaturaTokenMapper.tokenRequestTenant(TOKEN, form("refresh_token", "@last")));
    }

    @Test
    void theSessionsLevelIsTheHighestItReached() {
        assertEquals(-1, MaturaTokenMapper.level(null, null, null));
        assertEquals(1, MaturaTokenMapper.level("1", "{\"1\":1700000000}", null));
        assertEquals(0, MaturaTokenMapper.level("0", "", null));
        // another client of the session stepped up
        assertEquals(2, MaturaTokenMapper.level("1", "{\"1\":1700000000,\"2\":1700000100}", null));
        assertEquals(2, MaturaTokenMapper.level("2", null, null));
        assertEquals(2, MaturaTokenMapper.level("-1", null, "true"));
        assertEquals(-1, MaturaTokenMapper.level("x", "not json", "false"));
    }

    @Test
    void nothingElseMay() {
        assertNull(MaturaTokenMapper.tokenRequestTenant(TOKEN, form("refresh_token", " ")));
        assertNull(MaturaTokenMapper.tokenRequestTenant(TOKEN, Map.of("grant_type", List.of("refresh_token"))));
        assertNull(MaturaTokenMapper.tokenRequestTenant(TOKEN, Map.of("matura_tenant", List.of("globex"))));
        assertNull(MaturaTokenMapper.tokenRequestTenant(TOKEN, form("password", "globex")));
        assertNull(MaturaTokenMapper.tokenRequestTenant(TOKEN + "/introspect", form("refresh_token", "globex")));
        assertNull(MaturaTokenMapper.tokenRequestTenant("/realms/matura/protocol/openid-connect/userinfo",
                form("refresh_token", "globex")));
    }
}
