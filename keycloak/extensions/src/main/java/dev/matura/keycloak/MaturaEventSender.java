// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.ObjectMapper;
import org.jboss.logging.Logger;

import java.io.IOException;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.time.Duration;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.concurrent.ArrayBlockingQueue;
import java.util.concurrent.BlockingQueue;
import java.util.concurrent.Semaphore;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicLong;

/**
 * Posts sign-in events to maturad from a thread of its own, through bounded queues: a sign-in never waits for maturad.
 * Sign-ins and sign-outs have a queue of their own, sent first, so that a flood of failed sign-ins displaces none.
 * While maturad does not answer, or answers 5xx, the events are sent again, less and less often, until they are ten
 * minutes old. Events that are then given up, that do not fit in their queue or that maturad refuses are dropped and
 * counted, and the count is logged at most once a minute; maturad is told how many never reached it. Keycloak's own
 * event store, and its log, still have every event. Events still waiting when Keycloak stops are not sent.
 */
final class MaturaEventSender implements AutoCloseable {

    private static final Logger LOG = Logger.getLogger(MaturaEventSender.class);
    private static final ObjectMapper JSON = new ObjectMapper();

    /** How many events wait in each queue before new ones are dropped. */
    static final int CAPACITY = 10_000;
    /** How many events one post holds: with the count of lost ones, the 100 elements maturad takes. */
    static final int BATCH = 99;
    static final long FIRST_PAUSE_MILLIS = 1_000;
    static final long LONGEST_PAUSE_MILLIS = 30_000;
    static final long GIVE_UP_MILLIS = 600_000;
    private static final long MINUTE_MILLIS = 60_000;

    /** maturad's answer. */
    record Reply(int status, String body) {}

    /** Sends one event's JSON, or a JSON array of events, and gives maturad's answer. */
    interface Poster {
        Reply post(String json) throws IOException, InterruptedException;
    }

    private record Waiting(Map<String, Object> event, long since) {}

    private final BlockingQueue<Waiting> signIns;
    private final BlockingQueue<Waiting> failures;
    private final Semaphore arrived = new Semaphore(0);
    private final Poster poster;
    private final long firstPause;
    private final long giveUp;
    private final Thread worker;
    private final AtomicLong dropped = new AtomicLong();
    private final AtomicLong sent = new AtomicLong();
    private final AtomicLong untold = new AtomicLong(); // events that never reached maturad, which it has not been told
    private long tellAt = millis();                     // the worker's: when maturad may next be told
    private volatile String lastProblem = "more came than could wait";
    private volatile boolean closed;
    private long warnedAt;
    private long warnedCount;

    MaturaEventSender(int capacity, Poster poster) {
        this(capacity, poster, FIRST_PAUSE_MILLIS, GIVE_UP_MILLIS);
    }

    MaturaEventSender(int capacity, Poster poster, long firstPause, long giveUp) {
        this.signIns = new ArrayBlockingQueue<>(capacity);
        this.failures = new ArrayBlockingQueue<>(capacity);
        this.poster = poster;
        this.firstPause = firstPause;
        this.giveUp = giveUp;
        this.worker = new Thread(this::run, "matura-events");
        this.worker.setDaemon(true);
        this.worker.start();
    }

