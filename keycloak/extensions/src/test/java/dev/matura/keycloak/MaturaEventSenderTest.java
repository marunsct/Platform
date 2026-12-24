// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.ObjectMapper;
import org.junit.jupiter.api.Test;

import java.io.IOException;
import java.net.ConnectException;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.function.BooleanSupplier;

import static org.junit.jupiter.api.Assertions.*;

/** How sign-in events reach maturad: in batches, again after a failure, sign-ins first, and what is lost is told. */
class MaturaEventSenderTest {

    private static final Map<String, Object> LOGIN = Map.of("type", "LOGIN");
    private static final Map<String, Object> FAILURE = Map.of("type", "LOGIN_ERROR");

    /** A maturad: what each post held, and the answer to it by its number (from 1). */
    private static final class Maturad implements MaturaEventSender.Poster {
        interface Answer {
            MaturaEventSender.Reply to(int post, List<Map<String, Object>> elements)
                    throws IOException, InterruptedException;
        }

        final List<List<Map<String, Object>>> posts = new CopyOnWriteArrayList<>();
        final List<Boolean> arrays = new CopyOnWriteArrayList<>();
        final Answer answer;

        Maturad(Answer answer) { this.answer = answer; }

        @Override
        public MaturaEventSender.Reply post(String json) throws IOException, InterruptedException {
            boolean array = json.startsWith("[");
            List<Map<String, Object>> elements = new ObjectMapper().readValue(array ? json : "[" + json + "]",
                    new TypeReference<List<Map<String, Object>>>() {});
            arrays.add(array);
            posts.add(elements);
            return answer.to(posts.size(), elements);
        }
    }

    private static MaturaEventSender.Reply taken(int taken, int refused) {
        return new MaturaEventSender.Reply(200, "{\"taken\":" + taken + ",\"refused\":" + refused + "}");
    }

    private static MaturaEventSender.Reply status(int status) {
        return new MaturaEventSender.Reply(status, "");
    }

    private static void eventually(String what, BooleanSupplier ok) throws InterruptedException {
        for (int i = 0; i < 200 && !ok.getAsBoolean(); i++) {
            Thread.sleep(25);
        }
        assertTrue(ok.getAsBoolean(), what);
    }

    @Test
    void anEventIsSentAgainUntilMaturadTakesIt() throws Exception {
        Maturad maturad = new Maturad((post, elements) -> {
            switch (post) {
                case 1: throw new ConnectException("refused");
                case 2: return status(503);
                default: return status(204);
            }
        });
        try (MaturaEventSender sender = new MaturaEventSender(10, maturad, 10, 60_000)) {
            assertTrue(sender.offer(LOGIN));
            eventually("taken at the third post", () -> sender.sent() == 1);
            assertEquals(List.of(List.of(LOGIN), List.of(LOGIN), List.of(LOGIN)), maturad.posts);
            assertEquals(List.of(false, false, false), maturad.arrays, "one event is sent as it is");
            assertEquals(0, sender.dropped());
        }
    }

    @Test
    void whatMaturadRefusesIsNotSentAgain() throws Exception {
        Maturad maturad = new Maturad((post, elements) -> status(post == 1 ? 401 : 429));
        try (MaturaEventSender sender = new MaturaEventSender(10, maturad, 10, 60_000)) {
            sender.offer(LOGIN);
            eventually("refused", () -> sender.dropped() == 1);
            sender.offer(FAILURE);
            eventually("refused too", () -> sender.dropped() >= 2);
            assertEquals(0, sender.sent());
        }
    }

    @Test
    void aFloodOfFailuresDisplacesNoSignIn() throws Exception {
        CountDownLatch first = new CountDownLatch(1);
        CountDownLatch release = new CountDownLatch(1);
        Maturad maturad = new Maturad((post, elements) -> {
            if (post == 1) {
                first.countDown();
                release.await();
            }
            return elements.size() == 1 ? status(204) : taken(elements.size(), 0);
        });
        try (MaturaEventSender sender = new MaturaEventSender(5, maturad, 10, 60_000)) {
            sender.offer(FAILURE);
            assertTrue(first.await(5, TimeUnit.SECONDS)); // the worker is busy with it: the others wait
            long started = System.nanoTime();
            for (int i = 0; i < 50; i++) {
                sender.offer(FAILURE);
            }
            assertTrue(sender.offer(LOGIN), "there is room for a sign-in");
            assertTrue(System.nanoTime() - started < TimeUnit.SECONDS.toNanos(1), "a sign-in never waits");
            assertEquals(45, sender.dropped());
            release.countDown();
            eventually("the rest is taken", () -> sender.sent() == 7);
            List<Map<String, Object>> second = maturad.posts.get(1);
            assertEquals(Map.of("dropped", 45), second.get(0), "maturad is told what was lost");
            assertEquals(LOGIN, second.get(1), "sign-ins go first");
            assertEquals(7, second.size());
            sender.offer(LOGIN);
            eventually("a later event", () -> sender.sent() == 8);
            assertEquals(List.of(LOGIN), maturad.posts.get(2), "what was lost is told once");
        }
    }

