// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import jakarta.ws.rs.core.MultivaluedMap;
import jakarta.ws.rs.core.Response;
import org.jboss.logging.Logger;
import org.keycloak.authentication.RequiredActionContext;
import org.keycloak.authentication.RequiredActionProvider;
import org.keycloak.models.UserModel;
import org.keycloak.models.UserSessionModel;
import org.keycloak.sessions.AuthenticationSessionModel;

import java.util.List;
import java.util.Locale;
import java.util.Map;

/**
 * The step {@code matura-select-organisation} (technical specification §6): after a browser sign-in to an app that
 * named no organisation, it asks which one, once per sign-in session, when the person has several. A required action
 * added by {@link #evaluateTriggers} runs after every way of signing in (password, the single sign-on cookie, both
 * identity-provider flows) without any step in the flows.
 *
 * <p>The page only asks. Its answer becomes the client session's {@code matura_tenant}, as if the app had asked for
 * it, and maturad decides at every token whether the person may have it. When maturad cannot say what there is to
 * choose, the step stays out of the way: the token mapper, which fails closed, has the last word.
 */
public class MaturaOrganisationChooser implements RequiredActionProvider {

    public static final String ID = "matura-select-organisation";
    /** User-session note: the organisation chosen on the page in this sign-in session. */
    static final String SESSION_CHOICE_NOTE = "matura.tenant";
    static final String FORM = "matura-select-organisation.ftl";
    static final String FIELD = "tenant";
    static final String SEARCH_FIELD = "q";
    /** The page has a search field above this many organisations, and shows at most {@link #SHOWN} of them. */
    static final int SEARCH_ABOVE = 7;
    static final int SHOWN = 200;
    static final String CHOOSE = "@choose";
    static final String LAST = "@last";

    private static final Logger LOG = Logger.getLogger(MaturaOrganisationChooser.class);

    /** What to do about the organisation of this sign-in. */
    record Decision(boolean page, String tenant) {
        static final Decision LEAVE = new Decision(false, null);
        static final Decision PAGE = new Decision(true, null);
        static Decision use(String tenant) { return new Decision(false, tenant); }
    }

    /**
     * The rule (technical specification §6). {@code asked} is the authorisation request's {@code matura_tenant},
     * {@code sessionChoice} what was chosen on the page earlier in this sign-in session, {@code passive} whether the
     * request said {@code prompt=none}.
     */
    static Decision decide(String asked, MaturaClient.Choices choices, String sessionChoice, boolean passive) {
        if (named(asked)) {
            return Decision.LEAVE;
        }
        String mode = choices.mode();
        if (!"one".equals(mode) && !"several".equals(mode)) {
            return Decision.LEAVE; // fixed or none: nothing to choose
        }
        if (CHOOSE.equals(asked) && choices.items().size() >= 2) {
            return Decision.PAGE; // with prompt=none, Keycloak answers interaction_required
        }
        if ("one".equals(mode)) {
            return Decision.use(choices.preselected());
        }
        if (sessionChoice != null && choices.selectable(sessionChoice)) {
            return Decision.use(sessionChoice);
        }
        return passive ? Decision.use(choices.preselected()) : Decision.PAGE;
    }

    /** Whether the request settled the organisation itself: one it names, or {@code @last}. */
    static boolean named(String asked) {
        return asked != null && !asked.isBlank() && !CHOOSE.equals(asked);
    }

    static boolean isPassive(String prompt) {
        return prompt != null && List.of(prompt.trim().split("\\s+")).contains("none");
    }

    @Override
    public void evaluateTriggers(RequiredActionContext context) {
        AuthenticationSessionModel auth = context.getAuthenticationSession();
        // Only a browser sign-in to an app: the password grant and other token requests run the triggers too, and
        // refuse an account with a pending action. A link that only updates the account ends without signing in.
        if (context.getUriInfo().getPath().endsWith(MaturaTokenMapper.TOKEN_PATH) || auth.getRedirectUri() == null
                || !"openid-connect".equals(auth.getProtocol())
                || auth.getAuthNote("END_AFTER_REQUIRED_ACTIONS") != null) {
            return;
        }
        String asked = auth.getClientNote(MaturaTokenMapper.TENANT_NOTE);
        if (named(asked)) {
            auth.removeRequiredAction(ID);
            return;
        }
        MaturaClient.Choices choices = choices(context);
        if (choices == null) {
            return;
        }
        Decision d = decide(asked, choices, sessionChoice(context),
                isPassive(auth.getClientNote("prompt")));
        if (d.page()) {
            auth.addRequiredAction(ID);
            return;
        }
        auth.removeRequiredAction(ID);
        if (d.tenant() != null) {
            auth.setClientNote(MaturaTokenMapper.TENANT_NOTE, d.tenant());
        }
    }

