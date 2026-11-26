// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.junit.jupiter.api.Test;
import org.keycloak.models.RealmModel;
import org.keycloak.models.RoleModel;
import org.keycloak.models.UserModel;

import java.lang.reflect.Proxy;
import java.util.Map;
import java.util.function.BiFunction;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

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

    @Test
    void theRoleThatNeedsASecondFactorIsTheOneTheStepNames() {
        RoleModel role = stub(RoleModel.class, (method, args) -> null);
        RealmModel realm = stub(RealmModel.class, (method, args) -> switch (method) {
            case "getRole" -> "matura-operator".equals(args[0]) ? role : null;
            case "getName" -> "matura";
            default -> null;
        });
        UserModel holder = stub(UserModel.class, (method, args) -> "hasRole".equals(method) ? args[0] == role : null);
        UserModel other = stub(UserModel.class, (method, args) -> "hasRole".equals(method) ? false : null);
        var config = new org.keycloak.models.AuthenticatorConfigModel();
        config.setConfig(Map.of("method", "password"));
        assertFalse(MaturaSignInPolicyAuthenticator.holdsSecondFactorRole(null, realm, holder));
        assertFalse(MaturaSignInPolicyAuthenticator.holdsSecondFactorRole(config, realm, holder),
                "a realm that names no role keeps working as before");
        config.setConfig(Map.of("second_factor_role", " matura-operator "));
        assertTrue(MaturaSignInPolicyAuthenticator.holdsSecondFactorRole(config, realm, holder));
        assertFalse(MaturaSignInPolicyAuthenticator.holdsSecondFactorRole(config, realm, other));
        config.setConfig(Map.of("second_factor_role", "no-such-role"));
        assertFalse(MaturaSignInPolicyAuthenticator.holdsSecondFactorRole(config, realm, holder));
    }

    /** An interface that answers only what the test needs. */
    private static <T> T stub(Class<T> type, BiFunction<String, Object[], Object> answers) {
        return type.cast(Proxy.newProxyInstance(type.getClassLoader(), new Class<?>[]{type},
                (proxy, method, args) -> answers.apply(method.getName(), args)));
    }
}
