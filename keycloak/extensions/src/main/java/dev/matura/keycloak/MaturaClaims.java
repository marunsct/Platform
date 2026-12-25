// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.jboss.logging.Logger;
import org.keycloak.representations.AccessToken;

import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.regex.Pattern;

/**
 * Copies maturad's token context into an access token (contract §2). {@code kind} is the subject's kind (human,
 * service or agent); {@code act} names the agent of a delegated token (RFC 8693 §4.1); {@code aud} from maturad is
 * the app an agent's token is for and is added to the token's audience; {@code aud_also} are the agents that may
 * exchange a person's token, added when the app's manifest says so (auth.delegation).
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

    /** Key of maturad's answer that holds the client ids of the agents that may exchange a person's token. */
    static final String DELEGATES = "aud_also";

    /** How many agents a token names at most, as in maturad (store.maxDelegates). */
    static final int MAX_DELEGATES = 20;

    /**
     * The form of an agent's client id (api.newAgentClientID in maturad, whose tests read this line). Nothing else is
     * added as a further audience, so a wrong answer cannot make a token valid for maturad or for another app.
     */
    private static final Pattern AGENT_CLIENT = Pattern.compile("agent-[0-9a-f]{12}");

    private static final Logger LOG = Logger.getLogger(MaturaClaims.class);
    private static final AtomicBoolean IGNORED = new AtomicBoolean();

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
        if (claims.get(DELEGATES) instanceof List<?> agents) {
            addDelegates(token, agents);
        }
    }

    /** Adds the agents to the token's audience: only names of an agent's form, and no more than the first 20. */
    private static void addDelegates(AccessToken token, List<?> agents) {
        int added = 0;
        for (Object v : agents) {
            if (added < MAX_DELEGATES && v instanceof String id && AGENT_CLIENT.matcher(id).matches()) {
                token.addAudience(id);
                added++;
            } else if (IGNORED.compareAndSet(false, true)) {
                LOG.warnf("Matura: maturad's answer named something other than up to %d agents as further audiences; "
                        + "it was left out of the token (said once)", MAX_DELEGATES);
            }
        }
    }
}
