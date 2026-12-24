// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.junit.jupiter.api.Test;
import org.keycloak.events.Details;
import org.keycloak.events.Event;
import org.keycloak.events.EventType;
import org.keycloak.models.KeycloakContext;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.KeycloakTransaction;
import org.keycloak.models.KeycloakTransactionManager;

import java.lang.reflect.Proxy;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.function.BiFunction;
import java.util.regex.Pattern;

import static org.junit.jupiter.api.Assertions.*;

class MaturaEventListenerTest {

    static Event event(EventType type, String userId, Map<String, String> details) {
        Event e = new Event();
        e.setType(type);
        e.setTime(1_764_583_200_000L); // 2025-12-01T10:00:00Z
        e.setUserId(userId);
        e.setClientId("devflow");
        e.setIpAddress("203.0.113.7");
        e.setDetails(details);
        return e;
    }

    @Test
    void aSignInIsMappedWithoutWhatWasTyped() {
        Map<String, Object> body = MaturaEventListener.body(event(EventType.LOGIN, "0192b7a4-6000-7000-8000-000000000001",
                Map.of(Details.USERNAME, "alice@acme.test", Details.IDENTITY_PROVIDER, "acme-sso",
                        Details.AUTH_METHOD, "openid-connect")), "acme");
        assertEquals(Map.of("type", "LOGIN", "time", "2025-12-01T10:00:00Z",
                "user_id", "0192b7a4-6000-7000-8000-000000000001", "client_id", "devflow", "ip", "203.0.113.7",
                "idp_alias", "acme-sso", "tenant", "acme"), body);
    }

    @Test
    void aFailureOfAnUnknownAccountHasNoAccount() {
        Event e = event(EventType.LOGIN_ERROR, null, Map.of(Details.USERNAME, "my password by mistake"));
        e.setError("user_not_found");
        Map<String, Object> body = MaturaEventListener.body(e, null);
        assertEquals("LOGIN_ERROR", body.get("type"));
        assertEquals("user_not_found", body.get("error"));
        assertFalse(body.containsKey("user_id"));
        assertFalse(body.containsKey("tenant"));
        assertFalse(body.toString().contains("password"), body.toString());
        // an account maturad cannot know (a federated id that is no UUID) is not named either
        assertFalse(MaturaEventListener.body(event(EventType.LOGIN, "f:ldap:alice", null), null)
                .containsKey("user_id"));
    }

    @Test
    void onlySignInsAreReported() throws Exception {
        try (EventsPosted maturad = new EventsPosted()) {
            MaturaEventListener listener = new MaturaEventListener(null, maturad.sender);
            String id = "0192b7a4-6000-7000-8000-000000000001";
            for (EventType t : List.of(EventType.REFRESH_TOKEN, EventType.LOGIN, EventType.CODE_TO_TOKEN,
                    EventType.CODE_TO_TOKEN_ERROR, EventType.UPDATE_PASSWORD, EventType.LOGOUT)) {
                listener.onEvent(event(t, id, null));
            }
            assertEquals(Set.of("LOGIN", "CODE_TO_TOKEN_ERROR", "LOGOUT"), Set.copyOf(maturad.types(3)));
            assertEquals(3, maturad.sender.sent());
            assertEquals(0, maturad.sender.dropped());
        }
        // without a sender (no internal token), nothing happens
        new MaturaEventListener(null, null).onEvent(event(EventType.LOGIN, null, null));
    }

    /** A sign-in is reported when Keycloak commits it and not when it rolls it back; a failure in either case. */
    @Test
    void onlyCommittedSignInsAreReported() throws Exception {
        List<KeycloakTransaction> enlisted = new ArrayList<>();
        KeycloakTransactionManager transactions = answering(KeycloakTransactionManager.class, (method, args) -> {
            if ("enlistAfterCompletion".equals(method)) {
                ((KeycloakTransaction) args[0]).begin(); // as Keycloak does with a transaction under way
                enlisted.add((KeycloakTransaction) args[0]);
            }
            return null;
        });
        KeycloakContext context = answering(KeycloakContext.class, (method, args) -> null);
        KeycloakSession session = answering(KeycloakSession.class, (method, args) -> switch (method) {
            case "getTransactionManager" -> transactions;
            case "getContext" -> context;
            default -> null;
        });
        try (EventsPosted maturad = new EventsPosted()) {
            MaturaEventListener listener = new MaturaEventListener(session, maturad.sender);
            listener.onEvent(event(EventType.LOGIN, null, null));
            listener.onEvent(event(EventType.LOGOUT, null, null));
            listener.onEvent(event(EventType.LOGIN_ERROR, null, null));
            assertEquals(List.of("LOGIN_ERROR"), maturad.types(1));
            assertEquals(2, enlisted.size());
            enlisted.get(0).rollback();
            enlisted.get(1).commit();
            assertEquals(List.of("LOGIN_ERROR", "LOGOUT"), maturad.types(2));
        }
    }

    /** An interface that answers only what the test needs. */
    private static <T> T answering(Class<T> type, BiFunction<String, Object[], Object> answers) {
        return type.cast(Proxy.newProxyInstance(type.getClassLoader(), new Class<?>[]{type},
                (proxy, method, args) -> answers.apply(method.getName(), args)));
    }

    /** A sender to a maturad that takes everything, and the types of the events it got. */
    private static final class EventsPosted implements AutoCloseable {
        private static final Pattern TYPE = Pattern.compile("\"type\":\"([A-Z_]+)\"");
        private final List<String> types = new CopyOnWriteArrayList<>();
        final MaturaEventSender sender = new MaturaEventSender(10, json -> {
            TYPE.matcher(json).results().forEach(m -> types.add(m.group(1)));
            return new MaturaEventSender.Reply(204, "");
        });

        /** The types, once {@code n} events were taken. */
        List<String> types(int n) throws InterruptedException {
            for (int i = 0; i < 100 && sender.sent() < n; i++) {
                Thread.sleep(50);
            }
            return List.copyOf(types);
        }

        @Override public void close() { sender.close(); }
    }
}
