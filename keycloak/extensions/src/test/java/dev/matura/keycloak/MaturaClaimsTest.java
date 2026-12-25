// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.junit.jupiter.api.Test;
import org.keycloak.representations.AccessToken;

import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import java.util.Map;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNull;

class MaturaClaimsTest {

    private static final String FIRST = "agent-3f9c2a1b7d4e";
    private static final String SECOND = "agent-000000000002";

    private static List<String> audience(Map<String, Object> claims) {
        AccessToken token = new AccessToken();
        MaturaClaims.apply(token, claims);
        return token.getAudience() == null ? null : List.of(token.getAudience());
    }

    @Test
    void theAgentsThatMayExchangeATokenAreAddedToItsAudience() {
        assertEquals(List.of("notes", FIRST, SECOND),
                audience(Map.of("aud", "notes", "aud_also", List.of(FIRST, SECOND))));
    }

    @Test
    void anAudienceTheTokenHasStays() {
        AccessToken token = new AccessToken();
        token.addAudience("notes"); // an audience mapper made by hand
        token.addAudience(FIRST);
        MaturaClaims.apply(token, Map.of("aud_also", List.of(FIRST, SECOND)));
        assertEquals(List.of("notes", FIRST, SECOND), List.of(token.getAudience()));
    }

    @Test
    void nothingButAnAgentIsAdded() {
        List<Object> wrong = Arrays.asList("matura-api", "billing", "svc-3f9c2a1b7d4e", "agent-", "agent-3F9C2A1B7D4E",
                FIRST + "0", FIRST + "\n", " " + FIRST, "", 7, null, List.of(FIRST), SECOND);
        assertEquals(List.of("notes", SECOND), audience(Map.of("aud", "notes", "aud_also", wrong)));
        assertEquals(List.of("notes"), audience(Map.of("aud", "notes", "aud_also", FIRST)));
    }

    @Test
    void atMostTwentyAreAdded() {
        List<String> many = new ArrayList<>();
        for (int i = 0; i < 21; i++) {
            many.add(String.format("agent-%012x", i));
        }
        assertEquals(many.subList(0, 20), audience(Map.of("aud_also", many)));
    }

    @Test
    void anAnswerWithoutAgentsIsAsBefore() {
        assertEquals(List.of("notes"), audience(Map.of("aud", "notes")));
        assertNull(audience(Map.of()));
    }

    @Test
    void whatNamesTheAgentsIsNoClaimOfItsOwn() {
        AccessToken token = new AccessToken();
        MaturaClaims.apply(token, Map.of("aud_also", List.of(FIRST), "aud_left_out", true));
        assertNull(token.getOtherClaims().get("aud_also"));
        assertNull(token.getOtherClaims().get("aud_left_out"));
    }
}
