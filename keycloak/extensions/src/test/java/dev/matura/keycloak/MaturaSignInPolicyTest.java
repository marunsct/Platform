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

    @Test
    void operatorsAreNotAskedWhenTheInstallationSaysOff() {
        assertTrue(MaturaSignInPolicyAuthenticator.secondFactorRequired(true, Map.of("mfa_required", false)),
                "an older maturad, without the field, still means required");
        assertTrue(MaturaSignInPolicyAuthenticator.secondFactorRequired(true,
                Map.of("mfa_required", false, "operator_second_factor", "required")));
        assertTrue(MaturaSignInPolicyAuthenticator.secondFactorRequired(true,
                Map.of("mfa_required", false, "operator_second_factor", "nonsense")), "unknown means required");
        assertFalse(MaturaSignInPolicyAuthenticator.secondFactorRequired(true,
                Map.of("mfa_required", false, "operator_second_factor", "off")));
        assertTrue(MaturaSignInPolicyAuthenticator.secondFactorRequired(true,
                Map.of("mfa_required", true, "operator_second_factor", "off")),
                "an organisation's rule still applies to an operator who is its member");
        assertFalse(MaturaSignInPolicyAuthenticator.secondFactorRequired(false, Map.of("mfa_required", false)));
    }

    @Test
    void recoveryCodesAloneDoNotRaiseTheLevel() {
        UserModel codesOnly = withCredentials("recovery-authn-codes");
        UserModel authenticator = withCredentials("otp", "recovery-authn-codes");
        UserModel nothing = withCredentials();
        assertFalse(MaturaSignInPolicyAuthenticator.raisesLevel(false, codesOnly),
                "a person who removed their factor and kept the codes signs in with the password");
        assertTrue(MaturaSignInPolicyAuthenticator.raisesLevel(true, codesOnly),
                "when a rule requires a factor the codes stay usable at level 2");
        assertTrue(MaturaSignInPolicyAuthenticator.raisesLevel(false, authenticator));
        assertFalse(MaturaSignInPolicyAuthenticator.raisesLevel(false, nothing));
        assertTrue(MaturaSignInPolicyAuthenticator.raisesLevel(true, nothing));
    }

    @Test
    void theOperatorConditionHoldsForTheRoleUnlessMaturadSaysOff() {
        assertTrue(MaturaOperatorSecondFactorCondition.matches(true, () -> true));
        assertFalse(MaturaOperatorSecondFactorCondition.matches(true, () -> false));
        assertFalse(MaturaOperatorSecondFactorCondition.matches(false, () -> true));
        assertTrue(MaturaOperatorSecondFactorCondition.matches(true, () -> {
            throw new java.io.IOException("maturad unreachable");
        }), "a failure to ask counts as required");
        assertFalse(MaturaOperatorSecondFactorCondition.matches(false, () -> {
            throw new java.io.IOException("maturad unreachable");
        }));
    }

    /** A user whose credential manager has exactly these credential types. */
    private static UserModel withCredentials(String... types) {
        var set = java.util.Set.of(types);
        org.keycloak.models.SubjectCredentialManager creds = stub(org.keycloak.models.SubjectCredentialManager.class,
                (method, args) -> "isConfiguredFor".equals(method) ? set.contains((String) args[0]) : null);
        return stub(UserModel.class, (method, args) -> "credentialManager".equals(method) ? creds : null);
    }

    /** An interface that answers only what the test needs. */
    private static <T> T stub(Class<T> type, BiFunction<String, Object[], Object> answers) {
        return type.cast(Proxy.newProxyInstance(type.getClassLoader(), new Class<?>[]{type},
                (proxy, method, args) -> answers.apply(method.getName(), args)));
    }
}
