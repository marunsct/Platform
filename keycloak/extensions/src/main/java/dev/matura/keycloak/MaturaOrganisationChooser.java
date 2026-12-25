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
 *
 * <p>An organisation the person launched the app in from Matura's portal is an answer given already: maturad returns
 * it as {@code chosen} for this sign-in session and client, and it is used without the page, unless the page was
 * answered later in the session. It is read here only, at an authorisation request, never when a token is refreshed.
 *
 * <p>A sign-in to an outside MCP client asks something else in this step, and fails closed: {@link MaturaOutsideClient}.
 */
public class MaturaOrganisationChooser implements RequiredActionProvider {

    public static final String ID = "matura-select-organisation";
    /** User-session note: the organisation chosen on the page in this sign-in session. */
    static final String SESSION_CHOICE_NOTE = "matura.tenant";
    /** User-session note: when it was chosen on the page, in Unix milliseconds. */
    static final String SESSION_CHOICE_AT_NOTE = "matura.tenant_at";
    static final String FORM = "matura-select-organisation.ftl";
    static final String FIELD = "tenant";
    static final String SEARCH_FIELD = "q";
    /** The page has a search field above this many organisations, and shows at most {@link #SHOWN} of them. */
    static final int SEARCH_ABOVE = 7;
    static final int SHOWN = 200;
    static final String CHOOSE = "@choose";

    private static final Logger LOG = Logger.getLogger(MaturaOrganisationChooser.class);

    /** What to do about the organisation of this sign-in. */
    record Decision(boolean page, String tenant) {
        static final Decision LEAVE = new Decision(false, null);
        static final Decision PAGE = new Decision(true, null);
        static Decision use(String tenant) { return new Decision(false, tenant); }
    }

    /** What was chosen on the page earlier in the sign-in session, and when (Unix milliseconds; 0: unknown). */
    record SessionChoice(String tenant, long at) {
        static final SessionChoice NONE = new SessionChoice(null, 0);
    }

    static Decision decide(String asked, MaturaClient.Choices choices, String sessionChoice, boolean passive) {
        return decide(asked, choices, sessionChoice, 0, passive);
    }

    /**
     * The rule (technical specification §6). {@code asked} is the authorisation request's {@code matura_tenant},
     * {@code sessionChoice} what was chosen on the page earlier in this sign-in session and {@code sessionChoiceAt}
     * when (0: unknown, older than any launch), {@code passive} whether the request said {@code prompt=none}.
     */
    static Decision decide(String asked, MaturaClient.Choices choices, String sessionChoice, long sessionChoiceAt,
                           boolean passive) {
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
        // launched from the portal: used, also with prompt=none, unless the page was answered after the launch
        String launched = choices.chosen();
        if (launched != null && choices.selectable(launched) && !(sessionChoice != null
                && choices.selectable(sessionChoice) && sessionChoiceAt > choices.chosenAt())) {
            return Decision.use(launched);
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
        if (OutsideClients.is(auth.getClient())) {
            MaturaOutsideClient.evaluate(context);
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
        SessionChoice page = sessionChoice(context);
        Decision d = decide(asked, choices, page.tenant(), page.at(), isPassive(auth.getClientNote("prompt")));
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
        if (OutsideClients.is(context.getAuthenticationSession().getClient())) {
            MaturaOutsideClient.challenge(context);
            return;
        }
        MaturaClient.Choices choices = choices(context);
        if (choices == null || choices.items().isEmpty()) {
            context.success();
            return;
        }
        context.challenge(page(context, choices, ""));
    }

    @Override
    public void processAction(RequiredActionContext context) {
        if (OutsideClients.is(context.getAuthenticationSession().getClient())) {
            MaturaOutsideClient.process(context);
            return;
        }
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
        auth.setUserSessionNote(SESSION_CHOICE_AT_NOTE, Long.toString(System.currentTimeMillis()));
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
            // the sign-in session this request belongs to: its id is the tokens' sid, which the launch recorded
            return MaturaTokenMapper.client().tenantChoices(context.getUser().getId(),
                    auth.getClient().getClientId(), idp, auth.getParentSession().getId());
        } catch (Exception e) {
            if (e instanceof InterruptedException) {
                Thread.currentThread().interrupt();
            }
            LOG.warnf("Matura: no organisation choices for client %s, the chooser is skipped: %s",
                    auth.getClient().getClientId(), e.toString());
            return null;
        }
    }

    /** What was chosen on the page earlier in the sign-in session this request belongs to, and when. */
    private static SessionChoice sessionChoice(RequiredActionContext context) {
        AuthenticationSessionModel auth = context.getAuthenticationSession();
        // signed in already, a new request's authentication session has the user session's id
        UserSessionModel session = context.getSession().sessions()
                .getUserSession(context.getRealm(), auth.getParentSession().getId());
        if (session == null || session.getUser() == null
                || !session.getUser().getId().equals(context.getUser().getId())) {
            return SessionChoice.NONE;
        }
        Map<String, String> pending = auth.getUserSessionNotes();
        String chosen = pending.get(SESSION_CHOICE_NOTE);
        String at = chosen != null ? pending.get(SESSION_CHOICE_AT_NOTE) : session.getNote(SESSION_CHOICE_AT_NOTE);
        if (chosen == null) {
            chosen = session.getNote(SESSION_CHOICE_NOTE);
        }
        return new SessionChoice(chosen, millis(at));
    }

    /** A note's Unix milliseconds; 0 (older than any launch) when absent or not a number. */
    static long millis(String note) {
        try {
            return note == null ? 0 : Long.parseLong(note.trim());
        } catch (NumberFormatException e) {
            return 0;
        }
    }

    @Override public void close() {}
}
