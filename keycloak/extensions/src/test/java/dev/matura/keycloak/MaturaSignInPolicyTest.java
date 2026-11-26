// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.junit.jupiter.api.Test;

import java.util.Map;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNull;

class MaturaSignInPolicyTest {

    @Test
    void aSecondFactorRaisesTheLevelAndNeverLowersIt() {
        assertEquals("2", MaturaSignInPolicyAuthenticator.requiredLevel(null, true));
        assertEquals("2", MaturaSignInPolicyAuthenticator.requiredLevel("-1", true));
        assertEquals("2", MaturaSignInPolicyAuthenticator.requiredLevel("1", true));
        assertEquals("3", MaturaSignInPolicyAuthenticator.requiredLevel("3", true));
        assertEquals("2", MaturaSignInPolicyAuthenticator.requiredLevel("gold", true));
        assertNull(MaturaSignInPolicyAuthenticator.requiredLevel(null, false));
        assertEquals("1", MaturaSignInPolicyAuthenticator.requiredLevel("1", false));
        assertEquals("2", MaturaSignInPolicyAuthenticator.requiredLevel("2", false));
    }

    @Test
    void theMethodDefaultsToPassword() {
        assertEquals("password", MaturaSignInPolicyAuthenticator.method(null));
        var config = new org.keycloak.models.AuthenticatorConfigModel();
        config.setConfig(Map.of("method", "reset"));
        assertEquals("reset", MaturaSignInPolicyAuthenticator.method(config));
    }
}
