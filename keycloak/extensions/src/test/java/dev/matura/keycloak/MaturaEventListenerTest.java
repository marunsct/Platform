// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.junit.jupiter.api.Test;
import org.keycloak.events.Details;
import org.keycloak.events.Event;
import org.keycloak.events.EventType;

import java.util.List;
import java.util.Map;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;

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
        List<String> posted = new CopyOnWriteArrayList<>();
        CountDownLatch three = new CountDownLatch(3);
        try (MaturaEventSender sender = new MaturaEventSender(10, json -> {
            posted.add(json);
            three.countDown();
            return 204;
        })) {
            MaturaEventListener listener = new MaturaEventListener(null, sender);
            String id = "0192b7a4-6000-7000-8000-000000000001";
            for (EventType t : List.of(EventType.REFRESH_TOKEN, EventType.LOGIN, EventType.CODE_TO_TOKEN,
                    EventType.CODE_TO_TOKEN_ERROR, EventType.UPDATE_PASSWORD, EventType.LOGOUT)) {
                listener.onEvent(event(t, id, null));
            }
            assertTrue(three.await(5, TimeUnit.SECONDS));
            assertEquals(3, posted.size(), posted.toString());
            assertTrue(posted.get(0).contains("\"type\":\"LOGIN\""), posted.get(0));
            assertTrue(posted.get(1).contains("\"type\":\"CODE_TO_TOKEN_ERROR\""), posted.get(1));
            assertTrue(posted.get(2).contains("\"type\":\"LOGOUT\""), posted.get(2));
            assertEquals(0, sender.dropped());
        }
        // without a sender (no internal token), nothing happens
        new MaturaEventListener(null, null).onEvent(event(EventType.LOGIN, null, null));
    }

    @Test
    void aSignInNeverWaitsAndWhatCannotBeSentIsCounted() throws Exception {
        CountDownLatch release = new CountDownLatch(1);
        CountDownLatch taken = new CountDownLatch(1);
        try (MaturaEventSender sender = new MaturaEventSender(2, json -> {
            taken.countDown();
            release.await();
            return 503; // maturad refused it
        })) {
            assertTrue(sender.offer(Map.of("type", "LOGIN")));
            assertTrue(taken.await(5, TimeUnit.SECONDS)); // the worker holds the first; two wait
            assertTrue(sender.offer(Map.of("type", "LOGIN")));
            assertTrue(sender.offer(Map.of("type", "LOGIN")));
            long started = System.nanoTime();
            assertFalse(sender.offer(Map.of("type", "LOGIN"))); // full: dropped at once
            assertTrue(System.nanoTime() - started < TimeUnit.SECONDS.toNanos(1));
            assertEquals(1, sender.dropped());
            release.countDown();
            for (int i = 0; i < 50 && sender.dropped() < 4; i++) {
                Thread.sleep(100);
            }
            assertEquals(4, sender.dropped()); // the three maturad refused, and the one that did not fit
            assertEquals(0, sender.sent());
        }
    }
}
