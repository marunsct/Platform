// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import com.fasterxml.jackson.databind.ObjectMapper;
import org.jboss.logging.Logger;

import java.io.IOException;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.time.Duration;
import java.util.Map;
import java.util.concurrent.ArrayBlockingQueue;
import java.util.concurrent.BlockingQueue;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicLong;

/**
 * Posts sign-in events to maturad from a thread of its own, through a bounded queue: a sign-in never waits for
 * maturad. An event that does not fit in the queue, that maturad does not take (it is down, or it refused it, as it
 * does above its rate limit) is dropped and counted, and the count is logged at most once a minute. Keycloak's own
 * event store, and its log, still have every event.
 */
final class MaturaEventSender implements AutoCloseable {

    private static final Logger LOG = Logger.getLogger(MaturaEventSender.class);
    private static final ObjectMapper JSON = new ObjectMapper();

    /** How many events wait to be sent before new ones are dropped. */
    static final int CAPACITY = 10_000;

    /** Sends one event's JSON and answers maturad's status. */
    interface Poster {
        int post(String json) throws IOException, InterruptedException;
    }

    private final BlockingQueue<Map<String, Object>> queue;
    private final Poster poster;
    private final Thread worker;
    private final AtomicLong dropped = new AtomicLong();
    private final AtomicLong sent = new AtomicLong();
    private volatile boolean closed;
    private long warnedAt;
    private long warnedCount;

    MaturaEventSender(int capacity, Poster poster) {
        this.queue = new ArrayBlockingQueue<>(capacity);
        this.poster = poster;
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
        return new MaturaEventSender(CAPACITY, json -> http.send(HttpRequest.newBuilder(endpoint)
                        .timeout(Duration.ofSeconds(3))
                        .header("Authorization", "Bearer " + token)
                        .header("Content-Type", "application/json")
                        .POST(HttpRequest.BodyPublishers.ofString(json))
                        .build(), HttpResponse.BodyHandlers.discarding()).statusCode());
    }

    /** Queues an event; false (and counted as dropped) when the queue is full or the sender closed. */
    boolean offer(Map<String, Object> event) {
        if (closed || !queue.offer(event)) {
            drop();
            return false;
        }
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
        while (!closed) {
            Map<String, Object> event;
            try {
                event = queue.poll(1, TimeUnit.SECONDS);
            } catch (InterruptedException e) {
                return;
            }
            if (event == null) {
                continue;
            }
            try {
                int status = poster.post(JSON.writeValueAsString(event));
                if (status / 100 == 2) {
                    sent.incrementAndGet();
                } else {
                    drop();
                }
            } catch (InterruptedException e) {
                return;
            } catch (IOException | RuntimeException e) {
                drop();
            }
        }
    }

    private synchronized void drop() {
        long n = dropped.incrementAndGet();
        long now = System.currentTimeMillis();
        if (now - warnedAt >= 60_000) {
            LOG.warnf("Matura: %d sign-in events were not recorded in maturad's audit log (maturad did not answer, "
                    + "refused them, or more came than could wait); Keycloak's own event store still has them",
                    n - warnedCount);
            warnedAt = now;
            warnedCount = n;
        }
    }

    @Override
    public void close() {
        closed = true;
        worker.interrupt();
    }
}
