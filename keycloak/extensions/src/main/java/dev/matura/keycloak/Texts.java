// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

/**
 * The texts the extension's steps put on Keycloak's error page, by their key in theme-resources/messages. Keycloak
 * shows the key's text in the language of the page, through {@link java.text.MessageFormat}: an apostrophe is written
 * twice there. What maturad gives as the reason of a refusal is shown as it comes, in English.
 */
final class Texts {

    /** maturad could not be asked, and the sign-in may work in a minute. */
    static final String SIGN_IN_UNAVAILABLE = "maturaSignInUnavailable";
    static final String SIGN_UP_UNAVAILABLE = "maturaSignUpUnavailable";
    /** An operator without a second factor comes through an organisation's identity provider. */
    static final String OPERATOR_NO_SECOND_FACTOR = "maturaOperatorNoSecondFactor";
    static final String OTHER_ACCOUNT_HAS_NAME = "maturaOtherAccountHasName";
    static final String ACCOUNT_NOT_VERIFIED = "maturaAccountNotVerified";
    /** maturad refused without a reason. */
    static final String SSO_REFUSED = "maturaSsoRefused";
    static final String SOCIAL_REFUSED = "maturaSocialRefused";

    private Texts() {}

    /** maturad's reason for a refusal, else the text with this key. */
    static String reasonOr(String detail, String key) {
        return detail == null || detail.isBlank() || detail.equals("null") ? key : detail;
    }
}
