// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.keycloak.Config;
import org.keycloak.events.EventListenerProvider;
import org.keycloak.events.EventListenerProviderFactory;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.KeycloakSessionFactory;

/**
 * Registers {@link MaturaEventListener} as the event listener {@code matura-events}, which the realm lists in
 * {@code eventsListeners}. One {@link MaturaEventSender} serves every session; it is made at the first event, from
 * MATURA_URL and MATURA_INTERNAL_TOKEN.
 */
public class MaturaEventListenerFactory implements EventListenerProviderFactory {

    public static final String ID = "matura-events";

    private MaturaEventSender sender;
    private boolean made;

    @Override public String getId() { return ID; }

    @Override
    public EventListenerProvider create(KeycloakSession session) {
        return new MaturaEventListener(session, sender());
    }

    private synchronized MaturaEventSender sender() {
        if (!made) {
            made = true;
            sender = MaturaEventSender.fromEnv();
        }
        return sender;
    }

    @Override public void init(Config.Scope config) {}
    @Override public void postInit(KeycloakSessionFactory factory) {}

    @Override
    public synchronized void close() {
        if (sender != null) {
            sender.close();
        }
    }
}
