// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.jboss.logging.Logger;

import java.util.function.Consumer;
import java.util.function.LongSupplier;

/**
 * Says in Keycloak's log why maturad could not be asked, at ERROR and at most once a minute for each place that has
 * one: while maturad is away, every sign-in fails for the same reason. The person signing in is only told that sign-in
 * is unavailable. What is logged is the exception's class and message, without the internal token.
 */
final class RateLimitedLog {

    private static final long EVERY_MILLIS = 60_000;
    private static final int LONGEST = 300;

    private final Consumer<String> out;
    private final LongSupplier millis;
    private boolean logged;
    private long loggedAt;
    private long skipped;

    RateLimitedLog(Logger log) {
        this(message -> log.errorf("%s", message), System::currentTimeMillis);
    }

    RateLimitedLog(Consumer<String> out, LongSupplier millis) {
        this.out = out;
        this.millis = millis;
    }

    /** Logs that {@code what} happened because of {@code e}, unless this place logged within the last minute. */
    synchronized void failure(String what, Throwable e) {
        long now = millis.getAsLong();
        if (logged && now - loggedAt < EVERY_MILLIS) {
            skipped++;
            return;
        }
        String more = skipped == 0 ? "" : " (and " + skipped + " more failures since the last message)";
        logged = true;
        loggedAt = now;
        skipped = 0;
        out.accept("Matura: " + what + ": " + describe(e) + more);
    }

    /**
     * An exception's class and message on one line, and its cause's class. A bearer token is left out: Java's HTTP
     * client quotes a header it cannot send.
     */
    static String describe(Throwable e) {
        String message = e.getMessage() == null ? "" : ": " + e.getMessage()
                .replaceAll("(?is)bearer\\s.*", "Bearer ***").replaceAll("\\p{Cntrl}+", " ");
        if (message.length() > LONGEST) {
            message = message.substring(0, LONGEST) + "…";
        }
        return e.getClass().getName() + message
                + (e.getCause() == null ? "" : " (cause: " + e.getCause().getClass().getName() + ")");
    }
}