    /**
     * A sender to maturad at MATURA_URL with MATURA_INTERNAL_TOKEN (the variables {@link MaturaClient#fromEnv()}
     * reads); null when the token is not set, so that Keycloak still starts and only the reports are missing.
     */
    static MaturaEventSender fromEnv() {
        String url = System.getenv().getOrDefault("MATURA_URL", "http://maturad:6001").replaceAll("/+$", "");
        String token = System.getenv("MATURA_INTERNAL_TOKEN");
        if (token == null || token.isBlank()) {
            LOG.warn("Matura: MATURA_INTERNAL_TOKEN is not set, so sign-ins are not reported to maturad's audit log");
            return null;
        }
        HttpClient http = HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(2)).build();
        URI endpoint = URI.create(url + "/internal/v1/sign-in-events");
        return new MaturaEventSender(CAPACITY, json -> {
            HttpResponse<String> res = http.send(HttpRequest.newBuilder(endpoint)
                    .timeout(Duration.ofSeconds(15)) // maturad works on one post for about five
                    .header("Authorization", "Bearer " + token)
                    .header("Content-Type", "application/json")
                    .POST(HttpRequest.BodyPublishers.ofString(json))
                    .build(), HttpResponse.BodyHandlers.ofString());
            return new Reply(res.statusCode(), res.body());
        });
    }

    /** Whether the event is a sign-in or a sign-out, rather than a failure. */
    static boolean isSignIn(Map<String, Object> event) {
        return "LOGIN".equals(event.get("type")) || "LOGOUT".equals(event.get("type"));
    }

    /** Queues an event; false (and counted as dropped) when its queue is full or the sender closed. */
    boolean offer(Map<String, Object> event) {
        if (closed || !(isSignIn(event) ? signIns : failures).offer(new Waiting(event, millis()))) {
            lose(1);
            return false;
        }
        arrived.release();
        return true;
    }

    /** Events dropped so far. */
    long dropped() {
        return dropped.get();
    }

    /** Events maturad took so far. */
    long sent() {
        return sent.get();
    }

    private void run() {
        List<Waiting> batch = new ArrayList<>();
        while (!closed) {
            try {
                signIns.drainTo(batch, BATCH);
                failures.drainTo(batch, BATCH - batch.size());
                if (batch.isEmpty()) {
                    if (arrived.tryAcquire(1, TimeUnit.SECONDS)) {
                        arrived.drainPermits();
                    }
                    continue;
                }
                deliver(batch);
            } catch (InterruptedException e) {
                return;
            } catch (RuntimeException e) { // the thread must live on
                lastProblem = RateLimitedLog.describe(e);
                lose(batch.size());
            }
            batch.clear();
        }
    }

    /** Sends the events of the batch, removing each that maturad took or refused or that is given up. */
    private void deliver(List<Waiting> batch) throws InterruptedException {
        long pause = firstPause;
        boolean oneByOne = false; // after a 400: an earlier maturad takes one event a post, or one event is wrong
        while (!batch.isEmpty()) {
            int waiting = batch.size();
            long oldest = millis() - giveUp;
            batch.removeIf(w -> w.since() < oldest);
            if (batch.size() < waiting) {
                lose(waiting - batch.size());
                continue;
            }
            long tell = oneByOne || millis() < tellAt ? 0 : untold.get();
            int events = oneByOne ? 1 : batch.size();
            List<Map<String, Object>> elements = new ArrayList<>();
            if (tell > 0) {
                elements.add(Map.of("dropped", tell));
            }
            for (Waiting w : batch.subList(0, events)) {
                elements.add(w.event());
            }
            Reply reply = post(elements);
            int taken = reply == null ? 0 : taken(reply, elements.size());
            if (taken > 0) {
                if (tell > 0) {
                    untold.addAndGet(-tell);
                    tellAt = millis() + MINUTE_MILLIS; // at most one a minute, whatever a flood of failures displaces
                    taken--;
                }
                batch.subList(0, taken).clear();
                long refused = Math.min(taken, number(reply, "refused", 0)); // above its limit on failures
                sent.addAndGet(taken - refused);
                if (refused > 0) {
                    lastProblem = "maturad's limit on failed sign-ins";
                    drop(refused);
                }
                pause = firstPause;
            } else if (reply == null || reply.status() / 100 == 5 || reply.status() / 100 == 2) {
                Thread.sleep(pause);
                pause = Math.min(pause * 2, LONGEST_PAUSE_MILLIS);
            } else if (reply.status() == 400 && elements.size() > 1) {
                oneByOne = true;
            } else {
                batch.subList(0, events).clear();
                if (reply.status() == 429) {
                    drop(events);
                } else {
                    lose(events);
                }
            }
        }
    }

    /** maturad's answer to the elements, one of them as it is and several as an array; null when there is none. */
    private Reply post(List<Map<String, Object>> elements) throws InterruptedException {
        try {
            Reply reply = poster.post(JSON.writeValueAsString(elements.size() == 1 ? elements.get(0) : elements));
            if (reply.status() / 100 != 2) {
                lastProblem = "maturad answered " + reply.status();
            }
            return reply;
        } catch (IOException | RuntimeException e) {
            lastProblem = RateLimitedLog.describe(e);
            return null;
        }
    }

    /** How many of the elements the answer says maturad is done with, from the first on. */
    private static int taken(Reply reply, int elements) {
        if (reply.status() / 100 != 2) {
            return 0;
        }
        if (reply.status() == 204 || elements == 1) {
            return elements;
        }
        return (int) Math.max(0, Math.min(elements, number(reply, "taken", 0)));
    }

    private static long number(Reply reply, String name, long otherwise) {
        if (reply.body() == null || reply.body().isBlank()) {
            return otherwise;
        }
        try {
            Map<String, Object> answer = JSON.readValue(reply.body(), new TypeReference<Map<String, Object>>() {});
            return answer.get(name) instanceof Number n ? n.longValue() : otherwise;
        } catch (IOException | RuntimeException e) { // not maturad's answer
            return otherwise;
        }
    }

    private static long millis() {
        return TimeUnit.NANOSECONDS.toMillis(System.nanoTime());
    }

    /** Counts events that never reached maturad, which it is told with a later post. */
    private void lose(long n) {
        untold.addAndGet(n);
        drop(n);
    }

    private synchronized void drop(long n) {
        long all = dropped.addAndGet(n);
        long now = System.currentTimeMillis();
        if (now - warnedAt >= MINUTE_MILLIS) {
            LOG.warnf("Matura: %d sign-in events were not recorded in maturad's audit log (%s); Keycloak's own event "
                    + "store still has them", all - warnedCount, lastProblem);
            warnedAt = now;
            warnedCount = all;
        }
    }

    @Override
    public void close() {
        closed = true;
        worker.interrupt();
    }
}
