# In-product assistant: making it intuitive

*2026-11-30 · review and design for the assistant's panel, its cards and its two settings pages, on branch
`launch-readiness` after commit `3a66536`. Planning only: no product code was changed. It builds on
[2026-11-29-assistant.md](2026-11-29-assistant.md) (called "the assistant design" below) and uses the tokens and
components of [2026-11-29-portal-redesign.md](2026-11-29-portal-redesign.md). A feature round for per-organisation
end-user portals and role collections is being planned at the same time; section 11 says how this design takes
them in later.*

The owner's brief: "ui for the assistance is plain and feels unintuitive i want you to research and improve."

## 1. Summary

The assistant works and its safety rules hold, but the panel is a bare chat: a line "What do you need?", a few
identical grey buttons, a text box. It never says what it can do, does not show that it knows which page the person
is on, hides what it is doing behind one grey line, asks for details one free-text question at a time, and shows a
change as a card whose most prominent content is the title and a raw `POST /v1/…` behind "Details". The two
settings pages are long forms in storage order.

The improvement in one paragraph: the panel **says what it can do and offers tasks and questions separately**;
common tasks (invite a person, give access to an app, set up self sign-up, create a workspace) open a **short form
written by the server**, filled with what the assistant already knows, which turns into the **confirmation card**
in place: fill, review, confirm. When the assistant needs one detail it asks a **structured question** (choices
loaded by the server from the organisation's own data, not typed text). Answers show **what was checked** and their
sources, and end with server-written next steps ("Do this: Invite someone"). Every safety rule of the assistant
design stays: nothing changes without the card and the confirm route, no secret is asked for or sent to a model,
and text the model wrote is never treated as the person's own words (section 5.5 closes one gap there that exists
today, finding F7).

Two packages need no server change and can start at once (U0, the panel's layout, states, keyboard and
accessibility; U3, the settings pages). The rest needs additions to the turn protocol (S1, S2), which should wait
for the Go work now in the tree.

## 2. Findings

Read from the code; `Panel.tsx` and the other portal files are under `web/portal/src/assistant/` unless a path is
given.

### 2.1 What makes the panel unintuitive

