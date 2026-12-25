// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import org.keycloak.events.Details;
import org.keycloak.events.Event;
import org.keycloak.events.EventListenerProvider;
import org.keycloak.events.EventType;
import org.keycloak.events.admin.AdminEvent;
import org.keycloak.models.AbstractKeycloakTransaction;
import org.keycloak.models.ClientModel;
import org.keycloak.models.KeycloakSession;
import org.keycloak.models.RealmModel;
import org.keycloak.sessions.AuthenticationSessionModel;

import java.time.Instant;
import java.util.EnumSet;
import java.util.LinkedHashMap;
import java.util.Map;
import java.util.Set;
import java.util.UUID;

/**
 * Reports sign-ins, failed sign-ins and sign-outs to maturad ({@code POST /internal/v1/sign-in-events}), which records
 * them in the audit log of the organisations they concern (docs/review/2026-11-29-backend.md B6). A refused code
 * exchange (a token Matura's rules refused after the sign-in) is reported as a failed sign-in. The event is handed to
 * {@link MaturaEventSender}, which posts it from a thread of its own: a sign-in never waits for maturad. A sign-in or
 * sign-out is handed over once Keycloak has committed it, so that none is reported that did not happen; a failure at
 * once, because Keycloak rolls back what a failed request did. What the person typed as a user name is never sent.
 */
final class MaturaEventListener implements EventListenerProvider {

    /** The event types reported; every other type is left to Keycloak's own event store. */
    static final Set<EventType> REPORTED = EnumSet.of(EventType.LOGIN, EventType.LOGIN_ERROR, EventType.LOGOUT,
            EventType.CODE_TO_TOKEN_ERROR);

    private final KeycloakSession session;
    private final MaturaEventSender sender;

    MaturaEventListener(KeycloakSession session, MaturaEventSender sender) {
        this.session = session;
        this.sender = sender;
    }

    @Override
    public void onEvent(Event event) {
        if (event != null && session != null
                && (event.getType() == EventType.CLIENT_REGISTER || event.getType() == EventType.CLIENT_UPDATE)) {
            narrowOutsideClient(event.getClientId());
        }
        if (sender == null || event == null || !REPORTED.contains(event.getType())) {
            return;
        }
        Map<String, Object> body = body(event, tenantOf(session)); // read now: the request is over at the commit
        if (session == null || !MaturaEventSender.isSignIn(body)) {
            sender.offer(body);
            return;
        }
        session.getTransactionManager().enlistAfterCompletion(new AbstractKeycloakTransaction() {
            @Override protected void commitImpl() { sender.offer(body); }
            @Override protected void rollbackImpl() {}
        });
    }

    /** Keycloak has just read an outside client's document, in this request: the client is set right before it is used. */
    private void narrowOutsideClient(String clientId) {
        RealmModel realm = session.getContext().getRealm();
        if (realm == null || !OutsideClients.isOutsideId(clientId)) {
            return;
        }
        ClientModel client = realm.getClientByClientId(clientId);
        if (OutsideClients.is(client)) {
            OutsideClients.narrow(realm, client);
        }
    }

    @Override
    public void onEvent(AdminEvent event, boolean includeRepresentation) {}

    @Override
    public void close() {}

    /**
     * What maturad is sent for an event: its type and time, the account (only a Keycloak id that is a UUID, which every
     * account Matura knows has), the client, the address, the error, the identity provider signed in through, and the
     * organisation the sign-in was for when it named one.
     */
    static Map<String, Object> body(Event e, String tenant) {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("type", e.getType().name());
        if (e.getTime() > 0) {
            body.put("time", Instant.ofEpochMilli(e.getTime()).toString());
        }
        if (isUuid(e.getUserId())) {
            body.put("user_id", e.getUserId());
        }
        putIf(body, "client_id", e.getClientId());
        putIf(body, "ip", e.getIpAddress());
        putIf(body, "error", e.getError());
        Map<String, String> details = e.getDetails();
        if (details != null) {
            putIf(body, "idp_alias", details.get(Details.IDENTITY_PROVIDER));
        }
        putIf(body, "tenant", tenant);
        return body;
    }

    /**
     * The organisation the sign-in was for: the {@code matura_tenant} parameter of the authorisation request (as the
     * sign-in's authentication session keeps it), or of the token request for a refused code exchange. Null when there
     * is none, or it cannot be read.
     */
    static String tenantOf(KeycloakSession session) {
        if (session == null) {
            return null;
        }
        try {
            AuthenticationSessionModel auth = session.getContext().getAuthenticationSession();
            if (auth != null) {
                String note = auth.getClientNote(MaturaTokenMapper.TENANT_NOTE);
                if (note != null && !note.isBlank()) {
                    return note.trim();
                }
            }
        } catch (RuntimeException ignored) {
            // no authentication session in this request
        }
        return MaturaTokenMapper.requestedTenant(session);
    }

    private static void putIf(Map<String, Object> body, String key, String value) {
        if (value != null && !value.isBlank()) {
            body.put(key, value.length() > 255 ? value.substring(0, 255) : value);
        }
    }

    private static boolean isUuid(String s) {
        if (s == null || s.length() != 36) {
            return false;
        }
        try {
            UUID.fromString(s);
            return true;
        } catch (IllegalArgumentException e) {
            return false;
        }
    }
}
