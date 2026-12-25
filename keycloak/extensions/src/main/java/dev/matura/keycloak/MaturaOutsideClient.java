// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import jakarta.ws.rs.core.MultivaluedMap;
import jakarta.ws.rs.core.Response;
import org.keycloak.authentication.RequiredActionContext;
import org.keycloak.forms.login.LoginFormsProvider;
import org.keycloak.models.ClientModel;
import org.keycloak.models.UserModel;
import org.keycloak.sessions.AuthenticationSessionModel;

import java.util.List;
import java.util.Map;

/**
 * The page in the sign-in of an outside MCP client ({@link OutsideClients}): the person says what the program may do for
 * them, in which organisation and for how long, and maturad records it ({@code /internal/v1/outside-client},
 * {@code /internal/v1/outside-consent}). It is the organisation chooser's step for such a client.
 *
 * <p>Unlike the chooser it stays out of nobody's way: no code is issued unless maturad says that the person allowed the
 * program, now or before. A program on the person's own computer is asked about every time, because any program there can
 * say that it is this one.
 */
final class MaturaOutsideClient {

    static final String FORM = "matura-outside-client.ftl";
    /** Authentication-session note: the person allowed the program in this sign-in. */
    static final String ALLOWED_NOTE = "matura.outside.allowed";
    /** The note Keycloak keeps the authorisation request's {@code resource} in, on the client session too. */
    static final String RESOURCE_NOTE = "resource";

    private static final RateLimitedLog FAILURES =
            new RateLimitedLog(org.jboss.logging.Logger.getLogger(MaturaOutsideClient.class));

    private MaturaOutsideClient() {}

    static void evaluate(RequiredActionContext context) {
        AuthenticationSessionModel auth = context.getAuthenticationSession();
        ClientModel client = auth.getClient();
        OutsideClients.narrow(context.getRealm(), client);
        if ("true".equals(auth.getAuthNote(ALLOWED_NOTE)) || (!OutsideClients.loopback(auth.getRedirectUri())
                && present(ask(context)))) {
            auth.removeRequiredAction(MaturaOrganisationChooser.ID);
            return;
        }
        auth.addRequiredAction(MaturaOrganisationChooser.ID);
    }

    /** Whether maturad says that the person allowed the program already. */
    static boolean present(MaturaClient.Answer answer) {
        return answer != null && !answer.refused() && "present".equals(answer.claims().get("consent"));
    }

    static void challenge(RequiredActionContext context) {
        context.challenge(page(context, ask(context), null, null));
    }

    static void process(RequiredActionContext context) {
        MultivaluedMap<String, String> form = context.getHttpRequest().getDecodedFormParameters();
        String decision = form.getFirst("decision");
        if ("refuse".equals(decision)) {
            context.failure("the program was not allowed");
            return;
        }
        if (!"allow".equals(decision)) { // an organisation chosen, or "Try again"
            context.challenge(page(context, ask(context), form.getFirst("organisation"), null));
            return;
        }
        AuthenticationSessionModel auth = context.getAuthenticationSession();
        MaturaClient.Answer answer;
        try {
            answer = MaturaTokenMapper.client().outsideConsent(context.getUser().getId(), auth.getClient().getClientId(),
                    auth.getClient().getName(), auth.getClientNote(RESOURCE_NOTE), form.getFirst("organisation"),
                    form.getOrDefault("permission", List.of()), days(form.getFirst("days")));
        } catch (Exception e) {
            failed(e);
            context.challenge(page(context, null, null, null));
            return;
        }
        if (answer.refused()) {
            // a wrong answer is asked for again; anything else is the page's own text then
            context.challenge(page(context, ask(context), form.getFirst("organisation"),
                    "invalid_answer".equals(answer.refusal()) ? answer.detail() : null));
            return;
        }
        auth.setAuthNote(ALLOWED_NOTE, "true");
        context.success();
    }

    static int days(String chosen) {
        try {
            return Integer.parseInt(chosen);
        } catch (NumberFormatException e) {
            return 0; // maturad refuses it
        }
    }

    /** maturad's answer to the request; null when it cannot be asked. */
    private static MaturaClient.Answer ask(RequiredActionContext context) {
        AuthenticationSessionModel auth = context.getAuthenticationSession();
        try {
            return MaturaTokenMapper.client().outsideClient(context.getUser().getId(), auth.getClient().getClientId(),
                    auth.getClientNote(RESOURCE_NOTE));
        } catch (Exception e) {
            failed(e);
            return null;
        }
    }

    private static void failed(Exception e) {
        if (e instanceof InterruptedException) {
            Thread.currentThread().interrupt();
        }
        FAILURES.failure("a program was not let in, because maturad could not be asked about it", e);
    }

    /** The organisation the page asks about: the one chosen, the only one, or null: the page asks which. */
    static Map<String, Object> organisation(List<Map<String, Object>> offered, String chosen) {
        if (offered.size() == 1) {
            return offered.get(0);
        }
        return offered.stream().filter(o -> o.get("id").equals(chosen)).findFirst().orElse(null);
    }

    @SuppressWarnings("unchecked")
    private static Response page(RequiredActionContext context, MaturaClient.Answer answer, String chosen, String wrong) {
        AuthenticationSessionModel auth = context.getAuthenticationSession();
        ClientModel client = auth.getClient();
        UserModel user = context.getUser();
        String host = OutsideClients.host(client.getClientId());
        String name = client.getName();
        LoginFormsProvider form = context.form()
                .setAttribute("outsideEmail", user.getEmail() != null ? user.getEmail() : user.getUsername())
                .setAttribute("outsideName", name == null || name.isBlank() ? host
                        : name.length() > 80 ? name.substring(0, 80) : name)
                .setAttribute("outsideHost", host)
                .setAttribute("outsideBack", OutsideClients.host(auth.getRedirectUri()))
                .setAttribute("outsideLoopback", OutsideClients.loopback(auth.getRedirectUri()))
                .setAttribute("outsideWrong", wrong == null ? "" : wrong)
                .setAttribute("outsideState", answer == null ? "unavailable" : answer.refused() ? "refused" : "ask")
                .setAttribute("outsideReason", answer != null && answer.refused() ? answer.detail() : "");
        if (answer != null && !answer.refused()) {
            List<Map<String, Object>> offered =
                    (List<Map<String, Object>>) answer.claims().getOrDefault("organisations", List.of());
            form.setAttribute("outsideApp", String.valueOf(answer.claims().get("app_name")))
                    .setAttribute("outsideDays", answer.claims().getOrDefault("days", List.of()))
                    .setAttribute("outsideOrganisations", offered);
            Map<String, Object> organisation = organisation(offered, chosen);
            if (organisation != null) {
                form.setAttribute("outsideOrganisation", organisation);
            }
        }
        return form.createForm(FORM);
    }
}