    @Override
    public void requiredActionChallenge(RequiredActionContext context) {
        MaturaClient.Choices choices = choices(context);
        if (choices == null || choices.items().isEmpty()) {
            context.success();
            return;
        }
        context.challenge(page(context, choices, ""));
    }

    @Override
    public void processAction(RequiredActionContext context) {
        MaturaClient.Choices choices = choices(context);
        if (choices == null || choices.items().isEmpty()) {
            context.success();
            return;
        }
        MultivaluedMap<String, String> form = context.getHttpRequest().getDecodedFormParameters();
        String chosen = form.getFirst(FIELD);
        // only an organisation of this person's that can be chosen now becomes the session's; anything else (a search
        // sent without the script included) shows the page again
        if (chosen == null || !choices.selectable(chosen)) {
            context.challenge(page(context, choices, form.getFirst(SEARCH_FIELD)));
            return;
        }
        AuthenticationSessionModel auth = context.getAuthenticationSession();
        auth.setClientNote(MaturaTokenMapper.TENANT_NOTE, chosen);
        auth.setUserSessionNote(SESSION_CHOICE_NOTE, chosen);
        context.success();
    }

    /** The organisations the page shows: those whose name or slug contains the search, at most {@link #SHOWN}. */
    static List<Map<String, Object>> matching(List<Map<String, Object>> items, String query) {
        String wanted = query.toLowerCase(Locale.ROOT);
        return items.stream()
                .filter(i -> wanted.isEmpty() || (i.get("name") + " " + i.get("slug")).toLowerCase(Locale.ROOT)
                        .contains(wanted))
                .limit(SHOWN)
                .toList();
    }

    private static Response page(RequiredActionContext context, MaturaClient.Choices choices, String search) {
        UserModel user = context.getUser();
        String query = search == null ? "" : search.trim();
        return context.form()
                .setAttribute("maturaEmail", user.getEmail() != null ? user.getEmail() : user.getUsername())
                .setAttribute("maturaChoices", matching(choices.items(), query))
                .setAttribute("maturaPreselected", choices.preselected() == null ? "" : choices.preselected())
                .setAttribute("maturaQuery", query)
                .setAttribute("maturaSearchable", choices.items().size() > SEARCH_ABOVE)
                // whether the page holds the whole list, so that the script may filter it
                .setAttribute("maturaComplete", query.isEmpty() && choices.items().size() <= SHOWN)
                .createForm(FORM);
    }

    private static MaturaClient.Choices choices(RequiredActionContext context) {
        AuthenticationSessionModel auth = context.getAuthenticationSession();
        // the identity provider signed in through just now, if any
        String idp = auth.getUserSessionNotes().get("identity_provider");
        try {
            return MaturaTokenMapper.client().tenantChoices(context.getUser().getId(),
                    auth.getClient().getClientId(), idp);
        } catch (Exception e) {
            if (e instanceof InterruptedException) {
                Thread.currentThread().interrupt();
            }
            LOG.warnf("Matura: no organisation choices for client %s, the chooser is skipped: %s",
                    auth.getClient().getClientId(), e.toString());
            return null;
        }
    }

    /** What was chosen on the page earlier in the sign-in session this request belongs to. */
    private static String sessionChoice(RequiredActionContext context) {
        AuthenticationSessionModel auth = context.getAuthenticationSession();
        // signed in already, a new request's authentication session has the user session's id
        UserSessionModel session = context.getSession().sessions()
                .getUserSession(context.getRealm(), auth.getParentSession().getId());
        if (session == null || session.getUser() == null
                || !session.getUser().getId().equals(context.getUser().getId())) {
            return null;
        }
        Map<String, String> pending = auth.getUserSessionNotes();
        String chosen = pending.get(SESSION_CHOICE_NOTE);
        return chosen != null ? chosen : session.getNote(SESSION_CHOICE_NOTE);
    }

    @Override public void close() {}
}
