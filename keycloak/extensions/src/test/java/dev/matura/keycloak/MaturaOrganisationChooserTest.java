// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.junit.jupiter.api.Test;

import java.util.ArrayList;
import java.util.List;
import java.util.Map;

import static dev.matura.keycloak.MaturaOrganisationChooser.decide;
import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

class MaturaOrganisationChooserTest {

    private static Map<String, Object> org(String id, boolean selectable) {
        return Map.of("id", id, "selectable", selectable);
    }

    private static final MaturaClient.Choices SEVERAL = new MaturaClient.Choices("several",
            List.of(org("a", true), org("b", true), org("c", false)), "a");
    private static final MaturaClient.Choices ONE = new MaturaClient.Choices("one",
            List.of(org("a", true), org("c", false)), "a");
    private static final MaturaClient.Choices ONLY = new MaturaClient.Choices("one", List.of(org("a", true)), "a");
    private static final MaturaClient.Choices NONE = new MaturaClient.Choices("none",
            List.of(org("c", false), org("d", false)), null);
    private static final MaturaClient.Choices FIXED = new MaturaClient.Choices("fixed", List.of(), null);

    private static final MaturaOrganisationChooser.Decision PAGE = MaturaOrganisationChooser.Decision.PAGE;
    private static final MaturaOrganisationChooser.Decision LEAVE = MaturaOrganisationChooser.Decision.LEAVE;

    private static MaturaOrganisationChooser.Decision use(String t) {
        return MaturaOrganisationChooser.Decision.use(t);
    }

    @Test
    void anOrganisationNamedByTheRequestIsNeverAskedAbout() {
        for (String asked : List.of("a", "no-such-org", "@last")) {
            assertEquals(LEAVE, decide(asked, SEVERAL, null, false), asked);
            assertEquals(LEAVE, decide(asked, SEVERAL, "b", true), asked);
        }
    }

    @Test
    void nothingToChoose() {
        for (String asked : new String[]{null, "@choose"}) {
            assertEquals(LEAVE, decide(asked, FIXED, null, false));
            assertEquals(LEAVE, decide(asked, NONE, "c", false));
        }
        assertEquals(use("a"), decide(null, ONE, null, false));
        assertEquals(use("a"), decide(null, ONE, "c", true));
        assertEquals(use("a"), decide("@choose", ONLY, null, false));
    }

    @Test
    void severalAreAskedOncePerSession() {
        assertEquals(PAGE, decide(null, SEVERAL, null, false));
        assertEquals(PAGE, decide(" ", SEVERAL, null, false));
        assertEquals(use("b"), decide(null, SEVERAL, "b", false));
        assertEquals(PAGE, decide(null, SEVERAL, "c", false)); // chosen earlier, but not selectable for this app
        assertEquals(PAGE, decide(null, SEVERAL, "gone", false));
    }

    @Test
    void chooseAsksWheneverThereAreTwoEntries() {
        assertEquals(PAGE, decide("@choose", SEVERAL, "b", false));
        assertEquals(PAGE, decide("@choose", ONE, null, false));
        assertEquals(PAGE, decide("@choose", SEVERAL, null, true)); // prompt=none: interaction_required
    }

    @Test
    void promptNoneNeverAsks() {
        assertEquals(use("b"), decide(null, SEVERAL, "b", true));
        assertEquals(use("a"), decide(null, SEVERAL, null, true));
        assertTrue(MaturaOrganisationChooser.isPassive("none"));
        assertTrue(MaturaOrganisationChooser.isPassive("login none"));
        assertFalse(MaturaOrganisationChooser.isPassive("nonex"));
        assertFalse(MaturaOrganisationChooser.isPassive(null));
    }

    @Test
    void searchMatchesNameOrSlugAndShowsAtMostTwoHundred() {
        List<Map<String, Object>> items = new ArrayList<>();
        for (int i = 0; i < 250; i++) {
            items.add(Map.of("name", "Company " + i, "slug", "co-" + i));
        }
        items.add(Map.of("name", "Zürich AG", "slug", "zurich"));
        assertEquals(200, MaturaOrganisationChooser.matching(items, "").size());
        assertEquals(List.of(items.get(250)), MaturaOrganisationChooser.matching(items, "ZÜR"));
        assertEquals(List.of(items.get(249)), MaturaOrganisationChooser.matching(items, "co-249"));
        assertEquals(List.of(), MaturaOrganisationChooser.matching(items, "nothing"));
    }
}