    @Test
    void theRestOfAPostIsSentAgain() throws Exception {
        CountDownLatch first = new CountDownLatch(1);
        CountDownLatch release = new CountDownLatch(1);
        Maturad maturad = new Maturad((post, elements) -> switch (post) {
            case 1 -> {
                first.countDown();
                release.await();
                yield status(204);
            }
            case 2 -> taken(2, 1); // of four: the sign-in recorded, a failure above the limit
            default -> taken(elements.size(), 0);
        });
        try (MaturaEventSender sender = new MaturaEventSender(10, maturad, 10, 60_000)) {
            sender.offer(LOGIN);
            assertTrue(first.await(5, TimeUnit.SECONDS));
            for (int i = 0; i < 3; i++) {
                sender.offer(Map.of("type", "LOGIN_ERROR", "error", "e" + i));
            }
            sender.offer(LOGIN);
            release.countDown();
            eventually("all dealt with", () -> sender.sent() + sender.dropped() == 5);
            assertEquals(1, sender.dropped());
            assertEquals(List.of(Map.of("type", "LOGIN_ERROR", "error", "e1"),
                    Map.of("type", "LOGIN_ERROR", "error", "e2")), maturad.posts.get(2), "and what maturad refused is not told as lost");
        }
    }

    /** A maturad from before posts of several events answers them 400. */
    @Test
    void anEarlierMaturadGetsOneEventAPost() throws Exception {
        CountDownLatch first = new CountDownLatch(1);
        CountDownLatch release = new CountDownLatch(1);
        Maturad maturad = new Maturad((post, elements) -> {
            if (post == 1) {
                first.countDown();
                release.await();
            }
            return status(elements.size() > 1 ? 400 : 204);
        });
        try (MaturaEventSender sender = new MaturaEventSender(10, maturad, 10, 60_000)) {
            for (int i = 0; i < 4; i++) {
                sender.offer(LOGIN);
                assertTrue(first.await(5, TimeUnit.SECONDS));
            }
            release.countDown();
            eventually("each is taken", () -> sender.sent() == 4);
            assertEquals(List.of(false, true, false, false, false), maturad.arrays);
            assertEquals(0, sender.dropped());
        }
    }

    @Test
    void anEventIsGivenUpWhenItIsOld() throws Exception {
        CountDownLatch back = new CountDownLatch(1);
        Maturad maturad = new Maturad((post, elements) -> back.getCount() > 0 ? status(500)
                : taken(elements.size(), 0));
        try (MaturaEventSender sender = new MaturaEventSender(10, maturad, 10, 200)) {
            sender.offer(LOGIN);
            eventually("given up", () -> sender.dropped() == 1);
            assertTrue(maturad.posts.size() > 1, "after further attempts");
            back.countDown();
            int before = maturad.posts.size();
            sender.offer(LOGIN);
            eventually("a new event is taken", () -> sender.sent() == 1);
            assertEquals(List.of(Map.of("dropped", 1), LOGIN), maturad.posts.get(before));
        }
    }

    @Test
    void anAnswerThatIsNotMaturadsIsNoAnswer() throws Exception {
        CountDownLatch first = new CountDownLatch(1);
        CountDownLatch release = new CountDownLatch(1);
        Maturad maturad = new Maturad((post, elements) -> switch (post) {
            case 1 -> {
                first.countDown();
                release.await();
                yield status(204);
            }
            case 2 -> new MaturaEventSender.Reply(200, "<html>maintenance</html>");
            case 3 -> new MaturaEventSender.Reply(200, "null");
            default -> taken(elements.size(), 0);
        });
        try (MaturaEventSender sender = new MaturaEventSender(10, maturad, 10, 60_000)) {
            sender.offer(LOGIN);
            assertTrue(first.await(5, TimeUnit.SECONDS));
            sender.offer(LOGIN);
            sender.offer(LOGIN);
            release.countDown();
            eventually("taken in the end", () -> sender.sent() == 3);
            assertEquals(4, maturad.posts.size());
            assertEquals(0, sender.dropped());
        }
    }
}