| # | Finding | Where |
|---|---|---|
| F1 | **The opening says nothing about what the assistant can do.** One line, "What do you need?", then up to four secondary buttons that look alike whether they start a change ("Invite someone") or ask a question ("Who are the owners?"). Whether a suggestion is a task is decided by whether it ends in "?" | `Panel.tsx:351-360`; `suggestions.ts:6-18, 28` |
| F2 | **What is sent to the model is a banner that pushes the content down** until "Got it" is pressed; afterwards it is behind an icon. All four header buttons are icons with their tooltips turned off, so a mouse user never sees their names | `Panel.tsx:285-304` (`tooltip={false}`), `306-325` |
| F3 | **Page awareness is invisible.** Each turn sends the route and the open record, but nothing tells the person, so "this page" and "him" work by surprise or not at all in the person's mind | `Panel.tsx:78-86` |
| F4 | **Progress is one grey line** ("Answering…" or the latest tool's label). The label is replaced by the next one and cleared by any other event, so nothing remains of what the assistant checked; the server's `running`/`done` state is ignored | `Panel.tsx:367`; `chat.ts:135, 145`; `internal/assistant/tools.go:455, 471` |
| F5 | **The view is pinned to the bottom while an answer streams**, so a long answer scrolls away under the reader | `Panel.tsx:94-96, 345-348` |
| F6 | **Questions are plain strings as wrapping buttons, one question per model turn**, and they are not stored: a conversation opened from History shows the person's message followed by nothing where the question or the "Open …" button was | `Panel.tsx:229-243`; `chat.ts:34-53`; `types.ts:22`; `internal/assistant/turn.go:379-385` (only the tool summary and the text are stored) |
| F7 | **A clicked choice is sent as if the person had typed it**, and the server counts every user message as "their own words" when it decides whether a proposal in a tainted turn may go ahead. The choice's text is written by the model. A model steered by injected text can therefore put a name into a choice, and one click satisfies `namedByUser`. The card still carries the taint warning and still needs confirming, so one layer is bypassed, not all | `Panel.tsx:236`; `internal/assistant/turn.go:246-255`; `internal/assistant/propose.go:108-112, 263-287` |
| F8 | **A task is a string of free-text turns.** The instructions tell the model to "ask for whatever is missing"; an invitation needs an address, a role and app roles, so it takes three or four round trips, each a model call that counts against the day's messages, before a card appears | `internal/assistant/prompts.go:21-22`; `tools.go:140-146` |
| F9 | **The card reads like a log entry.** Title, a muted sentence, "Acts on: …", "Details" with the raw method, path and JSON, and two generic buttons "Confirm" and "Cancel". It does not say that it expires in ten minutes until it has. Outcomes are small bold text ("Done.", "Not done.") with no colour, no link to the record and no next step; a sensitive card differs only by its border | `ActionCard.tsx:12-19, 38-44, 49-63, 76-86` |
| F10 | **A handoff lists values the person must retype** ("To enter there:" and a list). Only the invitations page takes anything from the link | `Panel.tsx:141-166` |
| F11 | **Every notice looks the same**, whether "3 messages left" or "the assistant is unavailable": a grey box. A failed message cannot be retried except by typing it again, and "Stopped. The assistant may still finish the answer." leaves the person unsure what happened | `Panel.tsx:256-266`; `chat.ts:168, 190, 203` |
| F12 | **History replaces the conversation without a way back that looks like one** (the same icon toggles it). No search, no grouping by date, no word on how long conversations are kept, and "Loading…" as text | `Panel.tsx:299-301, 326-337`; `History.tsx:43-65` |
| F13 | **The composer** is two fixed rows that scroll inside instead of growing, gives no hint that Enter sends, and Escape closes the docked panel even while an answer is streaming. Where the assistant is off, the only sign is a small line above a disabled field | `Panel.tsx:275-277, 377-400` |
| F14 | **Screen readers hear the stream in pieces**: the answer's text changes inside a `role="log"` region on every delta, and the activity line is in the same region. Focus does not move to a question or a card when one arrives | `Panel.tsx:339-344, 367`; `chat.ts:143` |
| F15 | **The panel is 380 px wide, always.** Wider content (a list of members, a code block) cannot be given room, and the docked panel appears and disappears in one frame | `Panel.tsx:418, 422` |
| F16 | **Nothing shows from outside that something is waiting.** Close the panel while a card waits or an answer is being written, and the top bar's button looks as before | `web/portal/src/app/AssistantGate.tsx:39-53` |
| F17 | **The planned "Ask about this page" link in empty and error states was not built.** Only the command palette opens the assistant with a question | assistant design §12.3; `web/portal/src/app/CommandPalette.tsx:47, 154` are the only callers of `useAssistantOpener` |

### 2.2 The settings pages

| # | Finding | Where |
|---|---|---|
| F18 | **Organisation settings:** a select with "The installation's default / On / Off" that does not say what the default currently is; what is sent is one dense paragraph | `web/portal/src/pages/settings/Assistant.tsx:14, 57-66, 77-80` |
| F19 | **Model configuration (operators):** nine fields in one column, in the order they are stored, not the order one sets them up. "Where answers come from" is required to turn the assistant on but is the fifth field and is learned from a refusal. Three buttons (Test connection, Save, Turn on or Turn off) need a footnote to tell them apart. What the assistant may do, the most consequential choice, is a select; effort shows raw values such as `xhigh`; today's use is a plain list although a daily budget exists; the status and "Turn off" are a page apart | `web/portal/src/operator/Assistant.tsx:157-184, 311-460, 467-484` |

### 2.3 What is good and stays

The server-written card and its single-use confirmation; the shown-once dialog for one-time values; the Markdown
renderer that builds React elements and allows links only to portal pages and cited documentation; the secret
check before sending (`Panel.tsx:39, 105`); re-reading the conversation when the stream drops (`chat.ts:206-219`);
the draft surviving a close; nothing drawn and no code fetched where the assistant is off.

## 3. What was taken from research

Public design guidance and published product documentation, read on 2026-11-30. Search queries were generic;
nothing about the owner or the project was sent.

| Lesson | Source | Used in |
|---|---|---|
| The opening message names the topics and tasks the assistant covers, without overpromising, is tailored to the current page, and says when the assistant can see the page | NN/g, "AI Chatbots: 10 Design Guidelines" (Kenderova, Rosala, Kohler, 2026-04-24), guideline 3 | 4.3 |
| Suggested questions are buttons, at the start and after answers; repetitive or irrelevant follow-ups feel pushy | same, guideline 4 | 4.3, 4.4 |
| Do not scroll the reader to the end of a long answer; keep the start of the new message in view | same, guideline 7 | 4.4 |
| Let people resize the chat; keep it reachable across pages and easy to return to; use progressive disclosure to keep the chat short | same, guidelines 2, 6, 8 | 4.1, 4.4, 4.6 |
| Three kinds of suggestions: use-case (what it can do), autocomplete, follow-up (the most useful). Suggestions must be specific and relevant to the task and the person | NN/g, "Prompt Suggestions" (Moran, Neusesser, 2025-04-25) | 4.3, 4.4 |
| Pills for short phrases; cards for a small number of tasks, with a short description. Curate by hand; tailor to role | NN/g, "Designing Use-Case Prompt Suggestions" (Neusesser, Moran, 2025-06-27) | 4.3 |
| Controls around the input help discovery; unlabelled icons hurt it (from the search excerpt of the article) | NN/g, "Adding UI Controls to Prompting" | 4.1 |
| Make clear what the system can do and how well; support efficient dismissal and correction; scope services when in doubt (disambiguate before acting); make clear why the system did what it did. The titles of guidelines 8 to 11 were confirmed from the library pages; 1 and 2 are quoted from memory of the 2019 paper, which the fetched page did not list | Microsoft HAX Toolkit, Guidelines for Human-AI Interaction | 4.3, 4.5, 4.6 |
| People need a correct mental model at first use; trust should be calibrated, not maximal | Google PAIR, People + AI Guidebook, "Mental Models" and "Explainability + Trust" | 4.3, 4.4 |
| A server asks for input with a **flat schema of primitive fields** (text with a format, number, yes/no, one of, several of, each with a title, description and default); three outcomes (accept, decline, cancel); the person can review and change answers before sending; the form says who asks; **secrets must never be asked for in a form** and go through another channel | Model Context Protocol specification 2025-11-25, "Elicitation" | 5.2, 5.3 |
| Clarifying questions as one to four questions, each with a short header and two to four options that have a label and a description, single or multiple choice, and always a free-text "Other" | Claude Agent SDK documentation, "Handle approvals and user input" (`AskUserQuestion`) | 4.5, 5.2 |
| A tool call has visible states (input being written, waiting for approval, done, failed, denied), each drawn; an approval that the browser reports must be verified by the server, because a changed client can forge it | AI SDK documentation, "Chatbot Tool Usage" | 4.4, 4.6, 5.5 |
| Mark what the AI produced, and attach a short explanation of where it came from | IBM Carbon, "Carbon for AI" (AI label and explainability popover) | 4.2, 4.6 |
| A welcome prompt before the first message; quick replies as a small group of labels (five visible); sources as cards rather than bare links (from search excerpts; the pages themselves did not load) | PatternFly, ChatBot extension design guidelines | 4.3, 4.4 |
| "Presents changes for your review before applying them"; reachable from every page | Shopify Help Center, "Sidekick" | 4.6 |
| An app puts buttons, menus and inputs into a message as structured blocks instead of asking for text | Slack, Block Kit documentation | 4.5 |
| `role="log"` is polite and not atomic; new entries are appended at the end; never make a chat log atomic | MDN, "ARIA: log role" | 4.9 |
| Targets at least 24 by 24 CSS pixels; status changes that do not take focus must reach assistive technology (from the search excerpts of the Understanding pages) | W3C, WCAG 2.2, SC 2.5.8 and 4.1.3 | 4.9 |

Addresses: `nngroup.com/articles/ai-chatbots-design-guidelines/`, `nngroup.com/articles/prompt-suggestions/`,
`nngroup.com/articles/designing-use-case-prompt-suggestions/`, `nngroup.com/articles/prompt-controls-genai/`,
`microsoft.com/en-us/haxtoolkit/ai-guidelines/`, `pair.withgoogle.com/chapter/mental-models/`,
`modelcontextprotocol.io/specification/2025-11-25/client/elicitation`,
`code.claude.com/docs/en/agent-sdk/user-input`, `ai-sdk.dev/docs/ai-sdk-ui/chatbot-tool-usage`,
`carbondesignsystem.com/guidelines/carbon-for-ai/`, `patternfly.org/patternfly-ai/chatbot/overview/design-guidelines`,
`help.shopify.com/en/manual/shopify-admin/productivity-tools/sidekick`, `docs.slack.dev/block-kit/`,
`developer.mozilla.org/en-US/docs/Web/Accessibility/ARIA/Reference/Roles/log_role`,
`w3.org/WAI/WCAG22/Understanding/target-size-minimum.html`, `w3.org/WAI/WCAG22/Understanding/status-messages`.

Not taken: voice input, images in answers, sharing a conversation, and rating answers (section 10, decision 5).

## 4. The design

### 4.1 Layout

The panel keeps its three forms: docked beside the page from 1280 px, a sheet from the right below that, the whole
screen on a phone. Four regions, top to bottom:

| Region | Content |
|---|---|
| Header, 48 px | The organisation's seal, "Assistant" with the organisation's name below. Then **New conversation** and **History** as icon buttons **with tooltips**, a **More** menu (About and privacy; Keyboard shortcuts; Assistant settings, for owners and admins), **Close**. In History the header becomes a back arrow and "Conversations" |
| Body | One of: the welcome (4.3), the conversation (4.4), History (4.8). It scrolls; the header and composer do not |
| Context line | Above the composer, one caption line: `On: Members` as a chip with a cross. Removing it sends no page hint for this conversation. With a record open: `On: Members · one member open`. This is the visible half of page awareness (F3) |
| Composer | A text area that grows from one row to eight, then scrolls; Send, or Stop while an answer arrives. Below it one caption line: where answers come from (the operator's label, cut to one line) and a link "What is sent?" that opens About and privacy in a popover. While the field has focus on a device with a keyboard, the line's right end reads `Enter sends · Shift Enter new line` |

Width: 400 px by default when docked. The left edge is a `role="separator"` handle: drag, or Arrow Left and Arrow
Right with focus on it, between 360 and 640 px; a double click or Home resets it. The width is kept per browser
(`localStorage`, key `matura.portal.assistant.width`) and applied by setting the custom property `--assistant-w`
through the element's `style` object (CSSOM), which the portal's `style-src 'self'` allows; no `style` attribute is
written into markup. The sheet is `min(440px, 100vw)` and not resizable.

The top bar's button gains a small dot (the accent colour, 6 px) when the panel is closed and either a proposal is
waiting or an answer finished after the panel was closed; its accessible name then ends in ", 1 change waiting" or
", new answer" (F16).

### 4.2 Visual treatment (existing tokens only)

| Element | Treatment |
|---|---|
| Panel | `bg-bg-elevated`, `border-l border-border` when docked, `--shadow-3` as a sheet. No new colour |
| The person's message | Right-aligned, `bg-accent-subtle`, `rounded-md`, indented from the left (as today) |
| The assistant's answer | No bubble, full width. Each answer starts with a caption row: the Sparkles icon (`size-3.5`, `text-accent-text`) and "Assistant" in `text-caption text-fg-muted`. This is the mark for what a model wrote; server-written cards and forms do not carry it |
| Server-written cards and forms | `Card` (`--shadow-1`, `rounded-md`, `bg-bg-elevated`) with a caption row naming its kind: "Form", "Change to confirm", "Sensitive change", "Done". A sensitive card has `border-danger` and a `ShieldAlert` icon in `text-danger` |
| Task suggestions | Cards in a two-column grid (one column under 360 px of panel width): icon in a 28 px `bg-accent-subtle rounded-sm` square, label in `text-body font-medium`, one line of description in `text-small text-fg-muted` |
| Question suggestions and follow-ups | Pills: `rounded-full border border-border bg-bg-subtle px-3`, height `--control-h-sm`, `text-small` |
| Steps ("what was checked") | `text-small text-fg-muted`; a `Spinner` while running, a `Check` (`text-success`) when done, an `X` (`text-danger`) when refused |
| Sources | Numbered chips as today (`rounded-full border bg-bg-subtle text-caption`) with a `FileText` icon; at most three, then "+2 more" which expands in place |
| Notices | `InlineAlert` with a tone: `info` for limits and hints, `warning` for a dropped connection or a stop, `danger` for a failure. No bare grey boxes |
| Outcome of a change | A bar across the card's foot: `bg-success-subtle` with `Check` for done, `bg-danger-subtle` with `X` for not done, `bg-bg-muted` for cancelled or expired |

Icons come from `lucide-react`, which the portal already ships. No font, image or dependency is added.

### 4.3 The welcome (a new conversation)

- A heading, `text-heading`: "How can I help with {organisation}?"
- One sentence that states the capability at the installation's level, so that nobody has to find it by trial:
  - `all`, owner or admin: "I answer from Matura's documentation, look things up in {organisation}, and prepare
    changes for you. Nothing changes until you confirm it."
  - `all`, member: "I answer from Matura's documentation and look things up in {organisation} with your
    permissions."
  - `read`: the member sentence, then "I cannot make changes here; I show you the page instead."
  - `answers`: "I answer from Matura's documentation. I cannot see {organisation}'s data."
- **Do** (only for those who may change things, and only at level `all`): up to four task cards. A task card
  starts its form at once, without a model call (5.3). Which tasks are offered first depends on the page.
- **Ask**: up to three question pills for the page, then "What can I do here?".
- The first time in this organisation, a quiet `Card` below the suggestions, not a banner above them: the
  operator's label in `font-medium`, the two sentences on what is sent, and no button. It goes with the first
  message and stays reachable under "What is sent?" (F2).

`suggestions.ts` changes shape from a list of strings to `{ tasks: TaskId[]; questions: string[] }` per page;
`docs/assistant/screens.json` follows, and the test that holds one to the other stays.

### 4.4 The conversation

**While it works.** Until the first event: three dots pulsing after "Thinking". Each `tool` event adds a step line
("Searching the documentation", "Reading the member list"); a step shows a spinner while `running` and a check
when `done`. When the answer's text starts, the steps fold into one line above it, "Checked 3 things", a
disclosure that opens the list (F4). After a stop or an error the steps stay open, so that what was done is
visible.

**Scrolling.** When the person sends a message, their message is scrolled to the top of the body and the answer
grows below it. The view follows the growing answer only while its first line is still visible; after that it
stays, and a round button "↓" (label "Go to the latest") appears at the body's lower edge. It never jumps while the
person is scrolling or selecting text (F5).

**Under a finished answer.** Sources; then, on hover or focus of the answer, a row of two quiet icon buttons with
tooltips: Copy, and Ask again (which sends the same message again; only on the last answer). Then **next steps**:
up to three items written by the server, never by the model (5.4): a task ("Do this: Invite someone"), or a page
("Open Members"). They are shown only under the last answer and go when the person sends something.

**A stop.** Pressing Stop ends the stream and shows a `warning` notice: "You stopped this answer." with "Check
whether it finished" (the existing re-read). The sentence about the server possibly finishing moves into that
button's result.

**A failure.** A `danger` notice with the server's sentence and **Try again**, which resends the message that
failed; the composer gets the text back as today when the message was not taken.

### 4.5 Structured input

Two things, for two situations.

**A question** (`ask`, when the assistant needs one or two details in the middle of a conversation). Drawn as a
server-written card with the caption "Question":

| Kind | Options | Drawn as |
|---|---|---|
| one of | 2 to 4, with descriptions | `RadioCards`; choosing one answers at once |
| one of | 5 to 7 | a radio list with a **Continue** button |
| one of | 8 or more (members, apps) | `Combobox` with search, then **Continue** |
| several of | any | checkboxes (a `Combobox` with chips above 7), then **Continue** |
| short text | none | one `Input` with the right type (`email`, `text`), then **Continue** |

Every question card has "Something else…" as a last quiet button, which puts focus into the composer: the free
answer remains possible. Up to three questions may arrive in one card, answered together with one **Continue**.
Options that name things of the organisation (members, apps, roles, workspaces) are **loaded by the server** and
carry ids, so the assistant is told exactly which member was meant instead of guessing from a first name. Once
answered, the card shrinks to one line per question, "Role · Admin", and the person's bubble shows the same words.

**A task form** (for the tasks the assistant knows how to do end to end). A server-written card with the caption
"Form" and the task's title; its fields, labels, help texts, choices and defaults come from the server's task
registry (5.3), never from the model. The model, or a task card on the welcome, only starts it and may fill in
what is already known; a value the assistant filled in carries a small "Suggested" tag until the person changes or
keeps it. Rules:

- At most five fields per step. A task with more has steps, shown as a stepper in the card's head ("1 Who ·
  2 Access · 3 Review"); **Back** and **Continue** move between them and keep the values.
- The last step is always **Review**: the form's fields fold away and the confirmation card (4.6) takes their
  place, inside the same card. **Edit** on the review returns to the fields (the waiting proposal is cancelled and
  a new one is made on the next Continue).
- Errors are shown at their fields, from the server's validation, in the kit's `Field` error style; nothing is
  lost.
- **Cancel** closes the form ("Cancelled. Nothing was changed.").
- The composer stays usable while a form is open; a form is not a dialog.
- A form has no field for a secret, of any kind (5.5).

### 4.6 The confirmation card

In reading order:

1. Caption row: "Change to confirm" or "Sensitive change", and at the right "expires in 8 min" in `text-caption`,
   updated each minute, in `text-warning` during the last minute (F9).
2. The title in `text-body font-semibold` (server-written, as today).
3. **Facts** as a two-column list: "Who · ben@acme.example", "Organisation role · Admin", "App access · Notes,
   editor". Written by the server from the stored request (5.4). Where the server sends none, the summary sentence
   alone is shown, as today.
4. The summary sentence: what happens, in the portal's own words.
5. The taint warning, where it applies, as today.
6. "Why the assistant suggests this": the model's reason, folded by default, labelled as the assistant's.
7. "Technical details": method, path and body, folded, last.
8. Buttons: the primary one names the act ("Send invitation", "Give access", "Create link"), from the server;
   "Confirm" where none is sent. **Cancel**. For a sensitive change, the typed word above them, as today. Where
   the card came from a form, **Edit**.

After the decision the card keeps its title and facts and replaces the buttons with the outcome bar (4.2):

- done: "Done." with a link to the page where the result is ("Open Invitations"), then next steps ("Invite
  another", "Give them access to an app");
- not done: the API's sentence, and **Edit and try again** (from a form) or **Propose it again** (record changed);
- cancelled or expired: the card folds to one muted line, "Invite ben@acme.example · cancelled", so that old
  proposals stop filling the conversation.

Several ordinary changes of one answer keep their single "Confirm all N changes" card, restyled as above and
listing each title; sensitive ones are never batched (unchanged).

### 4.7 Handoff, errors, limits and off states

**Handoff.** A card with the caption "Done on a page": one sentence saying why ("This needs a secret typed in, so
it is done on the page, not here." / "Only an operator can do this." / "The assistant may not propose this
here."), the button "Open {page}", and the values the assistant gathered. Where the page takes them from the link
(first: the invitation dialog, the sign-up link dialog, the non-secret fields of single sign-on), the line reads
"Filled in for you: Name, Domain". Elsewhere each value has a copy button (`CopyField`) instead of a list to
retype (F10).

| State | What is shown |
|---|---|
| Installation has no assistant | Nothing, and no code fetched (unchanged) |
| Off in this organisation, viewer may turn it on | Nothing in the top bar. The command palette offers "Turn on the assistant" (to Settings › Assistant) to owners only |
| Off in this organisation, others | Nothing |
| Turned off while the panel is open | The composer is replaced by an `info` notice across its place: "The assistant was turned off for {organisation}. Your conversations are kept until they expire." Owners get "Open Settings" |
| Ten or fewer messages left today | The context line shows "7 messages left today" at its right end |
| None left | The composer is replaced by a notice: "You have reached today's limit of messages. It starts again tomorrow." Task cards and forms still work: they use no model (5.3) |
| Model unavailable | A `danger` notice in the conversation with Try again; "The rest of the portal works as usual." |
| The model declined | The text shown so far is removed (unchanged) and an `info` notice offers the relevant page when the server names one |
| Conversation too long | `info` notice with "Start a new conversation", which carries the last message over into the composer |
| Connection dropped | `warning` notice; the conversation is read again by itself once, then offers "Check again" |

**"Ask about this page"** (F17) is built as planned: the kit's `EmptyState` and the error state of `QueryView`
take an optional quiet link, shown only where `useAssistantOpener()` gives an opener, that opens the panel with
"What can I do on this page?" (empty) or "Why can I not see this page?" (error) in the composer, not sent.

### 4.8 History

A view of its own inside the panel: back arrow, "Conversations", and at the right a menu with "Delete all". A
search field filters titles as one types. Conversations are grouped under "Today", "Earlier this week" and
"Older", each row with its title, the time, and "kept until 30 Dec" in `text-caption`; the open conversation is
marked. Delete is on each row (visible on hover and focus, always visible on touch). Skeleton rows while loading;
the kit's `EmptyState` ("No conversations yet") when there are none. Arrow keys move between rows; Enter opens;
Escape or the back arrow returns to the conversation.

### 4.9 Keyboard, focus and accessibility

| Key | Does |
|---|---|
| `Ctrl J` / `⌘J` | Opens the panel with focus in the composer; closes it (unchanged) |
| `Enter`, `Shift Enter` | Send; new line (unchanged) |
| `Escape` | While an answer streams: stops it. Otherwise, docked: closes the panel; in History: goes back |
| `Arrow Up` in an empty composer | Brings back the last message sent, to edit and send again |
| `1` to `9` with focus in a question's options | Chooses that option |
| `Tab` | Order: header, body (the log is focusable and scrolls with arrows), context line, composer |

Focus: when a question or a form arrives and the composer is empty and has focus, focus moves to its first
control; otherwise it stays where it is and the card is announced. After Confirm, focus moves to the outcome bar
(`tabIndex={-1}`), so that it is read; after Cancel, to the composer. Opening History moves focus to the search
field; going back returns it to the History button.

Announcements (F14): the log keeps `role="log"` with `aria-relevant="additions"`. A streaming answer changes text
inside an existing element, which is then not announced; when the answer ends, the element is replaced by the
finished one (a new key), which is announced once, whole. Each step is a new element, announced once. No second
live region is added to the page. This is to be checked by hand with NVDA and VoiceOver once, since readers
differ.

Every icon button has a name and a tooltip. Targets are at least 28 px (`--control-h-sm`), 36 px on touch
(`pointer: coarse`), above the 24 px minimum. The stepper is a list with `aria-current="step"`. Options are native
radios and checkboxes inside a `fieldset` with the question as `legend`. Colour is never the only sign: each tone
has its icon and its word.

### 4.10 Mobile

Full screen, as today. Task cards in one column; options as full-width rows of `--row-h` (44 px); eight or more
options open the `Combobox` as a list filling the sheet. The composer sits above the on-screen keyboard (the sheet
is sized in `dvh` and adds `env(safe-area-inset-bottom)`). Following a link or "Open {page}" closes the sheet
(unchanged); the dot on the top bar's button (4.1) is how the person finds a waiting card again. The resize handle
and the key hint are not shown.

### 4.11 Motion

All with the existing duration and easing tokens; under `prefers-reduced-motion` the tokens already shorten to
80 ms and the three looping animations below stop.

| What | Motion |
|---|---|
| A new row in the conversation | Fades in and rises 4 px, `--dur-enter`, `--ease-enter` (the kit's `fade-in` plus a transform) |
| Docked panel opening and closing | The panel slides 16 px and fades, `--dur-move` in, `--dur-exit-move` out, with `usePresence`; the page's width changes in one step (no animated layout) |
| Form step to step, form to review | The leaving fields fade out (`--dur-exit-enter`), the entering ones fade in; the card's height is not animated |
| Thinking dots | Three dots, opacity 0.3 to 1, 1.2 s loop, staggered |
| Streaming caret | A 2 px bar after the last character, blinking once a second; removed when the answer ends |
| Step done | The spinner is replaced by the check without motion |
| Outcome bar | Fades in, `--dur-enter`; no confetti, no bounce |

The keyframes go into `web/portal/src/styles.css` beside `fade-in`; nothing is animated from script.

### 4.12 Flows for the common tasks

**Ask how something works.** On Single sign-on the person presses the pill "How do I set up single sign-on?".
Steps appear ("Searching the documentation", "Reading Set up single sign-on"), fold into "Checked 2 things", and
the answer streams with two sources. Under it: "Open Single sign-on" (already there, so left out) and nothing
else, because connecting a provider needs a secret. Had the answer been about invitations, the next step would be
"Do this: Invite someone".

**Invite a person.** *From the welcome:* the task card "Invite someone" opens the form at once: Email, Organisation
role (radio cards: Member, Admin, Billing, Owner, with one line each; Member chosen), and "Also give access to
apps" (optional: app and role pairs from the organisation's enabled apps). Continue shows the review: "Invite
ben@acme.example as admin", facts, **Send invitation**. Done: the shown-once dialog with the invitation link where
the API returns one, then "Open Invitations" and "Invite another". Two clicks and one typed address; no model
call. *From a sentence:* "invite ben@acme.example as admin" makes the model call `start_task` with both values;
the same form opens with them filled and tagged "Suggested", focus on Continue.

**Give someone access to an app.** "Give Mia access to Notes" → the model starts the task "Give access to an app"
with what it has. Person: a `Combobox` of members (the server found two called Mia, so it is left empty with "mia"
typed in the search); App: Notes, suggested; Role: the roles of Notes, the default role marked; Workspace: shown
only when the app is workspace-scoped. Review: "Give Mia Member (mia@acme.example) the role editor in Notes" →
**Give access** → "Done. She has it at her next sign-in, within about five minutes." with "Open App access".

**Set up self sign-up.** A sensitive task, so the form has three steps. *1 Who may join:* allowed email domains
(optional), whether an unverified address is enough (only where the plan allows it), expiry and maximum uses.
*2 What they get:* whether the apps' default roles are granted, and optional app roles. *3 Review:* the sensitive card,
"Make a sign-up link that lets people join without an invitation", facts, the line "Anyone with the link who
meets these rules becomes a member", and the organisation's name to type. **Create link** → the link in the
shown-once dialog, then "Open Sign-up links". If self sign-up is not allowed by the plan, the form does not open:
a handoff card says so and offers the page that explains it.

### 4.13 The two settings pages

**Organisation › Settings › Assistant** (F18). Three radio cards instead of the select: "Follow the installation
(currently on)", "On", "Off"; the first names what the default resolves to, from `status.enabled` when the setting
is `default`. Below, three short rows with icons instead of the paragraph: **What is sent** (what people type and
what the assistant reads to answer: names, addresses and roles can be among it); **What is never sent** (secrets,
keys, one-time links); **Who sees conversations** (only the person who had them; changes are in the audit log,
marked). Then the operator's label, the month's meter, and a button "Open the assistant" where it is on.

**Installation › Assistant** (F19). One page, three numbered sections in the order of setting it up, with a status
card on top.

- **Status card:** badge and sentence as today; the address requests go to; **Turn off** as a button in this card
  when on; today's use as a `Meter` against the daily token budget, with messages and tool calls as a caption.
- **1 Connect a model:** provider as radio cards (as today), address, model name, key, and **Test connection**
  here, with its result directly under the button. The key's "set on …, fingerprint …" row stays.
- **2 What it may do:** radio cards with a sentence each: "Answer from the documentation", "Also look things up
  in the organisation", "Also prepare changes (each one is confirmed by the person)". Then "For organisations that
  have not chosen" as radio cards: Automatic (with its rule in the description), On, Off.
- **3 What people are told:** "Where answers come from", **prefilled** from the provider and model ("Model:
  claude-…, at Anthropic"; "Model: llama…, running on this installation") and editable, with a preview of the line
  exactly as the panel shows it.
- **Advanced**, folded: effort with words ("Default", "None", "Low", "Medium", "High", "Extra high", "Maximum"),
  the refusal fallback.
- **One primary button** in a bar at the foot: "Turn on" while off (it saves too, as today), "Save changes" while
  on and something changed; disabled with nothing to save. The footnote goes.
- First time (nothing configured): the status card is replaced by a short empty state, "The assistant is not set
  up. Three steps: connect a model, choose what it may do, turn it on."

No change to the API of either page; the write-only key, the conditional save and the refusal at its field stay
as they are.

## 5. What the server and the model protocol add

All additions keep the stream's shape (server-sent events over the turn's POST) and the rule that the browser is
never trusted: every value that comes back is validated against what the server stored.

### 5.1 Stored widgets (fixes F6)

A new message role `widget`, content a sealed JSON object with a `type`: `ask`, `form`, `handoff` or `next`. The
conversation's `GET` returns them among `messages` with a `widget` field, in order, so that a conversation opened
from History shows the question, the form (as filled, or as answered), the button and the next steps again.
Widgets are left out of what is sent to the model, like the notes today; the model's own record of having asked is
the tool summary. Needs a migration (the role's check) and the export, deletion, purge and retention paths, which
already carry the table.

The tool summary gains the labels of the steps, so that "Checked 3 things" survives a reload: `messages[].steps:
[{label, state}]` on the assistant's message. Labels are the catalogue's summaries and documentation titles, as
today; they hold no tenant data.

### 5.2 `ask`, version 2

The model's tool (strict schema, every property required, optional ones nullable, as the other tools):

```
ask({
  questions: [{                      // 1 to 3
    header:   string,                // at most 16 characters, shown as the line's label once answered
    question: string,                // at most 300
    kind:     "one" | "many" | "text",
    options:  [{ label: string, description: string | null }] | null,   // at most 12; null with a source
    source:   "members" | "apps" | "app_roles" | "workspaces" | "tenant_roles" | null,
    source_arg: string | null,       // the app's slug, for app_roles
    format:   "text" | "email" | null   // for kind text
  }]
})
```

With a `source` the **server** loads the options through the dispatcher as the person (the same reads as
`list_members` and the others; a 403 fails the tool call), at most 50, each `{value: id, label, description}`.
The model is not shown them: its tool result is "the question is shown with 14 members to choose from". Fewer
personal data reach the model than with `list_members` today, and names need no guessing.

The event: `ask` with `{id, questions: [{header, question, kind, options: [{value, label, description}], format}]}`
and, for one release, the old `choices` (labels of the first question) so that a cached older panel still works.

The answer is a turn: `POST …/turns` with `{answer: {ask_id, values: [[…], …], other: string | null}}` in place of
`message`. The server checks that the ask is the conversation's latest and unanswered and that each value is one of
its options, and writes the user message itself: "Role: Admin". The message is stored with `origin: "choice"`.
`other` (what the person typed instead) is stored as `origin: "typed"`. Text for a `text` question is typed by the
person and is `typed`.

An option's label from a `source` is text written in the organisation: answering with it taints the turn, exactly
as reading the list does today.

### 5.3 Tasks: forms the server writes

A registry, `internal/assistant/tasks.yaml`, loaded and checked at start beside the catalogue. One entry:

```yaml
invite_member:
  title: "Invite someone"
  description: "Send an invitation by email, with a role."
  icon: user-plus
  operation: createInvitation
  roles: [owner, admin]            # who is offered it; the API decides in the end
  steps:
    - title: "Who"
      fields:
        - {name: email, label: "Email address", kind: email, to: body.email, required: true, outward: true}
        - {name: tenant_role, label: "Organisation role", kind: one, source: tenant_roles, to: body.tenant_role, default: member}
        - {name: app_roles, label: "Also give access to apps", kind: pairs, source: apps, then: app_roles, to: body.app_roles, optional: true}
  next: [invite_member, grant_app_role]
```

Field kinds: `text`, `email`, `number`, `date`, `switch`, `one`, `many`, `pairs` (a choice and a dependent choice,
repeated). No kind for a secret exists. A start-up check (and a test) refuses a registry in which a field's name
or label looks like a secret (`catalogue.NameLooksSecret`), whose operation is not `change` or `sensitive` in the
catalogue, or whose `to` paths do not exist in the operation's OpenAPI schema.

First tasks: `invite_member`, `grant_app_role`, `create_signup_link`, `create_workspace`. Then, cheaply,
`change_member_role`, `enable_app`, `resend_invitation`.

| Route or tool | Does |
|---|---|
| Tool `start_task({task, prefill: [{name, value}]})` | For the model. Emits `form` and stores the widget. Prefill is checked field by field: unknown names are dropped; a value for a choice must match exactly one option by id or label, or it becomes the search text; secret-looking values are dropped. Result to the model: "the form is shown; end your turn" |
| `POST …/assistant/conversations/{id}/tasks` `{task}` | For the panel's task cards and next steps. The same form, empty. No model call, not counted as a message, under the ordinary API rate limit |
| `POST …/assistant/conversations/{id}/tasks/{form_id}:submit` `{values}` | Validates (errors per field in the problem response, `fields: {name: detail}`), builds the request, and runs the **same proposal path as `propose`**: catalogue class, OpenAPI validation, card, taint rule, limits. Answers with the action. Nothing is executed |
| `POST …/assistant/conversations/{id}/tasks/{form_id}:cancel` | Marks the form cancelled |
| existing `…/actions/{id}:confirm`, `:cancel` | Unchanged. Confirming is still its own request |

The `form` event and widget: `{id, task, title, steps: [{title, fields: [{name, label, help, kind, required,
options, options_by, default}]}], values, suggested: [names], state}`. Options come with the form; dependent
options (`options_by`, the roles of each app) come with it too, capped at 50 by 20, so that the form needs no
further request.

A note for the model is stored when a form is submitted or cancelled (role `outcome`, as for confirmations):
"the person filled the form invite_member; a proposal is waiting", so that the next turn knows.

The instructions (`prompts.go`) change one rule: "Requests to do something: if a task exists for it, call
start_task with what you already know. Otherwise ask for what is missing with ask, giving a source where the
answer is a member, an app, a role or a workspace." The product map lists the tasks.

### 5.4 Smaller additions

| Addition | Shape | Written by |
|---|---|---|
| Facts on a card | `card.facts: [{label, value}]` | the server, from the stored body and the names it resolved for the title |
| The button's verb | `card.action: string` | the catalogue entry (`action: "Send invitation"`) |
| Where the result is | `card.page: string` | the catalogue entry's existing page |
| Origin of a card | `action.form_id` | the server; shows Edit |
| Next steps | event and widget `next: [{kind: "task" \| "page", id, label}]`, at most three | the server only: tasks whose operation's `doc` is among the answer's cited sections; the task's or catalogue entry's `next` after a confirmation; never a page the person is on |
| Why a handoff | `handoff.why: "secret" \| "operator" \| "level" \| "class"`, `handoff.prefill: boolean` | the server |
| Tone of an error | `error.retry: boolean` beside `code` and `detail` | the server |

### 5.5 The safety rules, unchanged and where they tighten

| Rule | How it holds with the additions |
|---|---|
| Confirmation before every change | Submitting a form creates a proposal and nothing else; the change runs only through `:confirm`, single-use, bound to the person, refused after expiry or on a hash mismatch. Form and review are two steps in one card, never one button. No "always allow". The model has no tool that submits a form or confirms |
| No secrets to the model, none asked for | No secret field kind; the registry check; values are run through the server's secret check (`LooksSecret`) and refused at their field; one-time results go from the server to the shown-once dialog, as today; handoff remains the way for anything that needs a secret |
| The model's words are never the person's words (closes F7) | `namedByUser` reads only messages of origin `typed`. A chosen option, a prefilled value and a next step are not typed. What the person types into a form's field is theirs |
| Injected text cannot write trusted UI | Labels, help texts, button verbs, facts and next steps are server-written. The model contributes a question's wording and plain option labels (shown under the "Question" caption with the assistant's mark, clipped, control and invisible characters removed, drawn as text, never as Markdown) and prefill values (validated, tagged "Suggested") |
| Outward-facing values in a tainted conversation | Fields marked `outward` (an address to invite, a domain, a destination) are **not prefilled** when the conversation is tainted: the person types them. With that, a submitted form counts as asked in the person's own words; the card keeps the taint warning |
| Organisation fixed by the server | The task routes are under the organisation's path and take no organisation in their values; options are read as the person, in the conversation's organisation |
| Limits | A form start by the model counts as one of the turn's tool calls; a submit is under the ordinary API rate limit, and a conversation holds at most 20 open forms and, as today, proposals that expire after ten minutes |
| Classification | The new routes are `never` in the catalogue and documented in `api/openapi.yaml` |

## 6. Mockups

Panel at 400 px. `▣` seal, `✦` the assistant's mark, `( )` pill, `[ ]` button. The sentences inside answers and
cards are examples; the real ones come from the documentation and the catalogue.

**Welcome (owner, on Members, level all)**

```
┌──────────────────────────────────────────────┐
│ ▣ Assistant                    ✎   ◷   ⋯   ✕ │
│   Acme                                       │
├──────────────────────────────────────────────┤
│ How can I help with Acme?                    │
│ I answer from Matura's documentation, look   │
│ things up in Acme, and prepare changes for   │
│ you. Nothing changes until you confirm it.   │
│                                              │
│ DO                                           │
│ ┌────────────────────┐┌────────────────────┐ │
│ │ ▣ Invite someone   ││ ▣ Give access to   │ │
│ │ By email, with a   ││   an app           │ │
│ │ role               ││ A role for a member│ │
│ └────────────────────┘└────────────────────┘ │
│ ┌────────────────────┐┌────────────────────┐ │
│ │ ▣ Set up sign-up   ││ ▣ Create a         │ │
│ │ A link to join     ││   workspace        │ │
│ └────────────────────┘└────────────────────┘ │
│ ASK                                          │
│ (Who are the owners?) (Why can someone not   │
│ sign in?) (What can I do here?)              │
├──────────────────────────────────────────────┤
│ On: Members ✕                                │
│ ┌──────────────────────────────────────┐ ┌─┐ │
│ │ Ask a question, or say what to do    │ │➤│ │
│ └──────────────────────────────────────┘ └─┘ │
│ Model: Claude, at Anthropic · What is sent?  │
└──────────────────────────────────────────────┘
```

**An answer**

```
│              ┌─────────────────────────────┐ │
│              │ How do invitations expire?  │ │
│              └─────────────────────────────┘ │
│ ✦ Assistant                                  │
│ ▸ Checked 2 things                           │
│ An invitation is valid for 7 days. After     │
│ that the link says it has expired, and an    │
│ admin sends it again from **Invitations**.   │
│ (▤ 1 Invite people) (▤ 2 Invitation states)  │
│                                      ⧉   ↻   │
│ NEXT                                         │
│ (Do this: Invite someone) (Open Invitations) │
```

**While it works**

```
│ ✦ Assistant                                  │
│ ✓ Searching the documentation                │
│ ◌ Reading the member list                    │
```

**A question**

```
│ ┌──────────────────────────────────────────┐ │
│ │ QUESTION                                 │ │
│ │ Which Mia do you mean?                   │ │
│ │ ○ Mia Member     mia@acme.example        │ │
│ │ ○ Mia Okafor     mia.okafor@acme.example │ │
│ │ Something else…                          │ │
│ └──────────────────────────────────────────┘ │
```

**A task form, then its review**

```
│ ┌──────────────────────────────────────────┐ │
│ │ FORM · Invite someone      1 Who  2 Review│ │
│ │ Email address                            │ │
│ │ ┌──────────────────────────────────────┐ │ │
│ │ │ ben@acme.example          Suggested  │ │ │
│ │ └──────────────────────────────────────┘ │ │
│ │ Organisation role                        │ │
│ │ ┌─────────────────┐ ┌─────────────────┐  │ │
│ │ │ ○ Member        │ │ ● Admin         │  │ │
│ │ │ Uses the apps   │ │ Manages people  │  │ │
│ │ └─────────────────┘ └─────────────────┘  │ │
│ │ + Also give access to apps               │ │
│ │ [ Continue ]  [ Cancel ]                 │ │
│ └──────────────────────────────────────────┘ │

│ ┌──────────────────────────────────────────┐ │
│ │ CHANGE TO CONFIRM        expires in 9 min │ │
│ │ Invite ben@acme.example as admin         │ │
│ │ Who                 ben@acme.example     │ │
│ │ Organisation role   Admin                │ │
│ │ An invitation is sent by email. It is    │ │
│ │ valid for 7 days.                        │ │
│ │ ▸ Technical details                      │ │
│ │ [ Send invitation ]  [ Edit ]  [ Cancel ]│ │
│ └──────────────────────────────────────────┘ │
```

**Done, and a sensitive review**

```
│ │ Invite ben@acme.example as admin         │ │
│ │ ┌──────────────────────────────────────┐ │ │
│ │ │ ✓ Done.            Open Invitations  │ │ │
│ │ └──────────────────────────────────────┘ │ │
│ │ (Invite another) (Give them access to    │ │
│ │ an app)                                  │ │

│ ┌──────────────────────────────────────────┐ │  border: danger
│ │ ⚠ SENSITIVE CHANGE       expires in 9 min │ │
│ │ Make a sign-up link that lets people     │ │
│ │ join without an invitation               │ │
│ │ Allowed domains     acme.example         │ │
│ │ Expires             30 December          │ │
│ │ Anyone with the link who meets these     │ │
│ │ rules becomes a member.                  │ │
│ │ Type acme to confirm                     │ │
│ │ ┌──────────────────────────────────────┐ │ │
│ │ └──────────────────────────────────────┘ │ │
│ │ [ Create link ]  [ Edit ]  [ Cancel ]    │ │
│ └──────────────────────────────────────────┘ │
```

**Failure, limit, turned off**

```
│ ┌ ✕ The assistant is unavailable at the    ┐ │
│ │ moment. The rest of the portal works as  │ │
│ │ usual.                     [ Try again ] │ │
│ └──────────────────────────────────────────┘ │
├──────────────────────────────────────────────┤
│ ⓘ You have reached today's limit of          │
│ messages. It starts again tomorrow.          │
│ Forms still work.                            │
└──────────────────────────────────────────────┘
```

**History**

```
│ ←  Conversations                         ⋯   │
├──────────────────────────────────────────────┤
│ ┌ ⌕ Search ──────────────────────────────┐   │
│ TODAY                                        │
│ ● Invite ben@acme.example        14:02    🗑 │
│   kept until 30 Dec                          │
│ EARLIER THIS WEEK                            │
│   How do invitations expire?     Mon      🗑 │
```

**Model configuration (operators)**

```
Assistant
┌ ● On   The assistant is turned on.        [ Turn off ] ┐
│ Requests go to https://api.anthropic.com               │
│ Used today ████████░░░░░░  412,000 of 1,000,000 tokens │
│ 96 messages · 211 tool calls                           │
└────────────────────────────────────────────────────────┘
1  Connect a model
   (● Anthropic) (○ OpenAI) (○ Local model)
   Address · Model name · API key: set on 28 Nov  [Replace] [Remove]
   [ Test connection ]   ✓ The connection works · 412 ms
2  What it may do
   (○ Answer from the documentation)
   (○ Also look things up in the organisation)
   (● Also prepare changes — each one is confirmed by the person)
   For organisations that have not chosen: (● Automatic) (○ On) (○ Off)
3  What people are told
   Where answers come from  [ Model: Claude, at Anthropic        ]
   Shown as:  Model: Claude, at Anthropic · What is sent?
▸  Advanced
──────────────────────────────────────────────────────────
                                        [ Save changes ]
```

## 7. Budget

- The panel stays its own lazy chunk (`import("../assistant/Panel")` in `AssistantGate.tsx`); nothing of it moves
  into the entry script. The dot on the top bar's button needs two booleans, which the panel reports upward
  through the existing gate; no panel code is loaded for it.
- Limit: 25 kB gzip for the panel's chunk, as the assistant design set. The form and question components are the
  largest addition (an estimate of 5 to 7 kB gzip, to be measured at the first build); if the chunk would pass
  25 kB, `TaskForm` becomes a second lazy chunk fetched when the first form arrives. `scripts/portal-size.mjs`
  gains a line for the assistant's chunk so that the limit is enforced, not remembered.
- No new dependency. Forms use the kit's `Field`, `Input`, `RadioCards`, `Checkbox`, `Combobox`; icons are from
  `lucide-react`. No Markdown library, no form library, no animation library.
- CSP (`script-src 'self'; style-src 'self'; img-src 'self' data:`): no inline script or style attribute, no
  remote image or font; the resizable width is set through the CSSOM; keyframes live in the stylesheet. The
  stylesheet stays within its 12 kB gzip budget (the additions are a few hundred bytes).

## 8. Work packages

Builders are editing Go code in the tree now (`internal/store/**`, `internal/api/**`, `api/openapi.yaml`,
`internal/assistant/catalogue/catalogue.yaml` are modified and uncommitted). U0 and U3 touch no Go and can start
at once. S1 and S2 start when that round has landed, and take their migration number then.

| # | Package | Owns (nobody else edits these while it runs) | Tests |
|---|---|---|---|
| U0 | **Panel without server changes**: layout 4.1 (header with tooltips and menu, context line, growing composer, resize, dot), visual treatment 4.2, welcome 4.3 with task cards that for now send their sentence as a message, steps from the existing `tool` events, scrolling, notices with tones and Try again, History 4.8, keyboard and focus 4.9, announcements, motion 4.11, "Ask about this page" | `web/portal/src/assistant/Panel.tsx` (split into `Panel.tsx`, `Welcome.tsx`, `Conversation.tsx`, `Composer.tsx`, `Notice.tsx`), `History.tsx`, `suggestions.ts`, `chat.ts`, `web/portal/src/app/AssistantGate.tsx`, the keyframes block in `web/portal/src/styles.css`, `web/portal/src/ui/EmptyState.tsx`, `docs/assistant/screens.json` | `panel.test.tsx`: the welcome states what it can do at each level; a member is offered no tasks; tooltips name the header buttons; steps appear, fold, and stay open after a stop; Escape stops before it closes; Arrow Up recalls; the view does not jump while scrolled up; a failed message is retried; the dot shows with a waiting proposal; History groups, filters and goes back. `suggestions.test.ts` holds the new shape to `screens.json`. The wording test at `panel.test.tsx:72` is updated on purpose |
| U3 | **Settings pages** 4.13 | `web/portal/src/operator/Assistant.tsx`, `web/portal/src/pages/settings/Assistant.tsx` | `assistant-settings.test.tsx`: every existing case still passes with its queries updated (key never shown, refusal at its field, 412 reload, remove key turns off); new: the label is prefilled and previewed; one primary button whose name follows the state; the default names what it resolves to |
| S1 | **Protocol**: stored widgets and steps 5.1, `ask` v2 with sources and the answer turn 5.2, message origin and `namedByUser` on typed text only 5.5, card facts, verb, page, next steps, handoff reason, error retry 5.4 | `internal/assistant/{tools,turn,propose,prompts,confirm,store}.go`, `internal/store/assistant.go` and one migration, `internal/api/assistant.go`, the assistant's part of `api/openapi.yaml`, `action:` and `next:` lines in `catalogue.yaml`, `internal/assistant/provider/fake` scripts | Go, with the scripted fake: an injected model that puts a name into an option and has it "clicked" is refused in a tainted turn (the F7 regression test, in `injection_test.go`); an answer naming a value outside the stored options is refused; a source's options are read as the person and a member without the permission gets the tool failure; widgets come back from the conversation's `GET` in order and are not sent to the model; next steps contain only registry and catalogue text; isolation, export, deletion and retention tests cover the new role; `openapi_test.go` |
| S2 | **Tasks** 5.3: the registry, its start-up checks, `start_task`, the three routes, the four first tasks | `internal/assistant/tasks.yaml`, `internal/assistant/tasks.go`, `internal/assistant/tasks_test.go`, routes in `internal/api/assistant.go` (after S1), `never` entries in `catalogue.yaml` | The registry check refuses a secret-looking field, an unknown operation, a `handoff` or `never` operation, a path not in the schema; submit runs the proposal path (class, taint, limits) and executes nothing; outward fields are not prefilled in a tainted conversation; a secret-looking value is refused at its field; a form of another person or organisation is 404; submit after cancel is refused; each of the four tasks produces the same stored request as the portal's own dialog (compared byte for byte against the request the existing handler test sends) |
| U1 | **Structured input in the panel** 4.5, 4.6, 4.7: `Ask`, `TaskForm`, the new card, next steps, stored widgets, handoff card | `web/portal/src/assistant/{Ask,TaskForm,ActionCard,NextSteps,Handoff}.tsx`, `types.ts`, and the event handling in `chat.ts` (after U0) | `panel.test.tsx`: each question kind is drawn with the right control by option count; number keys choose; the answer is posted as `answer`, never as `message`; a form keeps values across Back; field errors land at fields; Continue turns the form into the card and Edit back; Confirm is a separate request; the outcome bar gets focus; a cancelled card folds; widgets reappear from History; an old-style `choices` event still works |
| U2 | **Handoff prefill** on three pages | the invitation dialog, the sign-up link dialog and the single sign-on form under `web/portal/src/pages/**` (the search-parameter reading only) | each page opens its dialog with the non-secret values from the link and ignores any secret-named parameter |
| D1 | **Documentation and evaluation** | `docs/assistant/recipes.md`, `docs/assistant/eval/**`, a section "Using the assistant" in the user guide | evaluation cases: for the four flows of 4.12 the model calls `start_task` with the values the sentence held; for an ambiguous member it calls `ask` with `source: members`; it never asks for a secret |

Order: U0 and U3 now, in parallel. S1, then S2 and U1 in parallel (U1 against the fake provider's scripts until S2
lands), then U2 and D1.

## 9. Acceptance checks

1. A person who opens the panel for the first time can say, without sending anything, what it can and cannot do at
   this installation's level, and where what they type is sent.
2. From Members, an owner invites someone with the panel in **two clicks and one typed address**, with no model
   call before the card, and sees where the invitation now is.
3. "Give Mia access to Notes", typed, leads to one form with the app filled in and the member to pick from a
   list; at no point does the person type an id, a role name from memory, or the answer to a question the server
   could have listed.
4. Setting up self sign-up through the panel ends in a sensitive card that needs the organisation's name typed;
   the link is shown once, in the dialog, and is in no message, stored or sent.
5. **No change happens without a press on the card's own button**: with the confirm route blocked in a test,
   submitting any form changes nothing in the database but one `proposed` action.
6. With the scripted model obeying injected text, a proposal that acts on a name which appears only in an option
   or a prefilled value is refused in a tainted conversation; the same proposal after the person typed the name is
   allowed and carries the warning.
7. No request to a model contains a value the secret check recognises, in any flow of 4.12, and no form or
   question ever shows a field whose label asks for a password, key, secret or token.
8. A conversation closed and opened again from History shows its questions, forms, cards, buttons and steps as
   they were.
9. While a long answer streams, a reader who scrolled up is not moved, and a screen reader announces the finished
   answer once.
10. Everything in the panel can be done with the keyboard alone; every icon button shows its name on hover and
    focus; targets are at least 28 px, 36 px on touch.
11. At 360 px wide the welcome, a three-step form, a sensitive card and History are usable without horizontal
    scrolling, and the composer stays above the on-screen keyboard.
12. The assistant's chunk is at most 25 kB gzip and is fetched only after the button is hovered or pressed; the
    entry script does not grow by more than 0.5 kB; `make portal-dist-check` enforces both.
13. With the browser's console open under the production CSP, using every state in section 6 logs no violation.
14. An operator sets up a hosted model from nothing with the page in the order 1, 2, 3 and one primary button,
    without meeting a refusal for a field they had not yet seen.
15. Where the assistant is off, nothing of this is drawn or fetched (the existing off-state tests, unchanged).

## 10. Decisions for the owner

| # | Decision | Recommendation |
|---|---|---|
| 1 | **May a task form lead to the confirmation card without a model call?** The server builds the proposal from the form; the card and the confirm request are as today | **Yes.** It is faster, costs no tokens, works when the day's messages are used up, and gives injected text nothing to steer. The rule "confirmation before every change" is untouched |
| 2 | **May the assistant fill in a form's fields, and does a submitted form count as the person's own words?** | **Yes to both, with the rule of 5.5:** filled values are tagged "Suggested", and in a tainted conversation outward-facing fields (an address to invite, a domain) are left empty for the person to type. Fix F7 (choices counted as typed) in any case, even if the rest waits |
| 3 | **Which tasks get a form first?** | Invite someone, give access to an app, set up self sign-up, create a workspace. Change a member's role, enable an app and resend an invitation next, each a few lines in the registry |
| 4 | **Should owners be told the assistant exists where their organisation has it off?** | Only quietly: an entry in the command palette and the section in Settings. No button, banner or dot in the top bar |
| 5 | **Rating answers (thumbs up and down)?** Common in such panels | **Not now.** Conversations are private to their person and nothing learns from them; a rating would need a new store that someone reads. Revisit when there is somebody to act on it |
| 6 | **When do the server packages start?** | U0 and U3 now. S1 and S2 after the Go round in the tree has landed, so that `internal/api/assistant.go`, `api/openapi.yaml` and the migrations are not edited by two rounds at once |

## 11. Later: end-user portals and role collections

The feature round being planned (a portal per organisation for its end users, and collections of roles that are
granted together) should not need new panel work, only entries:

- **Tasks are data.** "Create a role collection", "Give someone a role collection" and "Set up the end-user
  portal" become entries in `tasks.yaml` once their operations are in `api/openapi.yaml` and classified in the
  catalogue. The field kinds of 5.3 cover them (`many` for the roles of a collection; `pairs` for app and role);
  a collection is one more `source` for options.
- **Questions use sources.** "Which collection?" is `ask` with `source: role_collections`; the server lists them.
- **Suggestions are per page.** The new pages get their `tasks` and `questions` in `screens.json`, and the recipes
  file gets "Someone in the end-user portal cannot see an app".
- **The scope may widen.** If the assistant is later offered inside an end-user portal, it is a second audience
  with a lower level by default (`answers` or `read`), its own welcome sentence and no task cards; the panel takes
  the level and the role from `GET /v1/assistant` as it does today, so the same chunk serves both. That round
  should decide who may turn it on for end users and say so in its own plan, and should keep to the rule that a
  conversation belongs to one person and one organisation.
- **What that round should avoid:** adding its own chat entry point, its own confirmation dialog for assistant
  proposals, or model-written form labels. One assistant, one card, server-written forms.

## 12. S1 as built: what U1 and S2 build on

*Added 2026-11-30 with work package S1. Migrations 0091 (the widget role, the origin `quoted`, the `steps` column,
the new checks NOT VALID) and 0092 (their validation, in a file of its own as CONTRIBUTING.md asks). The contract is
in `api/openapi.yaml` (`sendAssistantMessage`, `AssistantMessage`, `AssistantCard`, `AssistantAskWidget`,
`AssistantHandoffWidget`, `AssistantNextWidget`, `AssistantOutcome`); the shapes below are the same.*

**Differences from sections 5.1 to 5.5.** The next-step event is `next` with `{type: "next", id, items}`, not a bare
list. A card's page is `card.page` (path, organisation filled in) and `card.page_title`. `form_id` and `task` are on
the card, not the action (no column needed). The catalogue's `next:` names **operations**, not tasks: after a
confirmation the server offers, for each, the first registered task whose operation it is. Steps are `done` or
`failed` once stored (a step still running when the turn ended is `failed`). A message that quotes a proposal's card
("Propose it again") is a third origin, `quoted`; a message whose text equals an earlier non-typed message keeps that
origin, so "Ask again" on an answer stays not typed.

### 12.1 What U1 (the panel) needs

| Area | Contract |
|---|---|
| Sending | `POST …/turns` takes exactly one of `message`, `answer: {ask_id, values, other}` and `repeat: {action_id}` (400 otherwise), plus `page` and `record` |
| Answering | `values` has one list per question, in order: option `value`s for `one` (at most one) and `many`, one string for `text`. `other` is what was typed under "Something else…"; it may come with empty lists. Errors: 404 `not-found` (no such question), 409 `question-answered` (answered, or something followed it: read the conversation again), 422 `invalid` whose detail starts with the question's header (show it at that question), 422 `secret-in-message` |
| What the server writes | One or two user messages: what was chosen (`origin: choice`, lines `Header: Label`, with ` (value)` where the value is an id) and what was typed (`origin: typed`). Two consecutive user messages are one bubble. To show labels only, strip ` (value)` using the stored question's options |
| Propose it again | Send `repeat: {action_id}`, never the sentence (the server still recognises the sentence from older panels). 409 `action-waiting` for a proposal still waiting. "Try again" after a failed answer or repeat resends the same body, not text |
| Events | `ask`: `{type, id, questions: [{header, question, kind, options: [{value, label, description?}], source?, format?}]}` plus the old `question` and `choices` (ignore them); `handoff`: `{type, id, kind, page?, url?, label, fields, why, prefill}` (`why` secret, operator, level or class; `prefill` false: show each field with a copy button); `next`: `{type, id, items: [{kind: task or page, id, label}]}` after an answer that asked, proposed and handed off nothing; `error`: `{code, detail, retry}` (Try again only when `retry`); `tool`: `state` running or done |
| Reading a conversation | `messages[]` has `role: widget` with `widget` (the same object as its event; its `id` is the message's), placed after the answer it belongs to: ask, handoff, next. An ask is answered when a user message follows it. Show next steps only when they are the last message. The answer's `steps: [{label, state}]` feed "Checked N things" |
| Cards | `card.facts: [{label, value}]` (show them; fall back to the summary when absent), `card.action` (the primary button's name; Confirm when absent), `card.page` and `card.page_title` (the outcome bar's link), `card.form_id` (offer Edit; S2). `POST …/actions/{id}:confirm` answers with `next` (always a list) |
| Kinds of next step | `page`: open `id`. `task`: start the task's form with S2's `POST …/tasks`; until S2 lands no task is ever sent (the registry is empty) |
| Development | `MATURA_ASSISTANT_FAKE_SCRIPT=internal/assistant/provider/fake/scripts/structured-input.json` (development only) gives, in order: a text and a `tenant_roles` question, a proposal after the answer, a members-and-apps question, an answer with next steps, a handoff to single sign-on. `TestStructuredInputScript` keeps it in step with the tools |

### 12.2 What S2 (task forms) needs

| Area | Contract |
|---|---|
| Registry to next steps | `assistant.Options.Tasks []TaskRef{ID, Title, Operation, Roles, Next}`: fill it from `tasks.yaml` (in `assistant.New` or `api.EnableAssistant`). Nothing else is needed for next steps: after an answer, tasks whose operation's catalogue `doc` was cited, offered when the level is `all` and the person's role is in `Roles`; after a confirmation, `Card.Task`'s `Next`, else the tasks of the catalogue entry's `next:` operations |
| Form widgets | Type `WidgetForm` (`"form"`); the store takes any widget type. Within a turn (`start_task`) use `turnState.addWidget(WidgetForm, fields, nil)`, which streams it and stores it after the answer with the event's id. From the `…/tasks` route (no turn) append `store.NewAssistantMessage{Role: AssistantRoleWidget, ID, Widget}` with `Store.Append`. A form's later state (submitted, cancelled) needs a new store method that re-seals one widget's content under the same id (`assistantMessageAAD`), or a second widget that names the first: S2 decides; either is within `internal/store/assistant.go` and needs no migration |
| Options | `turnState.sourceOptions(source, arg)` loads members, apps, app roles (arg: the app's slug), workspaces and organisation roles as the person, at most 50, and refuses a source below the `read` level (organisation roles excepted). Use it for a form's `one`, `many` and `pairs` fields |
| Submitting | `doPropose` needs a `turnState`. Add a constructor for one outside a model turn: the conversation's taint from its stored messages, `userTexts` the conversation's typed messages plus the values the person typed or changed in the form (not kept "Suggested" values), `emit` a no-op, `userSeq` the conversation's last seq. Then call `doPropose` and set `Card.FormID` and `Card.Task` before storing (`card()` returns the card; the store call is in `doPropose`, so add the two fields as parameters or set them on the turnState) |
| Answers and origins | A form's submit is not a user message; store an `outcome` note as for confirmations. Prefilled values are not typed. Outward fields are not prefilled in a tainted conversation (`leavesOrganisation` and `externalFields` in `propose.go` say which are outward) |
| Routes and catalogue | The new routes go under `/v1/tenants/{tid}/assistant/conversations/{id}/tasks…` with `never` entries in `catalogue.yaml`; the dispatcher already refuses every `/assistant` path |
| Handoff prefill | `prefillPages` in `widgets.go` lists the pages that read a handoff's fields from the link (U2): today the invitations page (which also holds the sign-up link dialog) and single sign-on |

### 12.3 S2 as built: task forms (the contract U1 builds against)

*Added 2026-11-30 with work package S2. No migration: a form's later state is written into its own widget (the
store re-seals that one widget under the same id, compare-and-swap). The contract is in `api/openapi.yaml`
(`startAssistantTask`, `submitAssistantTask`, `cancelAssistantTask`, `AssistantFormWidget`, `AssistantFormField`).*

**Differences from 5.3.** Five first tasks, not four: role collections exist now, and a collection is given with its
own operation (`assignRoleCollection`), so "Give a role collection" (`give_collection`) is a task of its own beside
"Give access to an app" (`grant_app_role`, one app role, `createGrant`). The invitation and sign-up link forms offer
collections (`collections`, source `role_collections`; the link's form lists only collections without full access).
No task assumes default roles: no role is preselected, the sign-up link sends `grant_defaults: false` (as its dialog
does), and with no collection and no app role the person joins with no access to an app (the field's help says so).
`listRoleCollections` became `read` and `assignRoleCollection` `change` in the catalogue, as the portals plan names
them; `ask` takes the source `role_collections` too.

| Area | Contract |
|---|---|
| Tasks | `invite_member` (createInvitation), `grant_app_role` (createGrant), `give_collection` (assignRoleCollection), `create_signup_link` (createSignupLink, sensitive), `create_workspace` (createWorkspace). Owners and admins. Offered only at level `all` |
| Starting from the panel | `POST …/assistant/conversations/{id}/tasks` `{task}` → 201 the form (below). No model call, no message counted. 404 `not-found` (conversation or task), 403 `task-not-offered` (role or level), 409 `too-many-forms` (20 open in the conversation), 409 `task-unavailable` (a required choice has nothing to choose, such as no enabled app; the detail says what) |
| Starting from the model | Tool `start_task({task, prefill: [{name, value}]})`; event `form` with the same object, stored as a widget after the answer (an answer that starts a form gets no next steps) |
| The form | `{type: "form", id, task, title, description, origin: "person" \| "assistant", steps: [{title, fields: [field]}], values: {name: value}, suggested: [name], search: {name: text}, state: "open" \| "proposed" \| "cancelled", action_id?}`. `values` holds the defaults and the prefill; `suggested` names the prefilled ones (tag them "Suggested"); `search` is prefill text that matched no single option: put it in that field's search box, value empty |
| A field | `{name, label, help?, kind, required, options?, options_by?, depends?, then_label?, default?, max_length?, min?, max?}`. Kinds and their values: `text`, `email`, `date` (YYYY-MM-DD) a string; `number` a number; `switch` a boolean; `one` an option's `value`; `many` a list of values; `pairs` a list of `{value, then}` (first choice from `options`, second from `options_by[value]`, at most one pair per first value). A `one` field with `depends` takes its options from `options_by[values[depends]]` (the role of the chosen app). Options are `{value, label, description?}` as in ask. Show an optional field with no options not at all |
| Submitting | `POST …/tasks/{form_id}:submit` `{values: {name: value}}` (every value, not only changed ones) → 201 `{action, form}`: the proposal (its card has `form_id` and `task`) and the form, now `proposed` with `action_id`. Nothing is executed; confirm with `…/actions/{id}:confirm` as for any card. Submitting again (Edit, then Continue) cancels the proposal still waiting and makes a new one. Errors: 422 `invalid` or `secret-in-message` with `fields: {name: detail}` (show each at its field; `detail` is the first), 422 `refused` (a tainted conversation: type the values yourself; `fields` names them when it can), 409 `form-closed` (cancelled, or its proposal was confirmed), 409 `conflict` (two changes of one form at once: read the conversation again), 404 `not-found` (not this person's, this organisation's or this conversation's). The problem's `fields` member sits beside `type`, `title`, `status` and `detail` |
| Cancelling | `POST …/tasks/{form_id}:cancel` → 200 the form, `cancelled`; a waiting proposal of it is cancelled too. Again is 200. 409 `form-closed` once its proposal was confirmed |
| Reading a conversation | A form is a `widget` message whose `widget` is the form as it now stands (its `state`, `values`, `suggested`, `action_id` change in place; the message keeps its id and place). Draw a `proposed` form as its card: the action with `id == action_id` in `actions`, and Edit back to the fields. A `cancelled` one folds to one line |
| What the model is told | An `outcome` note on submit ("the person filled the form …; a proposal is waiting") and on cancel; no values. A form is not a user message |
| Origins and taint | Values the person typed or changed (not a kept "Suggested" one) count as their own words for a tainted proposal; outward fields (`email`, the link's domains) are never prefilled in a tainted conversation, and a kept suggested outward value is refused at its field. A form the person opened themselves counts as asked in their own words |
