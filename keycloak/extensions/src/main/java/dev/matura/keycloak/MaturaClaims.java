// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.keycloak.representations.AccessToken;

import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.regex.Pattern;

/**
 * Copies maturad's token context into an access token (contract §2). {@code kind} is the subject's kind (human,
 * service or agent); {@code act} names the agent of a delegated token (RFC 8693 §4.1); {@code aud} from maturad is
 * the app an agent's token is for and is added to the token's audience.
 */
public final class MaturaClaims {

    static final List<String> NAMES = List.of("tid", "tenant", "wid", "troles", "roles", "perms", "perms_ref", "ver", "pmode", "kind", "act");

    /** Key of maturad's answer that holds the claims an app's manifest asks for under names of its own (auth.claims). */
    static final String EXTRA = "x";

    /** Claim names an app's manifest may not use; the same list as store.reservedClaims in maturad. */
    static final Set<String> RESERVED = Set.of(
            "tid", "tenant", "wid", "troles", "roles", "perms", "perms_ref", "ver", "pmode", "kind", "act",
            "iss", "sub", "aud", "exp", "nbf", "iat", "jti", "typ", "azp", "sid", "scope", "scp", "acr", "amr",
            "auth_time", "nonce", "at_hash", "c_hash", "cnf", "client_id", "session_state", "events", "email",
            "email_verified", "name", "preferred_username", "given_name", "family_name", "locale", "updated_at",
            "address", "phone_number", "realm_access", "resource_access", "allowed-origins", "allowed_origins",
            "sub_jwk", "client_session");

    private static final Pattern NAME = Pattern.compile("^[A-Za-z_][A-Za-z0-9_:-]{0,39}$");

    private MaturaClaims() {}

    /** A claim name an app may ask for: the same rule as maturad's, checked again here so a wrong answer cannot overwrite a standard claim. */
    static boolean allowedExtra(String name) {
        return name != null && NAME.matcher(name).matches() && !RESERVED.contains(name.toLowerCase(Locale.ROOT));
    }

    public static void apply(AccessToken token, Map<String, Object> claims) {
        for (String name : NAMES) {
            Object v = claims.get(name);
            if (v == null || (v instanceof String s && s.isEmpty())) {
                token.getOtherClaims().remove(name);
            } else {
                token.getOtherClaims().put(name, v);
            }
        }
        if (claims.get(EXTRA) instanceof Map<?, ?> extra) {
            for (Map.Entry<?, ?> e : extra.entrySet()) {
                if (e.getKey() instanceof String name && allowedExtra(name) && e.getValue() instanceof List<?> list
                        && list.stream().allMatch(v -> v instanceof String)) {
                    token.getOtherClaims().put(name, list);
                }
            }
        }
        if (claims.get("aud") instanceof String aud && !aud.isEmpty()) {
            token.addAudience(aud);
        }
    }
}
