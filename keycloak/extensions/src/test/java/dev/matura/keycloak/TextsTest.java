// SPDX-License-Identifier: Apache-2.0
package dev.matura.keycloak;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.IOException;
import java.io.InputStream;
import java.lang.reflect.Field;
import java.lang.reflect.Modifier;
import java.text.MessageFormat;
import java.util.List;
import java.util.Locale;
import java.util.PropertyResourceBundle;
import java.util.TreeSet;
import java.util.regex.Pattern;

import org.junit.jupiter.api.Test;

/** The message files, read and shown as Keycloak does (PropertiesUtil, FreeMarkerLoginFormsProvider.formatMessage). */
class TextsTest {

    private static final String PAGES = "/theme-resources/messages/messages_";
    private static final String THEME = "/theme/matura/login/messages/messages_";

    private static PropertyResourceBundle file(String path, String language) {
        try (InputStream in = TextsTest.class.getResourceAsStream(path + language + ".properties")) {
            return new PropertyResourceBundle(in);
        } catch (IOException e) {
            throw new AssertionError(e);
        }
    }

    /** What an English page shows for what a step gave setError. */
    static String shown(String message) {
        PropertyResourceBundle en = file(PAGES, "en");
        return en.containsKey(message) ? new MessageFormat(en.getString(message), Locale.ENGLISH).format(null) : message;
    }

    @Test
    void everyTextOfTheExtensionIsInBothLanguages() throws IllegalAccessException {
        int texts = 0;
        for (Field f : Texts.class.getDeclaredFields()) {
            if (!Modifier.isStatic(f.getModifiers()) || f.getType() != String.class) {
                continue;
            }
            texts++;
            String key = (String) f.get(null);
            for (String language : List.of("en", "ja")) {
                assertTrue(file(PAGES, language).containsKey(key), key + " in " + language);
            }
        }
        assertEquals(7, texts);
    }

    @Test
    void theFilesHaveTheSameTextsWithTheSamePlaces() {
        PropertyResourceBundle en = file(PAGES, "en");
        PropertyResourceBundle ja = file(PAGES, "ja");
        assertEquals(new TreeSet<>(en.keySet()), new TreeSet<>(ja.keySet()));
        for (String key : en.keySet()) {
            assertEquals(places(en.getString(key)), places(ja.getString(key)), key);
        }
        // the theme's Japanese file also fills what Keycloak has in English only
        assertTrue(file(THEME, "ja").keySet().containsAll(file(THEME, "en").keySet()));
    }

    private static TreeSet<String> places(String text) {
        TreeSet<String> found = new TreeSet<>();
        Pattern.compile("\\{\\d+}").matcher(text).results().forEach(r -> found.add(r.group()));
        return found;
    }

    @Test
    void anApostropheIsShownOnceAndPlacesAreFilled() {
        for (String path : List.of(PAGES, THEME)) {
            for (String language : List.of("en", "ja")) {
                PropertyResourceBundle texts = file(path, language);
                for (String key : texts.keySet()) {
                    String text = texts.getString(key);
                    assertFalse(text.replace("''", "").contains("'"), language + " " + key
                            + ": MessageFormat drops a single apostrophe");
                    String shown = new MessageFormat(text, Locale.forLanguageTag(language)).format(
                            new Object[] {"a", "b"});
                    assertFalse(shown.contains("{") || shown.contains("''"), language + " " + key + ": " + shown);
                }
            }
        }
        assertEquals("Your organisation's identity provider cannot sign in this account.", shown(Texts.SSO_REFUSED));
    }

    @Test
    void theJapaneseFilesAreReadAsUtf8() {
        assertEquals("組織を選択", file(PAGES, "ja").getString("maturaChooseTitle"));
        assertEquals("または", file(THEME, "ja").getString("orLabel"));
    }

    @Test
    void maturadsReasonComesFirst() {
        assertEquals("Ask Ann.", Texts.reasonOr("Ask Ann.", Texts.SSO_REFUSED));
        for (String none : new String[] {null, "", "null"}) {
            assertEquals(Texts.SSO_REFUSED, Texts.reasonOr(none, Texts.SSO_REFUSED));
        }
    }
}
